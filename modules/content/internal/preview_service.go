package content

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"sync"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/content/internal/gen"
)

type CreatePreviewGrantInput = gen.CreatePreviewGrantInput
type CreatePreviewGrantResult = gen.CreatePreviewGrantResult
type ValidatePreviewGrantInput = gen.ValidatePreviewGrantInput
type ValidatePreviewGrantResult = gen.ValidatePreviewGrantResult

// 预览授权只存在内存里：有效期不超过 30 分钟，进程重启后失效，管理员重新点预览即可。
type previewRecord struct {
	grant     gen.PreviewGrant
	tokenHash [32]byte
	siteID    Identifier
	epoch     Identifier
}

var previews = struct {
	sync.Mutex
	byID map[Identifier]previewRecord
}{byID: map[Identifier]previewRecord{}}

const previewLifetime = 30 * time.Minute

// CreatePreviewGrant 给当前管理员签发草稿预览授权；草稿必须是文档当前共享草稿。
func CreatePreviewGrant(ctx context.Context, op OperationContext, input CreatePreviewGrantInput) (_ CreatePreviewGrantResult, caught error) {
	defer try.Return(&caught)
	runtime, err := draftRuntimeFromContext(ctx)
	try.Check(err)
	_, err = authorizeEditLock(ctx, op, runtime.Identity, "content.preview", "createPreviewGrant", input.DocumentId)
	try.Check(err)
	_, draft, err := runtime.Store.readDraftSnapshot(ctx, op, input.DocumentId)
	try.Check(err)
	try.RejectIf(draft.RevisionId != input.DraftRevisionId, platform.CodeVersionMismatch, false, "预览的草稿已不是当前草稿")
	raw := make([]byte, 32)
	_, err = rand.Read(raw)
	try.RejectIf(err != nil, platform.CodeInternal, false, "生成预览令牌失败")
	token := base64.RawURLEncoding.EncodeToString(raw)
	grant := gen.PreviewGrant{PreviewId: platform.NewIdentifier(), DocumentId: input.DocumentId, DraftRevisionId: input.DraftRevisionId,
		HolderAccountId: op.Actor.SubjectID, ExpiresAt: time.Now().UTC().Add(previewLifetime), Token: token}
	previews.Lock()
	defer previews.Unlock()
	now := time.Now()
	for id, record := range previews.byID {
		if record.grant.ExpiresAt.Before(now) {
			delete(previews.byID, id)
		}
	}
	previews.byID[grant.PreviewId] = previewRecord{grant: grant, tokenHash: sha256.Sum256([]byte(token)), siteID: op.Actor.SiteID, epoch: op.DataEpoch}
	return CreatePreviewGrantResult{Grant: grant}, nil
}

// ValidatePreviewGrant 每次渲染预览都重验：同一管理员、未过期、令牌一致、草稿仍是当前草稿。
func ValidatePreviewGrant(ctx context.Context, op OperationContext, input ValidatePreviewGrantInput) (_ ValidatePreviewGrantResult, caught error) {
	defer try.Return(&caught)
	runtime := try.Value(draftRuntimeFromContext(ctx))
	try.RejectIf(op.Actor.Kind != "admin" || input.AccountId != op.Actor.SubjectID, platform.CodeForbidden, false, "预览只对签发它的管理员有效")
	previews.Lock()
	record, found := previews.byID[input.PreviewId]
	previews.Unlock()
	digest := sha256.Sum256([]byte(input.Token))
	try.RejectIf(!found || subtle.ConstantTimeCompare(digest[:], record.tokenHash[:]) != 1 || record.grant.HolderAccountId != op.Actor.SubjectID ||
		record.siteID != op.Actor.SiteID || record.epoch != op.DataEpoch || time.Now().After(record.grant.ExpiresAt), platform.CodeNotFound, false, "预览不存在或已过期")
	metadata, draft := try.Pair(runtime.Store.readDraftSnapshot(ctx, op, record.grant.DocumentId))
	try.RejectIf(draft.RevisionId != record.grant.DraftRevisionId, platform.CodeStaleResult, false, "草稿已更新，请重新预览")
	files := runtime.Store.ConfigureRevisionStorage(RevisionStorageConfig{})
	body := try.Value(ReadRevisionBody(WithRevisionFileStore(ctx, files), op, ReadRevisionBodyInput{DocumentID: record.grant.DocumentId, RevisionID: draft.RevisionId, ExpectedHash: &draft.BodyHash}))
	return ValidatePreviewGrantResult{Body: body.Body, Metadata: metadata}, nil
}
