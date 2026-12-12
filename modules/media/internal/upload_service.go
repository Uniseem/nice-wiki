// Package media 实现资源媒体域的上传校验前置规则。
package media

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/media/internal/gen"
)

// BeginUploadInput、BeginUploadResult、ReadUploadInput、ReadUploadResult、
// AbortUploadInput 和 AbortUploadResult 直接使用生成契约类型。
type BeginUploadInput = gen.BeginUploadInput
type BeginUploadResult = gen.BeginUploadResult
type ReadUploadInput struct {
	UploadId Identifier `json:"uploadId"`
}
type ReadUploadResult = gen.ReadUploadResult
type AbortUploadInput struct {
	UploadId Identifier `json:"uploadId"`
}
type AbortUploadResult = gen.AbortUploadResult

type siteConfigReader interface {
	ReadSiteConfig(ctx context.Context) (json.RawMessage, error)
}

type uploadSessionStore interface {
	CreateUpload(ctx context.Context, op OperationContext, session gen.UploadSession, quota uploadQuota, requestHash Hash) (gen.UploadSession, error)
	ReadUpload(ctx context.Context, uploadID Identifier) (gen.UploadSession, Identifier, error)
	AbortUpload(ctx context.Context, siteID, uploadID Identifier) error
}

var (
	activeSiteConfigReader   siteConfigReader
	activeSiteConfigReaderMu sync.RWMutex
)

// InstallSiteConfigReader 装配 site-config 的只读配置客户端。上传配额只
// 来自版本化 site-config 响应，不从请求或本地默认值推断。
func InstallSiteConfigReader(reader siteConfigReader) error {
	if reader == nil {
		return platform.NewError(platform.CodeValidation, false, "site-config客户端缺失")
	}
	activeSiteConfigReaderMu.Lock()
	activeSiteConfigReader = reader
	activeSiteConfigReaderMu.Unlock()
	return nil
}

func currentSiteConfigReader() siteConfigReader {
	activeSiteConfigReaderMu.RLock()
	defer activeSiteConfigReaderMu.RUnlock()
	return activeSiteConfigReader
}

type siteConfigQuotaResponse struct {
	Config struct {
		SiteID         Identifier `json:"siteId"`
		ResourceLimits struct {
			MaxUploadBytes       int   `json:"maxUploadBytes"`
			SiteStorageBytes     int64 `json:"siteStorageBytes"`
			MaxUploadConcurrency int   `json:"maxUploadConcurrency"`
		} `json:"resourceLimits"`
	} `json:"config"`
}

// BeginUpload 校验上传声明、读取站点配额并创建 receiving 会话。具体 HTTP
// JSON/权限入口仍由本域 OpenAPI 装配工作包接入；本函数不暴露任何本地路径。
func BeginUpload(ctx context.Context, op OperationContext, input BeginUploadInput) (_ BeginUploadResult, caught error) {
	defer try.Return(&caught)
	try.Check(validateUploadActor(op, "media.upload"))
	store, ok := currentBlobStore().(*localBlobStore)
	try.RejectIf(!ok, platform.CodeDependencyUnavailable, true, "媒体上传存储未装配")
	try.RejectIf(op.DataEpoch != store.openedEpoch, platform.CodeVersionMismatch, false, "上传不属于已打开活动代次")
	requestHash := try.Value(hashBeginUploadRequest(op, input))
	original, found := try.Pair(store.replayBeginUpload(ctx, op, store.db, requestHash))
	if found {
		return BeginUploadResult{Upload: original}, nil
	}
	work, cancel := try.Pair(store.mediaWriteContext(ctx, op))
	defer cancel()
	name := try.Value(NormalizeOriginalName(NormalizeOriginalNameInput{OriginalName: input.OriginalName}))
	reader := currentSiteConfigReader()
	try.RejectIf(reader == nil, platform.CodeDependencyUnavailable, true, "站点资源配额未装配")
	quotaOp, _ := platform.OperationContextFrom(work)
	quotaOp.CallerService = "media"
	quotaOp.Actor = platform.AuthContext{Kind: "service", SubjectID: "media", SiteID: op.Actor.SiteID, ExpiresAt: quotaOp.Deadline}
	quotaCtx := platform.WithOperationContext(platform.WithPortalProof(work, ""), quotaOp)
	quota := try.Value(readUploadQuota(quotaCtx, reader, op.Actor.SiteID))
	session := gen.UploadSession{ExpectedBytes: input.ByteSize, ExpectedSha256: input.Sha256, ExpiresAt: time.Now().UTC().Add(24 * time.Hour), Kind: gen.UploadSessionKind(input.Kind), OriginalName: name.SafeName, ReceivedBytes: 0, Revision: 0, SiteId: op.Actor.SiteID, State: gen.Receiving, UploadId: platform.NewIdentifier()}
	created, err := store.CreateUpload(ctx, op, session, quota, requestHash)
	return BeginUploadResult{Upload: created}, err
}

// ReadUpload 只返回上传状态、offset和期限，不返回临时路径或内部句柄。
func ReadUpload(ctx context.Context, op OperationContext, input ReadUploadInput) (_ ReadUploadResult, caught error) {
	defer try.Return(&caught)
	workCtx, cancel := try.Pair(uploadOperationContext(ctx, op))
	defer cancel()
	try.RejectIf(!validIdentifier(input.UploadId) || !validIdentifier(op.Actor.SiteID) || !validIdentifier(op.Actor.SubjectID), platform.CodeValidation, false, "上传查询参数不合法")
	store := currentBlobStore()
	uploadStore, ok := store.(uploadSessionStore)
	try.RejectIf(!ok, platform.CodeDependencyUnavailable, true, "媒体上传存储尚未装配")
	session, owner := try.Pair(uploadStore.ReadUpload(workCtx, input.UploadId))
	try.RejectIf(session.SiteId != op.Actor.SiteID || (!hasGrant(op.Actor.Grants, "media.manage") &&
		(!hasGrant(op.Actor.Grants, "media.upload") || owner != op.Actor.SubjectID)), platform.CodeForbidden, false, "无权读取该上传")
	return ReadUploadResult{Upload: session}, nil
}

// AbortUpload 只允许上传者取消 receiving 会话；已完成资源不通过此入口
// 删除，重复取消已结束临时会话保持成功幂等。
func AbortUpload(ctx context.Context, op OperationContext, input AbortUploadInput) (_ AbortUploadResult, caught error) {
	defer try.Return(&caught)
	workCtx, cancel := try.Pair(uploadOperationContext(ctx, op))
	defer cancel()
	try.Check(validateUploadActor(op, "media.upload"))
	try.RejectIf(!validIdentifier(input.UploadId), platform.CodeValidation, false, "上传标识不合法")
	store := currentBlobStore()
	uploadStore, ok := store.(uploadSessionStore)
	try.RejectIf(!ok, platform.CodeDependencyUnavailable, true, "媒体上传存储尚未装配")
	session, owner := try.Pair(uploadStore.ReadUpload(workCtx, input.UploadId))
	try.RejectIf(session.SiteId != op.Actor.SiteID || owner != op.Actor.SubjectID, platform.CodeForbidden, false, "无权取消该上传")
	try.Check(uploadStore.AbortUpload(workCtx, op.Actor.SiteID, input.UploadId))
	return AbortUploadResult{Aborted: true}, nil
}

func validateUploadActor(op OperationContext, grant string) error {
	if op.Actor.Kind != "admin" || op.Actor.SessionID == "" || (!hasGrant(op.Actor.Grants, grant) && !hasGrant(op.Actor.Grants, "superadmin")) {
		return platform.NewError(platform.CodeForbidden, false, "当前管理会话缺少上传权限")
	}
	return nil
}

func hasGrant(grants []string, expected string) bool {
	for _, grant := range grants {
		if grant == expected {
			return true
		}
	}
	return false
}

func readUploadQuota(ctx context.Context, reader siteConfigReader, siteID Identifier) (_ uploadQuota, caught error) {
	defer try.Return(&caught)
	raw, err := reader.ReadSiteConfig(ctx)
	try.Detail(err, mapBlobStoreError, "读取站点资源配额失败")
	var response siteConfigQuotaResponse
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	if err := decoder.Decode(&response); err != nil || response.Config.SiteID != siteID {
		return uploadQuota{}, platform.NewError(platform.CodeIntegrityError, false, "站点资源配额响应不合法")
	}
	limits := response.Config.ResourceLimits
	try.RejectIf(limits.MaxUploadBytes < 1 || limits.MaxUploadBytes > int(maxUploadBytes) ||
		limits.SiteStorageBytes < 1 || limits.MaxUploadConcurrency < 1, platform.CodeIntegrityError, false, "站点资源配额范围不合法")
	return uploadQuota{
		MaxUploadBytes:       limits.MaxUploadBytes,
		SiteStorageBytes:     limits.SiteStorageBytes,
		MaxUploadConcurrency: limits.MaxUploadConcurrency,
	}, nil
}

func hashBeginUploadRequest(op OperationContext, input BeginUploadInput) (Hash, error) {
	raw, err := platform.CanonicalJSON(struct {
		Kind      string           `json:"kind"`
		Caller    string           `json:"caller"`
		Actor     Identifier       `json:"actor"`
		SiteID    Identifier       `json:"siteId"`
		DataEpoch Identifier       `json:"dataEpoch"`
		Input     BeginUploadInput `json:"input"`
	}{"begin_upload", op.CallerService, op.Actor.SubjectID, op.Actor.SiteID, op.DataEpoch, input})
	if err != nil {
		return "", platform.NewError(platform.CodeIntegrityError, false, "上传业务摘要无法编码")
	}
	return platform.HashBytes(raw), nil
}

type CompleteUploadInput struct {
	UploadId         Identifier   `json:"uploadId"`
	ExpectedRevision gen.Revision `json:"expectedRevision"`
}
type CompleteUploadResult = gen.CompleteUploadResult

type completionProblem struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable"`
}
type completionReceipt struct {
	Version int                `json:"version"`
	Kind    string             `json:"kind"`
	Asset   *gen.Asset         `json:"asset"`
	Problem *completionProblem `json:"problem"`
}

func hashCompleteRequest(op OperationContext, input CompleteUploadInput) (Hash, error) {
	raw, err := platform.CanonicalJSON(struct {
		Kind      string              `json:"kind"`
		Caller    string              `json:"caller"`
		Actor     Identifier          `json:"actor"`
		SiteID    Identifier          `json:"siteId"`
		DataEpoch Identifier          `json:"dataEpoch"`
		Input     CompleteUploadInput `json:"input"`
	}{"complete_upload", op.CallerService, op.Actor.SubjectID, op.Actor.SiteID, op.DataEpoch, input})
	if err != nil {
		return "", platform.NewError(platform.CodeIntegrityError, false, "完成上传摘要无法编码")
	}
	return platform.HashBytes(raw), nil
}

// replayCompletion 只读取首次快照；不从当前资源或已变化的会话重建结果。
func (s *localBlobStore) replayCompletion(ctx context.Context, op OperationContext, input CompleteUploadInput, hash Hash) (CompleteUploadResult, bool, error) {
	var storedHash, id string
	var raw, rawHash sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT request_hash,upload_id,CASE WHEN length(CAST(result_json AS BLOB))<=16777216 THEN result_json ELSE NULL END,result_hash FROM upload_receipts WHERE operation_id=?`, op.OperationID).Scan(&storedHash, &id, &raw, &rawHash)
	if errors.Is(err, sql.ErrNoRows) {
		return CompleteUploadResult{}, false, nil
	}
	if err != nil {
		return CompleteUploadResult{}, false, mapMediaDBError(err, "读取完成上传原回执失败")
	}
	if storedHash != hash || id != input.UploadId {
		return CompleteUploadResult{}, true, platform.NewError(platform.CodeConflict, false, "operationId已绑定不同上传材料")
	}
	record, found, err := readUploadRow(ctx, s.db, id, s.validateUpload)
	if err != nil {
		return CompleteUploadResult{}, true, err
	}
	if !found {
		return CompleteUploadResult{}, true, platform.NewError(platform.CodeIntegrityError, false, "完成原回执缺少来源上传")
	}
	if record.createdBy != op.Actor.SubjectID || record.session.SiteId != op.Actor.SiteID {
		return CompleteUploadResult{}, true, platform.NewError(platform.CodeForbidden, false, "完成原回执不属于当前主体或站点")
	}
	if record.dataEpoch == "" || record.dataEpoch != op.DataEpoch {
		return CompleteUploadResult{}, true, platform.NewError(platform.CodeVersionMismatch, false, "上传创建代次未知或已变化")
	}
	if !raw.Valid || !rawHash.Valid || platform.HashBytes([]byte(raw.String)) != rawHash.String {
		return CompleteUploadResult{}, true, platform.NewError(platform.CodeIntegrityError, false, "完成上传原结果损坏")
	}
	var receipt completionReceipt
	decoder := json.NewDecoder(strings.NewReader(raw.String))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&receipt) != nil || receipt.Version != 1 || receipt.Kind != "complete_upload" || (receipt.Asset == nil) == (receipt.Problem == nil) {
		return CompleteUploadResult{}, true, platform.NewError(platform.CodeIntegrityError, false, "完成上传原结果封套不合法")
	}
	if receipt.Problem != nil {
		p := receipt.Problem
		if !completionRejectionCode(p.Code) || p.Retryable || p.Message == "" || len(p.Message) > 1024 {
			return CompleteUploadResult{}, true, platform.NewError(platform.CodeIntegrityError, false, "完成上传原错误不合法")
		}
		return CompleteUploadResult{}, true, platform.NewError(p.Code, p.Retryable, "%s", p.Message)
	}
	asset := *receipt.Asset
	assetRaw, err := json.Marshal(asset)
	if err != nil || s.validateAsset(assetRaw) != nil || asset.SiteId != op.Actor.SiteID || asset.Ref.Sha256 != record.session.ExpectedSha256 || asset.Ref.ByteSize != record.session.ExpectedBytes || asset.Kind != gen.AssetKind(record.session.Kind) || asset.State != gen.AssetStateReady {
		return CompleteUploadResult{}, true, platform.NewError(platform.CodeIntegrityError, false, "完成上传原资源与来源不符")
	}
	return CompleteUploadResult{Asset: asset}, true, nil
}

func completionRejectionCode(code string) bool {
	switch code {
	case platform.CodeValidation, platform.CodeUnsupportedSchema, platform.CodeUnsupportedCapability, platform.CodeIntegrityError:
		return true
	}
	return false
}

// CompleteUpload 在同一上传互斥边界内完成校验、不可变文件及首次结果提交。
func CompleteUpload(ctx context.Context, op OperationContext, input CompleteUploadInput) (_ CompleteUploadResult, caught error) {
	defer try.Return(&caught)
	try.Check(validateUploadActor(op, "media.upload"))
	s, ok := currentBlobStore().(*localBlobStore)
	try.RejectIf(!ok, platform.CodeDependencyUnavailable, true, "媒体上传存储未装配")
	try.RejectIf(op.DataEpoch != s.openedEpoch, platform.CodeVersionMismatch, false, "完成上传不属于已打开活动代次")
	hash := try.Value(hashCompleteRequest(op, input))
	s.mu.Lock()
	defer s.mu.Unlock()
	original, found, err := s.replayCompletion(ctx, op, input, hash)
	if err != nil || found {
		return original, err
	}
	var chunk string
	if err := s.db.QueryRowContext(ctx, `SELECT operation_id FROM upload_chunks WHERE operation_id=?`, op.OperationID).Scan(&chunk); err == nil {
		return CompleteUploadResult{}, platform.NewError(platform.CodeConflict, false, "operationId已绑定上传分块")
	} else if !errors.Is(err, sql.ErrNoRows) {
		return CompleteUploadResult{}, mapMediaDBError(err, "读取上传操作绑定失败")
	}
	work, cancel, err := s.mediaWriteContext(ctx, op)
	try.Check(err)
	defer cancel()
	record, found, err := readUploadRow(work, s.db, input.UploadId, s.validateUpload)
	try.Check(err)
	try.RejectIf(!found, platform.CodeNotFound, false, "上传不存在")
	try.RejectIf(record.createdBy != op.Actor.SubjectID || record.session.SiteId != op.Actor.SiteID, platform.CodeForbidden, false, "只能完成本人同站点上传")
	try.RejectIf(record.dataEpoch == "" || record.dataEpoch != op.DataEpoch, platform.CodeVersionMismatch, false, "上传创建代次未知或已变化")
	try.RejectIf(record.session.State != gen.Receiving || !record.session.ExpiresAt.After(time.Now()), platform.CodeConflict, false, "上传已结束或到期")
	try.RejectIf(record.session.Revision != input.ExpectedRevision, platform.CodeVersionMismatch, false, "上传revision已变化")
	try.RejectIf(record.session.ReceivedBytes != record.session.ExpectedBytes, platform.CodeConflict, false, "上传字节尚未收齐")
	root, err := s.openMediaRoot()
	try.Check(err)
	defer root.Close()
	file, err := s.reconcileUploadFile(work, op, root, record, true)
	try.Check(err)
	file.Close()
	digest, err := HashUpload(work, op, HashUploadInput{UploadID: input.UploadId})
	try.Check(err)
	if digest.SHA256 != record.session.ExpectedSha256 || digest.ByteSize != record.session.ExpectedBytes {
		return CompleteUploadResult{}, s.rejectCompletion(ctx, op, input, record, hash, platform.NewError(platform.CodeIntegrityError, false, "上传完整SHA或长度与声明不一致"))
	}
	metadata, err := SniffAssetType(work, op, SniffAssetTypeInput{UploadID: input.UploadId})
	if err == nil {
		_, err = ValidateAssetPayload(work, op, ValidateAssetPayloadInput{UploadID: input.UploadId, Kind: metadata.Kind, MediaType: metadata.MediaType})
	}
	if err != nil {
		var problem *platform.Error
		if errors.As(err, &problem) && completionRejectionCode(problem.Code) {
			return CompleteUploadResult{}, s.rejectCompletion(ctx, op, input, record, hash, problem)
		}
		return CompleteUploadResult{}, err
	}
	result, err := CommitAssetBlob(work, op, CommitAssetBlobInput{UploadID: input.UploadId, SHA256: digest.SHA256, MediaType: metadata.MediaType, ExpectedRevision: input.ExpectedRevision, RequestHash: hash, Animated: metadata.Animated, Width: metadata.Width, Height: metadata.Height})
	return CompleteUploadResult{Asset: result.Asset}, err
}

func (s *localBlobStore) rejectCompletion(ctx context.Context, op OperationContext, input CompleteUploadInput, record storedUpload, hash Hash, problem *platform.Error) (caught error) {
	defer try.Return(&caught)
	work, cancel := try.Pair(s.mediaWriteContext(ctx, op))
	defer cancel()
	tx, err := s.db.BeginTx(work, nil)
	try.Detail(err, mapMediaDBError, "开始上传拒绝事务失败")
	defer tx.Rollback()
	record.session.State = gen.UploadSessionState("blocked")
	record.session.Revision++
	try.Check(s.casCompleteSession(work, tx, op, input, record))
	receipt := completionReceipt{Version: 1, Kind: "complete_upload", Problem: &completionProblem{Code: problem.Code, Message: problem.Message, Retryable: false}}
	try.Check(writeCompletionReceipt(work, tx, op, input.UploadId, hash, receipt))
	try.Detail(tx.Commit(), mapMediaDBError, "提交上传拒绝结果失败")
	return problem
}

func (s *localBlobStore) casCompleteSession(ctx context.Context, tx *sql.Tx, op OperationContext, input CompleteUploadInput, record storedUpload) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(!record.session.ExpiresAt.After(time.Now()), platform.CodeConflict, false, "上传在完成提交前已到期")
	raw, err := platform.CanonicalJSON(record.session)
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "完成上传状态无法编码")
	result, err := tx.ExecContext(ctx, `UPDATE upload_sessions SET state=?,session_json=?,updated_at=? WHERE upload_id=? AND site_id=? AND created_by=? AND data_epoch=? AND state='receiving' AND json_extract(session_json,'$.revision')=? AND json_extract(session_json,'$.receivedBytes')=expected_bytes`, record.session.State, string(raw), platform.Now(), input.UploadId, op.Actor.SiteID, op.Actor.SubjectID, op.DataEpoch, input.ExpectedRevision)
	try.Detail(err, mapMediaDBError, "CAS完成上传失败")
	count, err := result.RowsAffected()
	try.RejectIf(err != nil || count != 1, platform.CodeVersionMismatch, false, "上传状态或revision已变化")
	return nil
}

func writeCompletionReceipt(ctx context.Context, tx *sql.Tx, op OperationContext, uploadID Identifier, hash Hash, receipt completionReceipt) error {
	raw, err := platform.CanonicalJSON(receipt)
	if err != nil {
		return platform.NewError(platform.CodeIntegrityError, false, "完成上传原结果无法编码")
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO upload_receipts(operation_id,request_hash,upload_id,created_at,result_json,result_hash) VALUES(?,?,?,?,?,?)`, op.OperationID, hash, uploadID, platform.Now(), string(raw), platform.HashBytes(raw)); err != nil {
		return mapMediaDBError(err, "写入完成上传原回执失败")
	}
	return nil
}

// OperationContext 是服务间可信操作上下文的本域别名。
type OperationContext = platform.OperationContext

// Hash 与公共 schema 的 SHA-256 标量对应。
type Hash = platform.Hash

// Identifier 与公共 schema 的不透明标识符对应。
type Identifier = platform.Identifier

// NormalizeOriginalNameInput 是展示文件名规范化输入。
type NormalizeOriginalNameInput struct {
	OriginalName string `json:"originalName"`
}

// NormalizeOriginalNameResult 是展示文件名规范化结果。
type NormalizeOriginalNameResult struct {
	SafeName string `json:"safeName"`
}

// HashUploadInput 是上传临时对象摘要计算输入。
type HashUploadInput struct {
	UploadID Identifier `json:"uploadId"`
}

// HashUploadResult 是上传临时对象摘要计算结果。
type HashUploadResult struct {
	SHA256   Hash `json:"sha256"`
	ByteSize int  `json:"byteSize"`
}

const (
	originalNameMaxRunes = 255
	maxUploadBytes       = int64(2147483648)
	hashBufferSize       = 64 * 1024
)

// NormalizeOriginalName 去掉路径组件、控制字符和双向控制符，仅保留安全
// 展示名。结果不参与任何文件路径拼接；空名、非法 UTF-8 和 . / .. 均拒绝。
func NormalizeOriginalName(input NormalizeOriginalNameInput) (_ NormalizeOriginalNameResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(!utf8.ValidString(input.OriginalName) || utf8.RuneCountInString(input.OriginalName) < 1 ||
		utf8.RuneCountInString(input.OriginalName) > originalNameMaxRunes, platform.CodeValidation, false, "文件名编码不合法")

	components := strings.FieldsFunc(input.OriginalName, func(r rune) bool {
		return r == '/' || r == '\\'
	})
	try.RejectIf(len(components) == 0, platform.CodeValidation, false, "文件名不能为空")

	component := components[len(components)-1]
	var builder strings.Builder
	builder.Grow(len(component))
	for _, r := range component {
		if unicode.IsControl(r) || isBidiControl(r) {
			continue
		}
		builder.WriteRune(r)
	}

	safeName := strings.TrimSpace(builder.String())
	try.RejectIf(safeName == "" || safeName == "." || safeName == ".." ||
		!utf8.ValidString(safeName) || utf8.RuneCountInString(safeName) > originalNameMaxRunes, platform.CodeValidation, false, "文件名不合法")

	return NormalizeOriginalNameResult{SafeName: safeName}, nil
}

// HashUpload 在服务生成的临时对象上以固定 64KiB 缓冲流式计算 SHA-256。
// 临时对象的打开和生命周期由本域私有存储边界提供；未装配时明确返回依赖
// 不可用，不能把未知对象状态当成空文件或成功。
func HashUpload(ctx context.Context, op OperationContext, input HashUploadInput) (_ HashUploadResult, caught error) {
	defer try.Return(&caught)
	workCtx, cancel := try.Pair(uploadOperationContext(ctx, op))
	defer cancel()

	try.RejectIf(!validIdentifier(input.UploadID), platform.CodeValidation, false, "上传标识不合法")
	store := currentBlobStore()
	try.RejectIf(store == nil, platform.CodeDependencyUnavailable, true, "媒体私有存储尚未装配")

	reader, err := store.OpenUpload(workCtx, input.UploadID)
	try.Detail(err, mapBlobStoreError, "读取上传临时对象失败")
	defer func() { _ = reader.Close() }()

	hasher := sha256.New()
	buffer := make([]byte, hashBufferSize)
	var byteSize int64
	for {
		select {
		case <-workCtx.Done():
			return HashUploadResult{}, contextError(workCtx.Err())
		default:
		}

		readSize, readErr := reader.Read(buffer)
		try.RejectIf(readSize < 0 || readSize > len(buffer), platform.CodeIntegrityError, false, "上传对象读取结果不合法")
		if readSize > 0 {
			try.RejectIf(byteSize > maxUploadBytes-int64(readSize), platform.CodeIntegrityError, false, "上传对象超过大小上限")
			if _, err := hasher.Write(buffer[:readSize]); err != nil {
				return HashUploadResult{}, platform.NewError(platform.CodeIntegrityError, false, "计算上传对象摘要失败")
			}
			byteSize += int64(readSize)
		}
		try.RejectIf(readSize == 0 && readErr == nil, platform.CodeIntegrityError, false, "上传对象读取无进展")
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return HashUploadResult{}, mapBlobStoreError(readErr, "读取上传临时对象失败")
		}
	}

	try.RejectIf(byteSize < 1, platform.CodeIntegrityError, false, "上传对象不能为空")
	digest := hasher.Sum(nil)
	return HashUploadResult{
		SHA256:   Hash(hex.EncodeToString(digest)),
		ByteSize: int(byteSize),
	}, nil
}

func uploadOperationContext(ctx context.Context, op OperationContext) (_ context.Context, _ context.CancelFunc, caught error) {
	defer try.Return(&caught)
	try.RejectIf(ctx == nil, platform.CodeValidation, false, "操作上下文缺失")
	try.Check(contextError(ctx.Err()))
	if op.Deadline == "" {
		return ctx, func() {}, nil
	}

	deadline := try.Value(platform.ParseTimestamp(op.Deadline))
	try.RejectIf(!deadline.After(time.Now()), platform.CodeDeadlineExceeded, true, "操作期限已到")
	workCtx, cancel := context.WithDeadline(ctx, deadline)
	return workCtx, cancel, nil
}

func contextError(err error) error {
	switch err {
	case nil:
		return nil
	case context.Canceled:
		return platform.NewError(platform.CodeCancelled, true, "操作已取消")
	case context.DeadlineExceeded:
		return platform.NewError(platform.CodeDeadlineExceeded, true, "操作期限已到")
	default:
		return platform.NewError(platform.CodeDependencyUnavailable, true, "操作上下文不可用")
	}
}

func validIdentifier(value Identifier) bool {
	if len(value) < 1 || len(value) > 128 {
		return false
	}
	for _, r := range value {
		if (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') ||
			(r >= '0' && r <= '9') || r == '.' || r == '_' || r == ':' || r == '-' {
			continue
		}
		return false
	}
	return true
}

func validHash(value Hash) bool {
	if len(value) != sha256.Size*2 {
		return false
	}
	for _, r := range value {
		if (r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') {
			continue
		}
		return false
	}
	return true
}

func isBidiControl(r rune) bool {
	switch {
	case r == '\u061c', r == '\u200e', r == '\u200f':
		return true
	case r >= '\u202a' && r <= '\u202e':
		return true
	case r >= '\u2066' && r <= '\u2069':
		return true
	default:
		return false
	}
}
