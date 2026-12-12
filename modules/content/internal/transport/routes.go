package transport

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/getkin/kin-openapi/openapi3"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/apivalidate"
	"nice-wiki/libs/platform/problem"
	"nice-wiki/libs/platform/try"
	content "nice-wiki/modules/content/internal"
)

type request struct {
	*http.Request
	ctx context.Context
	op  platform.OperationContext
}

type action func(request) (any, error)
type operation[I, O any] func(context.Context, platform.OperationContext, I) (O, error)

// body 只解码已按合同校验的业务字段。文档标识始终取自已匹配的路径。
func body[I, O any](run operation[I, O], message string, documentID func(*I) *string) action {
	return func(r request) (any, error) {
		var input I
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			return nil, platform.NewError(platform.CodeValidation, false, "%s", message)
		}
		if documentID != nil {
			*documentID(&input) = r.PathValue("documentId")
		}
		return run(r.ctx, r.op, input)
	}
}

func optional(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func page(r request) content.ReferencePageRequest {
	query := r.URL.Query()
	limit := 20
	if value := query.Get("limit"); value != "" {
		// 与 OpenAPI 整数校验使用相同基数，保留十六进制和八进制表示。
		parsed, _ := strconv.ParseInt(value, 0, 64)
		limit = int(parsed)
	}
	return content.ReferencePageRequest{Limit: limit, Cursor: query.Get("cursor")}
}

// RegisterRoutes 在同一份规格上登记内容服务，用户权限按资源状态在领域入口即时校验。
func RegisterRoutes(app *Application, spec *openapi3.T, tree content.TreeRuntime, drafts content.DraftRuntime, anchors platform.TrustAnchors) (caught error) {
	defer try.Return(&caught)
	handlers := map[string]http.Handler{}
	callers := map[string][]string{}
	portal := []string{"portal"}
	public := []string{"public-site", "knowledge", "qa", "localization", "site-config", "memory"}
	register := func(id string, allowed []string, noStore bool, run action) {
		callers[id] = allowed
		handlers[id] = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			op, _ := platform.OperationContextFrom(r.Context())
			ctx := content.WithTreeRuntime(r.Context(), tree)
			if noStore {
				w.Header().Set("Cache-Control", "no-store")
			}
			result, err := run(request{r, ctx, op})
			if err != nil {
				_ = problem.WriteProblem(w, problem.FromError(err, platform.NewIdentifier()))
				return
			}
			apivalidate.WriteJSON(w, http.StatusOK, result)
		})
	}

	register("listResourceReferences", []string{"media", "site-config", "portal"}, true, func(r request) (any, error) {
		q := r.URL.Query()
		return content.ListResourceReferences(content.WithReferenceRuntime(r.Context(), tree.Reference), r.op, content.ListResourceReferencesInput{
			Page: page(r), DocumentId: optional(q.Get("documentId")), AssetId: optional(q.Get("assetId")),
		})
	})
	register("readReferenceDecision", []string{"media"}, true, func(r request) (any, error) {
		return content.ReadReferenceDecision(content.WithReferenceRuntime(r.Context(), tree.Reference), r.op, content.ReadReferenceDecisionInput{SourceOperationId: r.PathValue("sourceOperationId")})
	})
	register("readDocumentTree", portal, true, func(r request) (any, error) {
		return content.ReadDocumentTree(r.ctx, r.op, content.ReadDocumentTreeInput{})
	})
	register("listDocuments", portal, true, func(r request) (any, error) {
		return content.ListDocuments(r.ctx, r.op, content.ListDocumentsInput{State: r.URL.Query().Get("state"), Page: page(r)})
	})
	register("moveDocument", portal, false, body(content.MoveDocument, "移动文档参数无法转换", nil))
	register("reorderChildren", portal, false, body(content.ReorderChildren, "重排文档参数无法转换", nil))
	register("updateDocumentMetadata", portal, true, body(content.UpdateDocumentMetadata, "元数据编辑参数无法转换",
		func(i *content.UpdateDocumentMetadataInput) *string { return &i.DocumentId }))

	register("publishDocument", portal, true, body(content.PublishDocument, "发布参数无法转换",
		func(i *content.PublishDocumentInput) *string { return &i.DocumentId }))
	register("suggestPublicationMetadata", portal, true, body(content.SuggestPublicationMetadata, "发布建议参数无法转换",
		func(i *content.SuggestPublicationMetadataInput) *string { return &i.DocumentId }))
	register("withdrawDocument", portal, true, body(content.WithdrawDocument, "撤回参数无法转换",
		func(i *content.WithdrawDocumentInput) *string { return &i.DocumentId }))
	register("trashDocument", portal, true, body(content.TrashDocument, "删除参数无法转换",
		func(i *content.TrashDocumentInput) *string { return &i.DocumentId }))
	register("restoreDocument", portal, true, body(content.RestoreDocument, "恢复参数无法转换",
		func(i *content.RestoreDocumentInput) *string { return &i.DocumentId }))
	register("purgeDocuments", portal, true, body(content.PurgeDocuments, "彻底删除参数无法转换", nil))
	register("readRevisionHistory", portal, false, func(r request) (any, error) {
		q := r.URL.Query()
		limit, _ := strconv.Atoi(q.Get("limit"))
		return content.ReadRevisionHistory(r.ctx, r.op, content.ReadRevisionHistoryInput{
			DocumentId: r.PathValue("documentId"), Page: content.ReferencePageRequest{Limit: limit, Cursor: q.Get("cursor")},
		})
	})
	register("readHistoricalRevision", portal, false, func(r request) (any, error) {
		return content.ReadHistoricalRevision(r.ctx, r.op, content.ReadHistoricalRevisionInput{DocumentId: r.PathValue("documentId"), HistoryId: r.PathValue("historyId")})
	})
	register("diffRevisions", portal, false, body(content.DiffRevisions, "历史对比请求不可读",
		func(i *content.DiffRevisionsInput) *string { return &i.DocumentId }))
	register("readPublicTree", public, false, func(r request) (any, error) {
		return content.ReadPublicTree(r.ctx, r.op, content.ReadPublicTreeInput{})
	})
	register("resolvePublicPath", public, false, func(r request) (any, error) {
		return content.ResolvePublicPath(r.ctx, r.op, content.ResolvePublicPathInput{Path: r.URL.Query().Get("path")})
	})
	register("validatePublications", public, true, body(content.ValidatePublications, "发布校验参数无法转换", nil))
	register("readPublishedRevision", []string{"public-site", "knowledge", "qa", "localization", "memory"}, true, func(r request) (any, error) {
		return content.ReadPublishedRevision(r.ctx, r.op, content.ReadPublishedRevisionInput{
			DocumentId: r.PathValue("documentId"), PublishedRevisionId: optional(r.URL.Query().Get("publishedRevisionId")),
		})
	})

	if drafts.Identity != nil {
		locks := content.EditLockRuntime{Manager: drafts.Manager, Identity: drafts.Identity, WriteWindow: drafts.WriteWindow}
		for id, run := range draftActions() {
			allowed := portal
			if id == "createPreviewGrant" || id == "validatePreviewGrant" {
				allowed = []string{"public-site"}
			}
			register(id, allowed, true, func(r request) (any, error) {
				r.ctx = content.WithEditLockRuntime(content.WithDraftRuntime(r.ctx, drafts), locks)
				return run(r)
			})
		}
	}
	config := platform.ServiceBoundaryConfig{
		Self: moduleName, Anchors: anchors, Runtime: app.runtime.ReadRuntimeState, OpenedDataEpoch: app.openedEpoch,
		AllowedCallers: callers, ServiceActorCallers: map[string][]string{"listResourceReferences": {"media", "site-config"}},
		MaintenanceOperations: map[string]bool{
			"listResourceReferences": true, "readReferenceDecision": true, "readDocumentTree": true, "listDocuments": true,
			"validatePublications": true, "readPublishedRevision": true, "readDraft": true,
		},
		// 平台先验证后台会话，已登记的写入和管理入口在访问数据前按资源即时核权。
		Authorize: authorizeOperation,
	}
	handler := try.Value(apivalidate.NewServiceHandler(spec, config, handlers))
	for path, item := range spec.Paths.Map() {
		for method, op := range item.Operations() {
			if handlers[op.OperationID] != nil {
				app.router.Handle(method, path, handler)
			}
		}
	}
	return nil
}

func draftActions() map[string]action {
	const invalid = "请求参数无法转换"
	return map[string]action{
		"createDocument":            body(content.CreateDocument, invalid, nil),
		"createPreviewGrant":        body(content.CreatePreviewGrant, invalid, nil),
		"validatePreviewGrant":      body(content.ValidatePreviewGrant, invalid, nil),
		"acquireEditLock":           body(content.AcquireEditLock, invalid, func(i *content.AcquireEditLockInput) *string { return &i.DocumentId }),
		"renewEditLock":             body(content.RenewEditLock, invalid, func(i *content.RenewEditLockInput) *string { return &i.DocumentId }),
		"releaseEditLock":           body(content.ReleaseEditLock, invalid, func(i *content.ReleaseEditLockInput) *string { return &i.DocumentId }),
		"forceReleaseEditLock":      body(content.ForceReleaseEditLock, invalid, func(i *content.ForceReleaseEditLockInput) *string { return &i.DocumentId }),
		"rollbackPublishedRevision": body(content.RollbackPublishedRevision, invalid, func(i *content.RollbackPublishedRevisionInput) *string { return &i.DocumentId }),
		"saveDraft":                 body(content.SaveDraft, invalid, func(i *content.SaveDraftInput) *string { return &i.DocumentId }),
		"readDraft": func(r request) (any, error) {
			return content.ReadDraft(r.ctx, r.op, content.ReadDraftInput{DocumentId: r.PathValue("documentId")})
		},
		"createDraftCheckpoint": func(r request) (any, error) {
			var input content.CreateDraftCheckpointRequest
			if json.NewDecoder(r.Body).Decode(&input) != nil {
				return nil, platform.NewError(platform.CodeValidation, false, invalid)
			}
			return content.CreateDraftCheckpoint(r.ctx, r.op, r.PathValue("documentId"), input)
		},
		"listDraftCheckpoints": func(r request) (any, error) {
			q := r.URL.Query()
			before, _ := strconv.Atoi(q.Get("beforeVersion"))
			limit, _ := strconv.Atoi(q.Get("limit"))
			return content.ListDraftCheckpoints(r.ctx, r.op, r.PathValue("documentId"), q.Get("blockId"), before, limit)
		},
		"readDraftCheckpoint": func(r request) (any, error) {
			return content.ReadDraftCheckpoint(r.ctx, r.op, r.PathValue("documentId"), r.PathValue("revisionId"))
		},
	}
}

// 仅对已在业务入口校验会话权限的操作省去重复的身份服务调用。
func authorizeOperation(_ context.Context, _ platform.OperationContext, _, action string) error {
	switch action {
	case "content:readDocumentTree", "content:listDocuments", "content:moveDocument", "content:reorderChildren", "content:updateDocumentMetadata",
		"content:publishDocument", "content:suggestPublicationMetadata", "content:withdrawDocument", "content:readRevisionHistory",
		"content:readHistoricalRevision", "content:diffRevisions", "content:trashDocument", "content:restoreDocument", "content:purgeDocuments",
		"content:createDocument", "content:createPreviewGrant", "content:acquireEditLock", "content:renewEditLock", "content:releaseEditLock",
		"content:forceReleaseEditLock", "content:rollbackPublishedRevision", "content:saveDraft", "content:readDraft",
		"content:createDraftCheckpoint", "content:listDraftCheckpoints", "content:readDraftCheckpoint":
		return nil
	}
	return platform.NewError(platform.CodeForbidden, false, "内容服务没有该操作的用户授权")
}
