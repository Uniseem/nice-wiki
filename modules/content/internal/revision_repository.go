// Package content 提供正文提交的事务边界。
package content

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/getkin/kin-openapi/openapi3"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/content/internal/gen"
)

// DraftRevision 是共享草稿的不可变正文版本。
type DraftRevision = gen.DraftRevision

// CommitDraftJournalInput 是草稿head提交的完整声明。
type CommitDraftJournalInput struct {
	Draft                DraftRevision `json:"draft"`
	Journal              CommitJournal `json:"journal"`
	ExpectedHead         *Identifier   `json:"expectedHead"`
	ExpectedDraftVersion gen.Revision  `json:"expectedDraftVersion"`
}

// CommitDraftJournalResult 是成功提交后的共享草稿版本。
type CommitDraftJournalResult struct {
	Draft DraftRevision `json:"draft"`
}

// DraftCommitRequest 是事务实现收到的已核验提交声明。
// BodyPath和CanonicalDigest只用于事务内定位与幂等，不得写入对外日志。
type DraftCommitRequest struct {
	Operation       OperationContext
	Input           CommitDraftJournalInput
	CanonicalDigest Hash
	BodyPath        string
}

// DraftCommitStore 是本域私有存储的装配边界。
// BeginDraftCommit必须打开同一个私有事务；事务实现负责数据库行CAS、稳定ID台账、
// COMMITTED journal、引用、receipt和outbox的原子提交；同head CAS登记稳定ID，本文档退役过的ID再次出现时重新启用。
type DraftCommitStore interface {
	RevisionRoot() string
	RevisionSiteID() Identifier
	BeginDraftCommit(context.Context, DraftCommitRequest) (DraftCommitTransaction, error)
}

// DraftCommitTransaction 是草稿提交的单事务操作集。
type DraftCommitTransaction interface {
	// FindReceipt按operationId和规范摘要查询已提交回执。命中时不得再次改head。
	FindReceipt(context.Context, Identifier, Hash) (CommitDraftJournalResult, bool, error)
	// ValidateFence在事务内核对当前编辑锁、fence和删除/屏障状态。
	ValidateFence(context.Context, CommitDraftJournalInput) error
	// Commit原子完成head/version CAS、ledger、COMMITTED journal、refs、receipt和outbox。
	Commit(context.Context, DraftCommitRequest) (CommitDraftJournalResult, error)
	// Rollback释放事务；已经成功Commit后不得调用。
	Rollback(context.Context) error
}

type draftCommitStoreContextKey struct{}

// WithDraftCommitStore 将受信本域私有提交存储放入调用上下文。
func WithDraftCommitStore(ctx context.Context, store DraftCommitStore) context.Context {
	return context.WithValue(ctx, draftCommitStoreContextKey{}, store)
}

func draftCommitStoreFromContext(ctx context.Context) (DraftCommitStore, bool) {
	store, ok := ctx.Value(draftCommitStoreContextKey{}).(DraftCommitStore)
	return store, ok
}

// CommitDraftJournal核验不可变正文文件后，以单个私有事务提交共享draft head。
// 具体数据库和outbox写入由DraftCommitTransaction实现，避免本域函数绕过事务边界。
func CommitDraftJournal(ctx context.Context, op OperationContext, input CommitDraftJournalInput) (result CommitDraftJournalResult, retErr error) {
	if err := validateDraftCommitInput(op, input); err != nil {
		return result, err
	}

	store, ok := draftCommitStoreFromContext(ctx)
	if !ok || store == nil {
		return result, platform.NewError(platform.CodeDependencyUnavailable, true, "正文提交存储未装配")
	}
	root, siteID, err := validateDraftCommitStore(store, op)
	if err != nil {
		return result, err
	}

	digest, err := draftCommitDigest(input)
	if err != nil {
		return result, platform.NewError(platform.CodeInternal, false, "正文提交摘要计算失败")
	}
	bodyPath := revisionBodyPath(root, siteID, input.Draft.DocumentId, input.Draft.RevisionId)
	request := DraftCommitRequest{
		Operation:       op,
		Input:           input,
		CanonicalDigest: digest,
		BodyPath:        bodyPath,
	}

	tx, err := store.BeginDraftCommit(ctx, request)
	if err != nil {
		return result, normalizeDraftCommitError(err, "正文提交事务不可用")
	}
	if tx == nil {
		return result, platform.NewError(platform.CodeDependencyUnavailable, true, "正文提交事务未装配")
	}
	finished := false
	defer func() {
		if finished {
			return
		}
		if rollbackErr := tx.Rollback(context.Background()); retErr == nil && rollbackErr != nil {
			retErr = normalizeDraftCommitError(rollbackErr, "正文提交事务回滚失败")
			result = CommitDraftJournalResult{}
		}
	}()

	// 已有receipt必须在正文核验前返回，保证客户端超时重试不重复改head。
	if receipt, found, err := tx.FindReceipt(ctx, op.OperationID, digest); err != nil {
		return result, normalizeDraftCommitError(err, "正文提交回执不可读")
	} else if found {
		if err := tx.Rollback(ctx); err != nil {
			return result, normalizeDraftCommitError(err, "正文原回执事务释放失败")
		}
		finished = true
		return receipt, nil
	}

	// 文件校验不得持有doc guard或SQL事务；fence只覆盖随后短提交。
	if err := verifyRevisionMaterialFile(ctx, bodyPath, input.Draft); err != nil {
		return result, err
	}
	if err := tx.ValidateFence(ctx, input); err != nil {
		return result, normalizeDraftCommitError(err, "正文提交fence校验失败")
	}

	result, err = tx.Commit(ctx, request)
	if err != nil {
		return CommitDraftJournalResult{}, normalizeDraftCommitError(err, "正文提交事务失败")
	}
	finished = true
	return result, nil
}

func validateDraftCommitInput(op OperationContext, input CommitDraftJournalInput) (caught error) {
	defer try.Return(&caught)
	draft := input.Draft
	journal := input.Journal
	try.RejectIf(!platform.ValidIdentifier(draft.DocumentId) || !platform.ValidIdentifier(draft.RevisionId) ||
		!platform.ValidIdentifier(draft.AuthorAccountId) || !platform.ValidIdentifier(journal.CommitID) ||
		!platform.ValidIdentifier(journal.OperationID) || !platform.ValidIdentifier(journal.DocumentID) ||
		!platform.ValidIdentifier(journal.RevisionID) || !platform.ValidHash(draft.BodyHash) ||
		!platform.ValidHash(journal.BodyHash), platform.CodeIntegrityError, false, "正文提交标识或哈希不合法")
	try.RejectIf(journal.OperationID != op.OperationID || journal.DocumentID != draft.DocumentId ||
		journal.RevisionID != draft.RevisionId || journal.BodyHash != draft.BodyHash ||
		journal.State != "prepared", platform.CodeIntegrityError, false, "正文提交日志与草稿不一致")
	try.RejectIf(!sameIdentifierPointer(input.ExpectedHead, draft.PreviousRevisionId) ||
		(input.ExpectedHead != nil && !platform.ValidIdentifier(*input.ExpectedHead)), platform.CodeVersionMismatch, false, "正文提交旧head不一致")
	try.RejectIf(!sameIdentifierPointer(input.ExpectedHead, journal.ExpectedHead), platform.CodeIntegrityError, false, "正文提交日志旧head不一致")
	try.RejectIf(input.ExpectedDraftVersion < 0 || draft.DraftVersion < 1 || draft.DraftVersion != input.ExpectedDraftVersion+1, platform.CodeVersionMismatch, false, "正文提交草稿版本不连续")
	try.RejectIf(draft.Object.Owner != "content" || !platform.ValidIdentifier(draft.Object.ObjectId) ||
		!platform.ValidHash(draft.Object.Sha256) || draft.Object.Sha256 != draft.BodyHash ||
		draft.Object.ByteSize < 0 || draft.Object.ByteSize > maxBodyBytes ||
		draft.Object.MediaType != "application/json" || draft.Object.Version < 1, platform.CodeIntegrityError, false, "正文对象引用不合法")
	try.RejectIf(!platform.ValidIdentifier(journal.CommitID) || journal.CreatedAt == "", platform.CodeIntegrityError, false, "正文提交日志字段不完整")
	if _, err := platform.ParseTimestamp(journal.CreatedAt); err != nil {
		return platform.NewError(platform.CodeIntegrityError, false, "正文提交日志时间不合法")
	}
	return nil
}

func validateDraftCommitStore(store DraftCommitStore, op OperationContext) (_ string, _ Identifier, caught error) {
	defer try.Return(&caught)
	root := store.RevisionRoot()
	try.RejectIf(root == "" || !filepath.IsAbs(root), platform.CodeDependencyUnavailable, true, "正文提交数据根不可用")
	root, err := filepath.Abs(filepath.Clean(root))
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "正文提交数据根不可用")
	siteID := store.RevisionSiteID()
	try.RejectIf(!platform.ValidIdentifier(siteID) || siteID != op.Actor.SiteID, platform.CodeDependencyUnavailable, true, "正文提交站点作用域不可用")
	return root, siteID, nil
}

func verifyPreparedRevisionFile(ctx context.Context, path string, draft DraftRevision) (caught error) {
	defer try.Return(&caught)
	try.Check(checkDraftCommitIOContext(ctx))
	info, err := os.Lstat(path)
	if err != nil {
		try.RejectIf(errors.Is(err, os.ErrNotExist), platform.CodeIntegrityError, false, "PREPARED正文不存在")
		return platform.NewError(platform.CodeDependencyUnavailable, true, "PREPARED正文不可检查")
	}
	try.RejectIf(info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Size() < 0 || info.Size() > maxBodyBytes, platform.CodeIntegrityError, false, "PREPARED正文文件类型或大小不合法")
	try.RejectIf(int64(draft.Object.ByteSize) != info.Size(), platform.CodeIntegrityError, false, "PREPARED正文大小不一致")
	file, err := os.Open(path)
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "PREPARED正文不可读")
	hasher := sha256.New()
	readSize, copyErr := io.CopyN(hasher, revisionContextReader{ctx: ctx, reader: file}, maxBodyBytes+1)
	if copyErr != nil && !errors.Is(copyErr, io.EOF) {
		_ = file.Close()
		return platform.NewError(platform.CodeDependencyUnavailable, true, "PREPARED正文读取失败")
	}
	if syncErr := file.Sync(); syncErr != nil {
		_ = file.Close()
		return platform.NewError(platform.CodeDependencyUnavailable, true, "PREPARED正文持久性校验失败")
	}
	try.RejectIf(file.Close() != nil, platform.CodeDependencyUnavailable, true, "PREPARED正文关闭失败")
	try.RejectIf(readSize != int64(draft.Object.ByteSize), platform.CodeIntegrityError, false, "PREPARED正文读取大小不一致")
	actualHash := hex.EncodeToString(hasher.Sum(nil))
	try.RejectIf(actualHash != string(draft.BodyHash), platform.CodeIntegrityError, false, "PREPARED正文哈希不一致")
	try.RejectIf(syncDirectory(filepath.Dir(path)) != nil, platform.CodeDependencyUnavailable, true, "PREPARED正文目录不可持久化")
	return nil
}

func checkDraftCommitIOContext(ctx context.Context) error {
	select {
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return platform.NewError(platform.CodeDeadlineExceeded, true, "正文提交已超过期限")
		}
		return platform.NewError(platform.CodeCancelled, true, "正文提交已取消")
	default:
		return nil
	}
}

func draftCommitDigest(input CommitDraftJournalInput) (_ Hash, caught error) {
	defer try.Return(&caught)
	data := try.Value(platform.CanonicalJSON(input))
	digest := sha256.Sum256(data)
	return Hash(hex.EncodeToString(digest[:])), nil
}

func sameIdentifierPointer(left, right *Identifier) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return *left == *right
}

func normalizeDraftCommitError(err error, fallback string) error {
	if err == nil {
		return nil
	}
	var platformErr *platform.Error
	if errors.As(err, &platformErr) {
		return err
	}
	return platform.NewError(platform.CodeDependencyUnavailable, true, "%s", fallback)
}

type ReadRevisionBodyInput struct {
	DocumentID   Identifier `json:"documentId"`
	RevisionID   Identifier `json:"revisionId"`
	ExpectedHash *Hash      `json:"expectedHash"`
}
type ReadRevisionBodyResult struct {
	Body   DocumentBody  `json:"body"`
	Object gen.ObjectRef `json:"object"`
}

// PreparedRevisionFile将准备原结果与当前私有决定区分，不改变原8字段JSONL格式。
// preparing表示准备材料已持久、文件尚未确认；prepared/committed重放原结果。
type PreparedRevisionFile struct {
	Result WriteRevisionFileResult
	State  string
}

type CommittedRevisionFile struct {
	Draft   DraftRevision
	Journal CommitJournal
}

// RevisionFileStore独立于草稿提交事务，允许真实准备存储先于完整提交链交付。
// 所有键固定caller/actor/site/dataEpoch/operation，摘要不含原始正文。
// 准备不能推进head、改变ledger或发布；业务提交仍由DraftCommitTransaction负责。
type RevisionFileStore interface {
	RevisionRoot() string
	RevisionDataEpoch() Identifier
	RevisionMaxDocumentBytes() int64
	RevisionWriteWindow() platform.WriteWindowConfig
	// Find合并私有决定/JSONL最新状态与COMMITTED receipt；已隔离/终止不复活。
	// 同键异摘要CONFLICT，COMMITTED优先，返回首次不可变原结果。
	FindRevisionPreparation(context.Context, OperationContext, Hash) (PreparedRevisionFile, bool, error)
	// Prepare原子持久preparing及原材料；并发同键返原结果，同revision归属冲突拒绝。
	PrepareRevision(context.Context, OperationContext, Hash, WriteRevisionFileResult) (PreparedRevisionFile, error)
	// Mark只在同scope/commitId内把preparing变prepared，终局不能降级。
	MarkRevisionPrepared(context.Context, OperationContext, Identifier) error
	// 只返回同site/doc/revision/epoch、未隔离且有COMMITTED资格的完整权威材料；
	// 方法内结束私有快照，不持事务跨后续文件IO。
	ReadCommittedRevision(context.Context, OperationContext, Identifier, Identifier) (CommittedRevisionFile, error)
	// 按持久决定COMMITTED优先隔离：已提交则关闭文档公开资格；
	// 未提交仅隔离该准备，不关闭另一个合法head。不改正文，不得假成功。
	QuarantineRevision(context.Context, OperationContext, Identifier, Identifier, string) error
}

type revisionFileStoreContextKey struct{}

// WithRevisionFileStore注入真实正文文件适配，不要求未交付的草稿事务。
func WithRevisionFileStore(ctx context.Context, store RevisionFileStore) context.Context {
	return context.WithValue(ctx, revisionFileStoreContextKey{}, store)
}

func revisionFileStoreFromContext(ctx context.Context) (RevisionFileStore, error) {
	if store, ok := ctx.Value(revisionFileStoreContextKey{}).(RevisionFileStore); ok && store != nil {
		return store, nil
	}
	if base, ok := draftCommitStoreFromContext(ctx); ok {
		if store, ok := base.(RevisionFileStore); ok {
			return store, nil
		}
	}
	return nil, platform.NewError(platform.CodeDependencyUnavailable, true, "正文文件私有存储未装配")
}

func revisionFileLocation(store RevisionFileStore, op OperationContext, documentID, revisionID Identifier) (_ string, _ string, caught error) {
	defer try.Return(&caught)
	root := store.RevisionRoot()
	try.RejectIf(root == "" || !filepath.IsAbs(root), platform.CodeDependencyUnavailable, true, "正文私有根不可用")
	try.RejectIf(store.RevisionDataEpoch() != op.DataEpoch, platform.CodeVersionMismatch, false, "正文文件存储代次已变化")
	site := op.Actor.SiteID
	// 此处只计算路径；首次站点绑定只能在PrepareRevision事务内，不能提前创建目录。
	try.RejectIf(!platform.ValidIdentifier(site) || site == "." || site == ".." || documentID == "." || documentID == "..", platform.CodeIntegrityError, false, "正文路径组件不合法")
	try.Check(lifecycle.ValidatePrivatePath(root, "directory", false))
	path := revisionBodyPath(root, site, documentID, revisionID)
	try.RejectIf(!pathWithin(filepath.Join(root, site), path), platform.CodeIntegrityError, false, "正文路径越过站点范围")
	return root, path, nil
}

// ReadRevisionBody从可信提交索引读精确COMMITTED文件，不按当前head猜历史哈希。
func ReadRevisionBody(ctx context.Context, op OperationContext, input ReadRevisionBodyInput) (_ ReadRevisionBodyResult, caught error) {
	defer try.Return(&caught)
	store := try.Value(revisionFileStoreFromContext(ctx))
	_, path := try.Pair(revisionFileLocation(store, op, input.DocumentID, input.RevisionID))
	record := try.Value(store.ReadCommittedRevision(ctx, op, input.DocumentID, input.RevisionID))
	if err := validateCommittedMaterial(input, record); err != nil {
		return ReadRevisionBodyResult{}, isolateRevisionRead(ctx, op, store, input, err)
	}
	if input.ExpectedHash != nil && *input.ExpectedHash != record.Draft.BodyHash {
		// 调用方的错误引用不能隔离一个与私有权威一致的文件。
		return ReadRevisionBodyResult{}, platform.NewError(platform.CodeIntegrityError, false, "请求正文哈希与已提交引用不一致")
	}
	raw, err := readImmutableRevision(ctx, path, record.Draft.Object)
	if err != nil {
		return ReadRevisionBodyResult{}, isolateRevisionRead(ctx, op, store, input, err)
	}
	body, err := decodeStoredBody(raw)
	if err != nil {
		return ReadRevisionBodyResult{}, isolateRevisionRead(ctx, op, store, input, err)
	}
	if _, err := ValidateBlockTree(ctx, op, ValidateBlockTreeInput{Body: body, DocumentID: input.DocumentID}); err != nil {
		return ReadRevisionBodyResult{}, isolateRevisionRead(ctx, op, store, input, platform.NewError(platform.CodeIntegrityError, false, "已提交正文语义不合法"))
	}
	canonical, err := CanonicalizeBody(CanonicalizeBodyInput{Body: body})
	if err != nil || canonical.ContentHash != record.Draft.BodyHash {
		return ReadRevisionBodyResult{}, isolateRevisionRead(ctx, op, store, input, platform.NewError(platform.CodeIntegrityError, false, "已提交正文不是规范编码"))
	}
	current, err := store.ReadCommittedRevision(ctx, op, input.DocumentID, input.RevisionID)
	try.Check(err)
	if current.Draft.Object != record.Draft.Object || !sameJournalIdentity(current.Journal, record.Journal) || current.Journal.State != "committed" {
		return ReadRevisionBodyResult{}, isolateRevisionRead(ctx, op, store, input, platform.NewError(platform.CodeIntegrityError, false, "正文读取期间提交资格发生矛盾"))
	}
	return ReadRevisionBodyResult{Body: body, Object: record.Draft.Object}, nil
}

func validateCommittedMaterial(input ReadRevisionBodyInput, record CommittedRevisionFile) error {
	draft, journal := record.Draft, record.Journal
	if !validCommitJournal(journal) || journal.State != "committed" || draft.DocumentId != input.DocumentID || draft.RevisionId != input.RevisionID ||
		journal.DocumentID != input.DocumentID || journal.RevisionID != input.RevisionID || journal.BodyHash != draft.BodyHash ||
		draft.DraftVersion < 1 || !platform.ValidIdentifier(draft.AuthorAccountId) || Timestamp(draft.CreatedAt.UTC().Format(time.RFC3339Nano)) != journal.CreatedAt || !sameIdentifierPointer(draft.PreviousRevisionId, journal.ExpectedHead) ||
		draft.Object.Owner != "content" || draft.Object.ObjectId != input.RevisionID || draft.Object.Version != 1 || draft.Object.Sha256 != draft.BodyHash ||
		draft.Object.MediaType != "application/json" || draft.Object.ByteSize < 0 || draft.Object.ByteSize > maxBodyBytes {
		return platform.NewError(platform.CodeIntegrityError, false, "已提交正文引用或归属不一致")
	}
	return nil
}

func readImmutableRevision(ctx context.Context, path string, object gen.ObjectRef) (_ []byte, caught error) {
	defer try.Return(&caught)
	try.Check(lifecycle.ValidatePrivatePath(path, "regular-file", false))
	info, err := os.Lstat(path)
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "已提交正文不存在")
	try.RejectIf(info.Size() != int64(object.ByteSize) || info.Size() > maxBodyBytes, platform.CodeIntegrityError, false, "正文文件大小不一致")
	file, err := os.Open(path)
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "正文文件不可读")
	defer file.Close()
	opened, err := file.Stat()
	try.RejectIf(err != nil || !os.SameFile(info, opened), platform.CodeIntegrityError, false, "正文文件身份已变化")
	raw, err := io.ReadAll(io.LimitReader(revisionContextReader{ctx: ctx, reader: file}, maxBodyBytes+1))
	try.Detail(err, normalizeDraftCommitError, "正文文件读取失败")
	try.RejectIf(len(raw) != object.ByteSize || len(raw) > maxBodyBytes || platform.HashBytes(raw) != object.Sha256, platform.CodeIntegrityError, false, "正文文件长度或哈希不一致")
	try.Check(lifecycle.ValidatePrivatePath(path, "regular-file", false))
	return raw, nil
}

type revisionContextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (reader revisionContextReader) Read(buffer []byte) (int, error) {
	if err := checkContextOnly(reader.ctx); err != nil {
		return 0, err
	}
	return reader.reader.Read(buffer)
}

var storedBodySchemaOnce sync.Once
var storedBodySchema *openapi3.Schema
var storedBodySchemaError error

// decodeStoredBody是持久文件边界：在此一次严格验证源schema，拒未知字段/版本。
func decodeStoredBody(raw []byte) (_ DocumentBody, caught error) {
	defer try.Return(&caught)
	try.RejectIf(!utf8.Valid(raw), platform.CodeIntegrityError, false, "正文文件不是UTF-8")
	var value map[string]any
	try.RejectIf(json.Unmarshal(raw, &value) != nil || value == nil, platform.CodeIntegrityError, false, "正文文件JSON不合法")
	if version := value["schemaVersion"]; version != float64(1) && version != float64(currentBodySchemaVersion) {
		return DocumentBody{}, platform.NewError(platform.CodeUnsupportedSchema, false, "正文格式版本不受支持")
	}
	storedBodySchemaOnce.Do(func() {
		spec, err := gen.GetSwagger()
		if err != nil {
			storedBodySchemaError = err
			return
		}
		ref := spec.Components.Schemas["DocumentBody"]
		if ref == nil || ref.Value == nil {
			storedBodySchemaError = errors.New("正文schema缺失")
			return
		}
		storedBodySchema = ref.Value
	})
	try.RejectIf(storedBodySchemaError != nil, platform.CodeDependencyUnavailable, true, "正文schema尚不可用")
	try.RejectIf(storedBodySchema.VisitJSON(value) != nil, platform.CodeIntegrityError, false, "正文文件不符合严格schema")
	var body DocumentBody
	try.RejectIf(json.Unmarshal(raw, &body) != nil, platform.CodeIntegrityError, false, "正文文件不可解码")
	return body, nil
}

func isolateRevisionRead(ctx context.Context, op OperationContext, store RevisionFileStore, input ReadRevisionBodyInput, cause error) error {
	var failure *platform.Error
	if !errors.As(cause, &failure) || (failure.Code != platform.CodeIntegrityError && failure.Code != platform.CodeUnsupportedSchema) {
		return cause
	}
	if err := store.QuarantineRevision(ctx, op, input.DocumentID, input.RevisionID, "body_integrity"); err != nil {
		return normalizeDraftCommitError(err, "正文损坏隔离决定不可持久化")
	}
	return cause
}
