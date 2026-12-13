// Package content 实现正文文件及基于 SQLite 提交资格的恢复规则。
package content

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/content/internal/gen"
)

const (
	quarantineRelative = "quarantine"
	maxBodyBytes       = 16 << 20
)

// platform.OperationContext 是服务间调用的可信操作上下文。

// Identifier 是不透明的稳定标识符。
type Identifier = platform.Identifier

// Hash 是小写 SHA-256 哈希。
type Hash = platform.Hash

// Timestamp 是 RFC3339 UTC 时间。
type Timestamp = platform.Timestamp

func pathWithin(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && !filepath.IsAbs(rel) && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}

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

func syncDirectory(path string) error { return lifecycle.SyncDirectory(path) }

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

// 私有根由单个content进程拥有；串行准备到Mark，避免同操作并发改变准备状态。
var revisionWriteGate = make(chan struct{}, 1)

// WriteRevisionFile只准备不可变正文，业务head/ledger/refs/outbox仍由提交事务负责。
func WriteRevisionFile(ctx context.Context, op platform.OperationContext, input WriteRevisionFileInput) (_ WriteRevisionFileResult, caught error) {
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
		// 已完成文件准备直接复用原结果。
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
	if err := persistPreparedRevision(ctx, op, store, root, path, []byte(canonical.UTF8)); err != nil {
		return WriteRevisionFileResult{}, quarantineRevisionMaterial(ctx, op, store, input, err)
	}
	work, cancel := try.Pair(newRevisionWriteWindow(ctx, op, store))
	err := store.MarkRevisionPrepared(work, op, record.Result.Journal.CommitID)
	cancel()
	try.Check(err)
	return record.Result, nil
}

func revisionPreparationDigest(op platform.OperationContext, input WriteRevisionFileInput, bodyHash Hash) (_ Hash, caught error) {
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

func validatePreparedMaterial(op platform.OperationContext, input WriteRevisionFileInput, result WriteRevisionFileResult, canonical CanonicalizeBodyResult) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(validateDraftCommitInput(op, CommitDraftJournalInput{Draft: result.Draft, Journal: result.Journal, ExpectedHead: input.ExpectedHead, ExpectedDraftVersion: input.ExpectedDraftVersion}) != nil, platform.CodeIntegrityError, false, "正文准备原材料与请求不一致")
	try.RejectIf(result.Draft.DocumentId != input.DocumentID || result.Draft.RevisionId != input.RevisionID || result.Draft.AuthorAccountId != op.Actor.SubjectID ||
		result.Draft.Object.ObjectId != input.RevisionID || result.Draft.Object.Version != 1 || result.Draft.Object.ByteSize != len(canonical.UTF8) ||
		result.Draft.BodyHash != canonical.ContentHash || Timestamp(result.Draft.CreatedAt.UTC().Format(time.RFC3339Nano)) != result.Journal.CreatedAt, platform.CodeIntegrityError, false, "正文准备结果归属或规范哈希不一致")
	return nil
}

func newRevisionWriteWindow(ctx context.Context, op platform.OperationContext, store RevisionFileStore) (_ context.Context, _ context.CancelFunc, caught error) {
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

func persistPreparedRevision(ctx context.Context, op platform.OperationContext, store RevisionFileStore, root, path string, raw []byte) (caught error) {
	defer try.Return(&caught)
	work, cancel := try.Pair(newRevisionWriteWindow(ctx, op, store))
	defer cancel()
	directory := filepath.Dir(path)
	try.Check(lifecycle.ValidatePrivatePath(directory, "directory", true))
	try.Check(checkContextOnly(work))
	try.RejectIf(os.MkdirAll(directory, 0o700) != nil, platform.CodeDependencyUnavailable, true, "正文私有目录不可建立")
	try.Check(lifecycle.ValidatePrivatePath(directory, "directory", false))
	for _, dir := range []string{root, filepath.Dir(directory), directory} {
		try.RejectIf(syncDirectory(dir) != nil, platform.CodeDependencyUnavailable, true, "正文私有目录不可持久化")
	}
	try.Check(lifecycle.ValidatePrivatePath(path, "regular-file", true))
	if _, err := os.Lstat(path); err == nil {
		return verifyRevisionMaterialFile(work, path, DraftRevision{BodyHash: platform.HashBytes(raw), Object: gen.ObjectRef{ByteSize: len(raw), Sha256: platform.HashBytes(raw)}})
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
		return verifyRevisionMaterialFile(final, path, DraftRevision{BodyHash: platform.HashBytes(raw), Object: gen.ObjectRef{ByteSize: len(raw), Sha256: platform.HashBytes(raw)}})
	} else if !errors.Is(err, os.ErrNotExist) {
		return platform.NewError(platform.CodeDependencyUnavailable, true, "正文安装目标不可检查")
	}
	try.RejectIf(os.Rename(temporary, path) != nil, platform.CodeDependencyUnavailable, true, "正文不可原子安装")
	try.RejectIf(syncDirectory(directory) != nil, platform.CodeDependencyUnavailable, true, "正文目录不可持久化")
	return verifyRevisionMaterialFile(final, path, DraftRevision{BodyHash: platform.HashBytes(raw), Object: gen.ObjectRef{ByteSize: len(raw), Sha256: platform.HashBytes(raw)}})
}

func verifyRevisionMaterialFile(ctx context.Context, path string, draft DraftRevision) (caught error) {
	defer try.Return(&caught)
	try.Check(lifecycle.ValidatePrivatePath(path, "regular-file", false))
	try.Check(verifyPreparedRevisionFile(ctx, path, draft))
	return lifecycle.ValidatePrivatePath(path, "regular-file", false)
}

func quarantineRevisionMaterial(ctx context.Context, op platform.OperationContext, store RevisionFileStore, input WriteRevisionFileInput, cause error) error {
	return isolateRevisionRead(ctx, op, store, ReadRevisionBodyInput{DocumentID: input.DocumentID, RevisionID: input.RevisionID}, cause)
}
