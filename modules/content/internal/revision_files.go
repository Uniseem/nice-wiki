// Package content 实现正文文件及其提交日志的恢复规则。
package content

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/content/internal/gen"
)

const (
	journalRelativePath = "journal/commits.jsonl"
	quarantineRelative  = "quarantine"
	maxJournalLineBytes = 64 << 10
	maxBodyBytes        = 16 << 20
)

// OperationContext 是服务间调用的可信操作上下文。
type OperationContext = platform.OperationContext

// Identifier 是不透明的稳定标识符。
type Identifier = platform.Identifier

// Hash 是小写 SHA-256 哈希。
type Hash = platform.Hash

// Timestamp 是 RFC3339 UTC 时间。
type Timestamp = platform.Timestamp

// CommitJournal 是正文提交意图。除 state 外的字段在同一 commitId 下不可改变。
type CommitJournal struct {
	CommitID     Identifier  `json:"commitId"`
	OperationID  Identifier  `json:"operationId"`
	DocumentID   Identifier  `json:"documentId"`
	RevisionID   Identifier  `json:"revisionId"`
	BodyHash     Hash        `json:"bodyHash"`
	ExpectedHead *Identifier `json:"expectedHead"`
	State        string      `json:"state"`
	CreatedAt    Timestamp   `json:"createdAt"`
}

// RecoverPreparedCommitsInput 没有字段；恢复参数由受信启动装配注入。
type RecoverPreparedCommitsInput struct{}

// RecoverPreparedCommitsResult 是一次恢复扫描的统计结果。
type RecoverPreparedCommitsResult struct {
	RecoveredCount   int `json:"recoveredCount"`
	QuarantinedCount int `json:"quarantinedCount"`
}

// RevisionRecoveryGate 保证恢复运行在独占启动段或 safe 屏障内。
// release 必须只释放本次调用取得的屏障。
type RevisionRecoveryGate interface {
	EnterRecovery(ctx context.Context) (release func() error, err error)
}

// RevisionRecoveryState 提供本域私有事务状态的只读检查及隔离写入。
// 它不提供写 head 的方法，恢复函数因此不能擅自推进 head。
type RevisionRecoveryState interface {
	CurrentHead(ctx context.Context, documentID Identifier) (revisionID Identifier, err error)
	QuarantineDocument(ctx context.Context, documentID Identifier, reason string) error
}

// RevisionRecoveryStore 是启动时注入的正文恢复依赖。
// ActiveRoot 必须是本域 active 数据根；JournalPath 为空时使用其下的标准路径。
type RevisionRecoveryStore struct {
	ActiveRoot, JournalPath string
	SiteID, DataEpoch       Identifier
	Gate                    RevisionRecoveryGate
	State                   RevisionRecoveryState

	// ExclusiveStartup 只适用于尚未接入外部 safe 屏障的单进程启动阶段。
	// 正式屏障恢复应提供 Gate；未设置 Gate 且此字段为 false 时拒绝恢复。
	ExclusiveStartup bool
}

type revisionRecoveryContextKey struct{}

// WithRevisionRecoveryStore 将受信恢复依赖放入调用上下文，供启动入口使用。
func WithRevisionRecoveryStore(ctx context.Context, store RevisionRecoveryStore) context.Context {
	return context.WithValue(ctx, revisionRecoveryContextKey{}, store)
}

// startupRecoveryGate 保证显式声明的单进程启动恢复不会并发运行。
var startupRecoveryGate = make(chan struct{}, 1)

// RecoverPreparedCommits 在独占启动段核验已提交正文与当前共享草稿。
// 提交资格以 SQLite 为准；损坏的当前正文会隔离文档并关闭公开。
func RecoverPreparedCommits(ctx context.Context, op OperationContext, input RecoverPreparedCommitsInput) (result RecoverPreparedCommitsResult, retErr error) {
	if err := checkRecoveryContext(ctx, op); err != nil {
		return result, err
	}

	store, ok := recoveryStoreFromContext(ctx)
	if !ok {
		return result, platform.NewError(platform.CodeDependencyUnavailable, true, "正文恢复依赖未装配")
	}
	siteID, journalPath, err := validateRecoveryStore(store, op)
	if err != nil {
		return result, err
	}

	release, err := enterRecoveryGate(ctx, store)
	if err != nil {
		return result, err
	}
	defer func() {
		if releaseErr := release(); retErr == nil && releaseErr != nil {
			result = RecoverPreparedCommitsResult{}
			retErr = releaseErr
		}
	}()

	if err := checkRecoveryContext(ctx, op); err != nil {
		return result, err
	}
	if err := ensureActiveRoot(store.ActiveRoot); err != nil {
		return result, err
	}

	entries, invalidJournal, err := scanCommitJournal(ctx, journalPath)
	if err != nil {
		return result, err
	}
	if invalidJournal {
		return result, platform.NewError(platform.CodeIntegrityError, false, "正文提交日志存在不合法记录")
	}
	if len(entries) == 0 {
		return result, nil
	}
	if store.State == nil {
		return result, platform.NewError(platform.CodeDependencyUnavailable, true, "正文恢复事务状态未装配")
	}

	latest := make(map[Identifier]Identifier)
	for _, entry := range entries {
		if entry.journal.State == "committed" {
			latest[entry.journal.DocumentID] = entry.journal.RevisionID
		}
	}
	bad := false
	for _, entry := range entries {
		if err := checkRecoveryContext(ctx, op); err != nil {
			return RecoverPreparedCommitsResult{}, err
		}
		if entry.journal.State != "committed" {
			continue
		}
		hash, err := revisionHash(revisionBodyPath(store.ActiveRoot, siteID, entry.journal.DocumentID, entry.journal.RevisionID))
		if err != nil {
			return RecoverPreparedCommitsResult{}, err
		}
		isLatest := latest[entry.journal.DocumentID] == entry.journal.RevisionID
		if hash != entry.journal.BodyHash {
			bad = true
			if err := store.State.QuarantineDocument(ctx, entry.journal.DocumentID, "正文文件缺失或哈希不符"); err != nil {
				return RecoverPreparedCommitsResult{}, err
			}
		} else if isLatest {
			head, err := store.State.CurrentHead(ctx, entry.journal.DocumentID)
			if err != nil {
				return RecoverPreparedCommitsResult{}, err
			}
			if head != entry.journal.RevisionID {
				bad = true
				if err := store.State.QuarantineDocument(ctx, entry.journal.DocumentID, "正文与共享草稿不一致"); err != nil {
					return RecoverPreparedCommitsResult{}, err
				}
			}
		}
	}
	if bad {
		return RecoverPreparedCommitsResult{}, platform.NewError(platform.CodeIntegrityError, false, "正文文件或共享草稿不一致")
	}
	return RecoverPreparedCommitsResult{RecoveredCount: len(entries)}, nil
}

func recoveryStoreFromContext(ctx context.Context) (RevisionRecoveryStore, bool) {
	store, ok := ctx.Value(revisionRecoveryContextKey{}).(RevisionRecoveryStore)
	return store, ok
}

func checkRecoveryContext(ctx context.Context, op OperationContext) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(ctx == nil, platform.CodeValidation, false, "恢复上下文为空")
	select {
	case <-ctx.Done():
		try.RejectIf(errors.Is(ctx.Err(), context.DeadlineExceeded), platform.CodeDeadlineExceeded, true, "正文恢复已超过期限")
		return platform.NewError(platform.CodeCancelled, true, "正文恢复已取消")
	default:
	}
	try.RejectIf(op.DataEpoch == "", platform.CodeDependencyUnavailable, true, "正文恢复缺少活动数据代次")
	try.RejectIf(op.Deadline == "", platform.CodeDependencyUnavailable, true, "正文恢复缺少操作期限")
	deadline, err := platform.ParseTimestamp(op.Deadline)
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "正文恢复操作期限不可用")
	try.RejectIf(!time.Now().UTC().Before(deadline), platform.CodeDeadlineExceeded, true, "正文恢复已超过期限")
	return nil
}

func validateRecoveryStore(store RevisionRecoveryStore, op OperationContext) (_ Identifier, _ string, caught error) {
	defer try.Return(&caught)
	try.RejectIf(store.ActiveRoot == "" || !filepath.IsAbs(store.ActiveRoot), platform.CodeValidation, false, "正文恢复数据根不合法")
	root, err := filepath.Abs(filepath.Clean(store.ActiveRoot))
	try.RejectIf(err != nil, platform.CodeValidation, false, "正文恢复数据根不合法")
	store.ActiveRoot = root

	siteID := store.SiteID
	if siteID == "" {
		siteID = op.Actor.SiteID
	}
	try.RejectIf(!platform.ValidIdentifier(siteID), platform.CodeValidation, false, "正文恢复站点标识不合法")
	try.RejectIf(store.DataEpoch != "" && store.DataEpoch != op.DataEpoch, platform.CodeDependencyUnavailable, true, "正文恢复数据代次不匹配")

	journalPath := store.JournalPath
	if journalPath == "" {
		journalPath = filepath.Join(root, journalRelativePath)
	} else {
		try.RejectIf(!filepath.IsAbs(journalPath), platform.CodeValidation, false, "正文提交日志路径不合法")
		journalPath, err = filepath.Abs(filepath.Clean(journalPath))
		try.RejectIf(err != nil, platform.CodeValidation, false, "正文提交日志路径不合法")
	}
	try.RejectIf(!pathWithin(root, journalPath) || filepath.Clean(journalPath) == root, platform.CodeValidation, false, "正文提交日志必须位于本域数据根内")
	return siteID, journalPath, nil
}

func pathWithin(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil || filepath.IsAbs(rel) {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}

func enterRecoveryGate(ctx context.Context, store RevisionRecoveryStore) (_ func() error, caught error) {
	defer try.Return(&caught)
	if store.Gate != nil {
		release := try.Value(store.Gate.EnterRecovery(ctx))
		try.RejectIf(release == nil, platform.CodeDependencyUnavailable, true, "正文恢复屏障未返回释放句柄")
		return release, nil
	}
	try.RejectIf(!store.ExclusiveStartup, platform.CodeDependencyUnavailable, true, "正文恢复未在独占启动或安全屏障内")
	select {
	case startupRecoveryGate <- struct{}{}:
		return func() error {
			<-startupRecoveryGate
			return nil
		}, nil
	case <-ctx.Done():
		try.RejectIf(errors.Is(ctx.Err(), context.DeadlineExceeded), platform.CodeDeadlineExceeded, true, "等待正文恢复屏障已超过期限")
		return nil, platform.NewError(platform.CodeCancelled, true, "等待正文恢复屏障已取消")
	}
}

func ensureActiveRoot(root string) (caught error) {
	defer try.Return(&caught)
	info, err := os.Stat(root)
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "本域活动数据根不可读")
	try.RejectIf(!info.IsDir(), platform.CodeDependencyUnavailable, true, "本域活动数据根不是目录")
	return nil
}

// journal锁内只做文件IO；调用方拿Store互斥后可读journal，反向禁止。
type journalEntry struct {
	journal CommitJournal
}

var revisionJournalMu sync.RWMutex

func scanCommitJournal(ctx context.Context, journalPath string) (_ []journalEntry, _ bool, caught error) {
	defer try.Return(&caught)
	revisionJournalMu.RLock()
	defer revisionJournalMu.RUnlock()
	file, err := openRevisionJournal(journalPath, false)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, normalizeDraftCommitError(err, "正文提交日志不可读")
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 4<<10), maxJournalLineBytes)
	latest := make(map[Identifier]journalEntry)
	order := make([]Identifier, 0)
	invalid := false
	for scanner.Scan() {
		try.Check(checkContextOnly(ctx))
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var journal CommitJournal
		if json.Unmarshal(line, &journal) != nil || !validCommitJournal(journal) {
			invalid = true
			continue
		}
		entry, exists := latest[journal.CommitID]
		if !exists {
			latest[journal.CommitID] = journalEntry{journal: journal}
			order = append(order, journal.CommitID)
			continue
		}
		if !sameJournalIdentity(entry.journal, journal) || !validJournalTransition(entry.journal.State, journal.State) {
			invalid = true
			continue
		}
		entry.journal = journal
		latest[journal.CommitID] = entry
	}
	try.RejectIf(scanner.Err() != nil, platform.CodeIntegrityError, false, "正文提交日志记录过长或读取失败")

	try.Check(validateRevisionJournalFile(file))
	entries := make([]journalEntry, 0, len(order))
	for _, commitID := range order {
		entries = append(entries, latest[commitID])
	}
	return entries, invalid, nil
}

func validCommitJournal(journal CommitJournal) bool {
	if !platform.ValidIdentifier(journal.CommitID) ||
		!platform.ValidIdentifier(journal.OperationID) ||
		!platform.ValidIdentifier(journal.DocumentID) ||
		!platform.ValidIdentifier(journal.RevisionID) ||
		!platform.ValidHash(journal.BodyHash) {
		return false
	}
	if journal.ExpectedHead != nil && !platform.ValidIdentifier(*journal.ExpectedHead) {
		return false
	}
	switch journal.State {
	case "prepared", "committed", "aborted", "quarantined":
	default:
		return false
	}
	_, err := platform.ParseTimestamp(journal.CreatedAt)
	return err == nil
}

func sameJournalIdentity(left, right CommitJournal) bool {
	if left.CommitID != right.CommitID || left.OperationID != right.OperationID ||
		left.DocumentID != right.DocumentID || left.RevisionID != right.RevisionID ||
		left.BodyHash != right.BodyHash || left.CreatedAt != right.CreatedAt {
		return false
	}
	if left.ExpectedHead == nil || right.ExpectedHead == nil {
		return left.ExpectedHead == nil && right.ExpectedHead == nil
	}
	return *left.ExpectedHead == *right.ExpectedHead
}

func validJournalTransition(from, to string) bool {
	if from == to {
		return true
	}
	switch from {
	case "prepared":
		return to == "committed" || to == "aborted" || to == "quarantined"
	case "committed":
		return to == "quarantined"
	default:
		return false
	}
}

func revisionHash(path string) (_ Hash, caught error) {
	defer try.Return(&caught)
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	try.Check(lifecycle.ValidatePrivatePath(path, "regular-file", false))
	file, err := os.Open(path)
	try.Replace(err, contentStorageError)
	defer file.Close()
	hasher := sha256.New()
	_, err = io.CopyN(hasher, file, maxBodyBytes+1)
	try.RejectIf(err != nil && !errors.Is(err, io.EOF), platform.CodeDependencyUnavailable, true, "正文文件不可读")
	return Hash(hex.EncodeToString(hasher.Sum(nil))), nil
}

func moveBodyToQuarantine(ctx context.Context, root, siteID string, journal CommitJournal, bodyPath string) (caught error) {
	defer try.Return(&caught)
	if _, err := os.Lstat(bodyPath); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	directory := filepath.Join(root, quarantineRelative, "revisions", siteID, journal.DocumentID)
	try.RejectIf(os.MkdirAll(directory, 0o700) != nil, platform.CodeDependencyUnavailable, true, "建立正文隔离目录失败")
	destination := filepath.Join(directory, journal.RevisionID+"."+journal.CommitID+".json")
	try.RejectIf(os.Rename(bodyPath, destination) != nil, platform.CodeDependencyUnavailable, true, "正文隔离失败")
	return nil
}

func appendJournalState(ctx context.Context, journalPath string, journal CommitJournal, state string) (caught error) {
	defer try.Return(&caught)
	revisionJournalMu.Lock()
	defer revisionJournalMu.Unlock()
	try.Check(checkContextOnly(ctx))
	journal.State = state
	data, err := json.Marshal(journal)
	try.RejectIf(err != nil, platform.CodeInternal, false, "正文恢复记录编码失败")
	file, err := openRevisionJournal(journalPath, true)
	try.Detail(err, normalizeDraftCommitError, "正文恢复日志不可写")
	defer file.Close()
	_, err = file.Write(append(data, '\n'))
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "正文恢复日志写入失败")
	try.RejectIf(file.Sync() != nil, platform.CodeDependencyUnavailable, true, "正文恢复日志持久化失败")
	return nil
}

// openRevisionJournal在共享journal锁内使用；拒绝路径替换、符号链接和多硬链接。
func openRevisionJournal(path string, appendMode bool) (_ *os.File, caught error) {
	defer try.Return(&caught)
	try.Check(lifecycle.ValidatePrivatePath(path, "regular-file", true))
	before, err := os.Lstat(path)
	missing := errors.Is(err, os.ErrNotExist)
	try.RejectIf(err != nil && !missing, platform.CodeDependencyUnavailable, true, "正文提交日志不可检查")
	if missing && !appendMode {
		return nil, os.ErrNotExist
	}
	flags := syscall.O_RDONLY | syscall.O_CLOEXEC | syscall.O_NOFOLLOW
	if appendMode {
		flags = syscall.O_WRONLY | syscall.O_APPEND | syscall.O_CLOEXEC | syscall.O_NOFOLLOW
		if missing {
			flags |= syscall.O_CREAT | syscall.O_EXCL
		}
	}
	fd, err := syscall.Open(path, flags, 0o600)
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "正文提交日志不可打开")
	file := os.NewFile(uintptr(fd), path)
	opened, err := file.Stat()
	if err != nil || (before != nil && !os.SameFile(before, opened)) {
		_ = file.Close()
		return nil, platform.NewError(platform.CodeIntegrityError, false, "正文提交日志打开期间身份变化")
	}
	if err := validateRevisionJournalFile(file); err != nil {
		_ = file.Close()
		return nil, err
	}
	return file, nil
}

func validateRevisionJournalFile(file *os.File) (caught error) {
	defer try.Return(&caught)
	try.Check(lifecycle.ValidatePrivatePath(file.Name(), "regular-file", false))
	current, err := os.Lstat(file.Name())
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "正文提交日志路径已变化")
	opened, err := file.Stat()
	try.RejectIf(err != nil || !opened.Mode().IsRegular() || !os.SameFile(current, opened), platform.CodeIntegrityError, false, "正文提交日志文件身份已变化")
	return nil
}

func syncDirectory(path string) (caught error) {
	return lifecycle.SyncDirectory(path)
}

func revisionBodyPath(root, siteID, documentID, revisionID string) string {
	return filepath.Join(root, siteID, documentID, revisionID+".json")
}

func checkContextOnly(ctx context.Context) error {
	select {
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return platform.NewError(platform.CodeDeadlineExceeded, true, "正文恢复已超过期限")
		}
		return platform.NewError(platform.CodeCancelled, true, "正文恢复已取消")
	default:
		return nil
	}
}

// WriteRevisionFileInput的CAS材料来自已授权上游，不从文件系统推测head。
type WriteRevisionFileInput struct {
	DocumentID           Identifier   `json:"documentId"`
	RevisionID           Identifier   `json:"revisionId"`
	Body                 DocumentBody `json:"body"`
	ExpectedHead         *Identifier  `json:"expectedHead"`
	ExpectedDraftVersion gen.Revision `json:"expectedDraftVersion"`
}
type WriteRevisionFileResult struct {
	Draft   DraftRevision `json:"draft"`
	Journal CommitJournal `json:"journal"`
}

// 私有根由单个content进程拥有；串行准备到Mark，避免并发同op回退JSONL状态。
var revisionWriteGate = make(chan struct{}, 1)

// WriteRevisionFile只准备不可变正文，业务head/ledger/refs/outbox仍由提交事务负责。
func WriteRevisionFile(ctx context.Context, op OperationContext, input WriteRevisionFileInput) (_ WriteRevisionFileResult, caught error) {
	defer try.Return(&caught)
	canonical := try.Value(CanonicalizeBody(CanonicalizeBodyInput{Body: input.Body}))
	store := try.Value(revisionFileStoreFromContext(ctx))
	root, path := try.Pair(revisionFileLocation(store, op, input.DocumentID, input.RevisionID))
	digest := try.Value(revisionPreparationDigest(op, input, canonical.ContentHash))
	select {
	case revisionWriteGate <- struct{}{}:
	case <-ctx.Done():
		return WriteRevisionFileResult{}, checkContextOnly(ctx)
	}
	defer func() { <-revisionWriteGate }()
	record, found := try.Pair(store.FindRevisionPreparation(ctx, op, digest))
	if !found {
		try.Value(ValidateBlockTree(ctx, op, ValidateBlockTreeInput{Body: input.Body, DocumentID: input.DocumentID}))
		limit := store.RevisionMaxDocumentBytes()
		try.RejectIf(limit < 1024 || limit > maxBodyBytes, platform.CodeDependencyUnavailable, true, "正文站点大小配置不可用")
		try.RejectIf(int64(len(canonical.UTF8)) > limit, platform.CodeValidation, false, "正文超过当前站点大小上限")
		createdAt := time.Now().UTC()
		now := platform.Timestamp(createdAt.Format(time.RFC3339Nano))
		candidate := WriteRevisionFileResult{Draft: DraftRevision{
			RevisionId: input.RevisionID, DocumentId: input.DocumentID, PreviousRevisionId: input.ExpectedHead, BodyHash: canonical.ContentHash,
			Object:          gen.ObjectRef{Owner: "content", ObjectId: input.RevisionID, Version: 1, Sha256: canonical.ContentHash, ByteSize: len(canonical.UTF8), MediaType: "application/json"},
			AuthorAccountId: op.Actor.SubjectID, CreatedAt: createdAt, DraftVersion: input.ExpectedDraftVersion + 1},
			Journal: CommitJournal{CommitID: platform.NewIdentifier(), OperationID: op.OperationID, DocumentID: input.DocumentID, RevisionID: input.RevisionID,
				BodyHash: canonical.ContentHash, ExpectedHead: input.ExpectedHead, State: "prepared", CreatedAt: now}}
		work, cancel, err := newRevisionWriteWindow(ctx, op, store)
		try.Check(err)
		record, err = store.PrepareRevision(work, op, digest, candidate)
		cancel()
		try.Check(err)
	}
	try.Check(validatePreparedMaterial(op, input, record.Result, canonical))
	switch record.State {
	case "prepared", "committed":
		// 已完成文件准备不再消耗新配额、生成新ID或追加PREPARED。
		if err := verifyRevisionMaterialFile(ctx, path, record.Result.Draft); err != nil {
			return WriteRevisionFileResult{}, quarantineRevisionMaterial(ctx, op, store, input, err)
		}
		return record.Result, nil
	case "preparing":
	case "aborted", "quarantined":
		return WriteRevisionFileResult{}, platform.NewError(platform.CodeConflict, false, "正文准备操作已终止或隔离")
	default:
		return WriteRevisionFileResult{}, platform.NewError(platform.CodeIntegrityError, false, "正文准备决定状态不合法")
	}
	if err := persistPreparedRevision(ctx, op, store, root, path, record.Result, []byte(canonical.UTF8)); err != nil {
		return WriteRevisionFileResult{}, quarantineRevisionMaterial(ctx, op, store, input, err)
	}
	work, cancel := try.Pair(newRevisionWriteWindow(ctx, op, store))
	err := store.MarkRevisionPrepared(work, op, record.Result.Journal.CommitID)
	cancel()
	try.Check(err)
	return record.Result, nil
}

func revisionPreparationDigest(op OperationContext, input WriteRevisionFileInput, bodyHash Hash) (_ Hash, caught error) {
	defer try.Return(&caught)
	raw := try.Value(platform.CanonicalJSON(struct {
		Caller, Actor, Site, Epoch, Action string
		DocumentID, RevisionID             Identifier
		ExpectedHead                       *Identifier
		ExpectedDraftVersion               gen.Revision
		BodyHash                           Hash
	}{op.CallerService, op.Actor.SubjectID, op.Actor.SiteID, op.DataEpoch, "content.WriteRevisionFile.v1", input.DocumentID, input.RevisionID, input.ExpectedHead, input.ExpectedDraftVersion, bodyHash}))
	return platform.HashBytes(raw), nil
}

func validatePreparedMaterial(op OperationContext, input WriteRevisionFileInput, result WriteRevisionFileResult, canonical CanonicalizeBodyResult) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(validateDraftCommitInput(op, CommitDraftJournalInput{Draft: result.Draft, Journal: result.Journal, ExpectedHead: input.ExpectedHead, ExpectedDraftVersion: input.ExpectedDraftVersion}) != nil, platform.CodeIntegrityError, false, "正文准备原材料与请求不一致")
	try.RejectIf(result.Draft.DocumentId != input.DocumentID || result.Draft.RevisionId != input.RevisionID || result.Draft.AuthorAccountId != op.Actor.SubjectID ||
		result.Draft.Object.ObjectId != input.RevisionID || result.Draft.Object.Version != 1 || result.Draft.Object.ByteSize != len(canonical.UTF8) ||
		result.Draft.BodyHash != canonical.ContentHash || Timestamp(result.Draft.CreatedAt.UTC().Format(time.RFC3339Nano)) != result.Journal.CreatedAt, platform.CodeIntegrityError, false, "正文准备结果归属或规范哈希不一致")
	return nil
}

func newRevisionWriteWindow(ctx context.Context, op OperationContext, store RevisionFileStore) (_ context.Context, _ context.CancelFunc, caught error) {
	defer try.Return(&caught)
	config := store.RevisionWriteWindow()
	try.RejectIf(config == nil, platform.CodeDependencyUnavailable, true, "正文安全写窗口未装配")
	work, view, cancel := try.Triple(lifecycle.NewWriteContext(platform.WithOperationContext(ctx, op), config))
	if view.DataEpoch != op.DataEpoch || store.RevisionDataEpoch() != op.DataEpoch {
		cancel()
		return nil, nil, platform.NewError(platform.CodeVersionMismatch, false, "正文安全窗口代次已变化")
	}
	return work, cancel, nil
}

func persistPreparedRevision(ctx context.Context, op OperationContext, store RevisionFileStore, root, path string, result WriteRevisionFileResult, raw []byte) (caught error) {
	defer try.Return(&caught)
	work, cancel := try.Pair(newRevisionWriteWindow(ctx, op, store))
	defer cancel()
	directory := filepath.Dir(path)
	journalPath := filepath.Join(root, journalRelativePath)
	for _, dir := range []string{directory, filepath.Dir(journalPath)} {
		try.Check(lifecycle.ValidatePrivatePath(dir, "directory", true))
		try.Check(checkContextOnly(work))
		try.RejectIf(os.MkdirAll(dir, 0o700) != nil, platform.CodeDependencyUnavailable, true, "正文私有目录不可建立")
		try.Check(lifecycle.ValidatePrivatePath(dir, "directory", false))
	}
	// 新建site/doc/journal的每层目录项都先持久化；不返回尚未持久的路径。
	for _, dir := range []string{root, filepath.Dir(directory), directory, filepath.Dir(journalPath)} {
		try.RejectIf(syncDirectory(dir) != nil, platform.CodeDependencyUnavailable, true, "正文私有目录不可持久化")
	}
	try.Check(lifecycle.ValidatePrivatePath(journalPath, "regular-file", true))
	try.Check(appendJournalState(work, journalPath, result.Journal, "prepared"))
	try.Check(lifecycle.ValidatePrivatePath(journalPath, "regular-file", false))
	try.Check(lifecycle.ValidatePrivatePath(path, "regular-file", true))
	if _, err := os.Lstat(path); err == nil {
		return verifyRevisionMaterialFile(work, path, result.Draft)
	} else if !errors.Is(err, os.ErrNotExist) {
		return platform.NewError(platform.CodeDependencyUnavailable, true, "正文不可检查")
	}
	try.Check(checkContextOnly(work))
	file, err := os.CreateTemp(directory, ".revision-*")
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "正文临时文件不可建立")
	temporary := file.Name()
	defer func() { _ = file.Close(); _ = os.Remove(temporary) }()
	if _, err := io.Copy(file, revisionContextReader{ctx: work, reader: bytes.NewReader(raw)}); err != nil {
		return normalizeDraftCommitError(err, "正文临时文件不可写")
	}
	try.RejectIf(file.Sync() != nil, platform.CodeDependencyUnavailable, true, "正文临时文件不可持久化")
	try.RejectIf(file.Close() != nil, platform.CodeDependencyUnavailable, true, "正文临时文件不可关闭")
	// 文件IO之后再取当前窗口，旧epoch或关闭屏障不执行rename。
	final, release := try.Pair(newRevisionWriteWindow(ctx, op, store))
	defer release()
	try.Check(checkContextOnly(final))
	try.Check(lifecycle.ValidatePrivatePath(path, "regular-file", true))
	if _, err := os.Lstat(path); err == nil {
		return verifyRevisionMaterialFile(final, path, result.Draft)
	} else if !errors.Is(err, os.ErrNotExist) {
		return platform.NewError(platform.CodeDependencyUnavailable, true, "正文安装目标不可检查")
	}
	try.RejectIf(os.Rename(temporary, path) != nil, platform.CodeDependencyUnavailable, true, "正文不可原子安装")
	try.RejectIf(syncDirectory(directory) != nil, platform.CodeDependencyUnavailable, true, "正文目录不可持久化")
	return verifyRevisionMaterialFile(final, path, result.Draft)
}

func verifyRevisionMaterialFile(ctx context.Context, path string, draft DraftRevision) (caught error) {
	defer try.Return(&caught)
	try.Check(lifecycle.ValidatePrivatePath(path, "regular-file", false))
	try.Check(verifyPreparedRevisionFile(ctx, path, draft))
	return lifecycle.ValidatePrivatePath(path, "regular-file", false)
}

func quarantineRevisionMaterial(ctx context.Context, op OperationContext, store RevisionFileStore, input WriteRevisionFileInput, cause error) error {
	return isolateRevisionRead(ctx, op, store, ReadRevisionBodyInput{DocumentID: input.DocumentID, RevisionID: input.RevisionID}, cause)
}
