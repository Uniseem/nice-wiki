package transport

import (
	"context"
	"net/http"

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

func queryAction[I, O any](run func(context.Context, platform.OperationContext, I) (O, error), defaults ...I) action {
	return func(r request) (any, error) {
		bound := apivalidate.Query(func(ctx context.Context, op platform.OperationContext, input I) (O, error) {
			return run(r.ctx, op, input)
		}, defaults...)
		return bound(r.Request, r.op)
	}
}

// bodyAction 只解码已按合同校验的正文；路径资源由平台统一覆盖。
func bodyAction[I, O any](run func(context.Context, platform.OperationContext, I) (O, error), invalid string) action {
	return func(r request) (any, error) {
		return apivalidate.Body(func(ctx context.Context, op platform.OperationContext, input I) (any, error) {
			return run(r.ctx, op, input)
		}, invalid, apivalidate.Paths[I]("请求路径无法绑定", "documentId"))(r.Request, r.op)
	}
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
		return queryAction(func(ctx context.Context, op platform.OperationContext, input content.ListResourceReferencesInput) (content.ListResourceReferencesResult, error) {
			return content.ListResourceReferences(content.WithReferenceRuntime(ctx, tree.Reference), op, input)
		}, content.ListResourceReferencesInput{Page: content.ReferencePageRequest{Limit: 20}})(r)
	})
	register("readReferenceDecision", []string{"media"}, true, func(r request) (any, error) {
		return content.ReadReferenceDecision(content.WithReferenceRuntime(r.Context(), tree.Reference), r.op, content.ReadReferenceDecisionInput{SourceOperationId: r.PathValue("sourceOperationId")})
	})
	register("readDocumentTree", portal, true, func(r request) (any, error) {
		return content.ReadDocumentTree(r.ctx, r.op, content.ReadDocumentTreeInput{})
	})
	register("listDocuments", portal, true, func(r request) (any, error) {
		return queryAction(content.ListDocuments, content.ListDocumentsInput{Page: content.ReferencePageRequest{Limit: 20}})(r)
	})
	register("moveDocument", portal, false, bodyAction(content.MoveDocument, "移动文档参数无法转换"))
	register("reorderChildren", portal, false, bodyAction(content.ReorderChildren, "重排文档参数无法转换"))
	register("updateDocumentMetadata", portal, true, bodyAction(content.UpdateDocumentMetadata, "元数据编辑参数无法转换"))

	register("publishDocument", portal, true, bodyAction(content.PublishDocument, "发布参数无法转换"))
	register("suggestPublicationMetadata", portal, true, bodyAction(content.SuggestPublicationMetadata, "发布建议参数无法转换"))
	register("withdrawDocument", portal, true, bodyAction(content.WithdrawDocument, "撤回参数无法转换"))
	register("trashDocument", portal, true, bodyAction(content.TrashDocument, "删除参数无法转换"))
	register("restoreDocument", portal, true, bodyAction(content.RestoreDocument, "恢复参数无法转换"))
	register("purgeDocuments", portal, true, bodyAction(content.PurgeDocuments, "彻底删除参数无法转换"))
	register("readRevisionHistory", portal, false, func(r request) (any, error) {
		return queryAction(content.ReadRevisionHistory)(r)
	})
	register("readHistoricalRevision", portal, false, func(r request) (any, error) {
		return content.ReadHistoricalRevision(r.ctx, r.op, content.ReadHistoricalRevisionInput{DocumentId: r.PathValue("documentId"), HistoryId: r.PathValue("historyId")})
	})
	register("diffRevisions", portal, false, bodyAction(content.DiffRevisions, "历史对比请求不可读"))
	register("readPublicTree", public, false, func(r request) (any, error) {
		return content.ReadPublicTree(r.ctx, r.op, content.ReadPublicTreeInput{})
	})
	register("resolvePublicPath", public, false, func(r request) (any, error) {
		return queryAction(content.ResolvePublicPath)(r)
	})
	register("validatePublications", public, true, bodyAction(content.ValidatePublications, "发布校验参数无法转换"))
	register("readPublishedRevision", []string{"public-site", "knowledge", "qa", "localization", "memory"}, true, func(r request) (any, error) {
		return queryAction(content.ReadPublishedRevision)(r)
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
		"createDocument":            bodyAction(content.CreateDocument, invalid),
		"createPreviewGrant":        bodyAction(content.CreatePreviewGrant, invalid),
		"validatePreviewGrant":      bodyAction(content.ValidatePreviewGrant, invalid),
		"acquireEditLock":           bodyAction(content.AcquireEditLock, invalid),
		"renewEditLock":             bodyAction(content.RenewEditLock, invalid),
		"releaseEditLock":           bodyAction(content.ReleaseEditLock, invalid),
		"forceReleaseEditLock":      bodyAction(content.ForceReleaseEditLock, invalid),
		"rollbackPublishedRevision": bodyAction(content.RollbackPublishedRevision, invalid),
		"saveDraft":                 bodyAction(content.SaveDraft, invalid),
		"readDraft": func(r request) (any, error) {
			return content.ReadDraft(r.ctx, r.op, content.ReadDraftInput{DocumentId: r.PathValue("documentId")})
		},
		"createDraftCheckpoint": func(r request) (any, error) {
			return apivalidate.Body(func(ctx context.Context, op platform.OperationContext, input content.CreateDraftCheckpointRequest) (any, error) {
				return content.CreateDraftCheckpoint(r.ctx, op, r.PathValue("documentId"), input)
			}, invalid)(r.Request, r.op)
		},
		"listDraftCheckpoints": func(r request) (any, error) {
			type checkpointQuery struct {
				BeforeVersion int `query:"beforeVersion"`
				Limit         int `query:"limit"`
			}
			var query checkpointQuery
			if err := apivalidate.BindQuery(&query, r.Request); err != nil {
				return nil, err
			}
			return content.ListDraftCheckpoints(r.ctx, r.op, r.PathValue("documentId"), r.URL.Query().Get("blockId"), query.BeforeVersion, query.Limit)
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
