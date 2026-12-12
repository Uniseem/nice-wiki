package media

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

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
