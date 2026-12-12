// Package transport 装配 memory 服务的 HTTP 路由、探针和资源释放流程。
package transport

import (
	"context"
	"encoding/json"
	"net/http"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/apivalidate"
	"nice-wiki/libs/platform/httpservice"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/memory/internal/assistant"
	memorycontext "nice-wiki/modules/memory/internal/context"
	"nice-wiki/modules/memory/internal/entry"
	"nice-wiki/modules/memory/internal/gen"
	"nice-wiki/modules/memory/internal/mapping"
	"nice-wiki/modules/memory/internal/proposal"
)

const moduleName = "memory"

// Application 是 memory 装配完成后的内部容器，不可作为HTTP业务DTO。
type Application struct {
	config      platform.ServiceConfig
	anchors     platform.TrustAnchors
	runtime     platform.SiteConfigClient
	openedEpoch platform.Identifier

	host *httpservice.Host
}

// NewApplication 装配业务入口和匿名探针。
func NewApplication(config platform.ServiceConfig, anchors platform.TrustAnchors, runtimeAuthority platform.SiteConfigClient, openedEpoch platform.Identifier, authorize func(context.Context, platform.OperationContext, string, string) error) (_ *Application, caught error) {
	defer try.Return(&caught)
	application := &Application{
		config:      config,
		anchors:     anchors,
		runtime:     runtimeAuthority,
		openedEpoch: openedEpoch,
	}
	spec, err := gen.GetSwagger()
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "记忆 HTTP 规格不可读取")
	callers := map[string][]string{}
	for id := range application.operationHandlers() {
		callers[id] = []string{"portal"}
	}
	callers["resolveContext"] = []string{"qa", "knowledge", "localization", "memory", "content"}
	handler := try.Value(apivalidate.NewServiceHandler(spec, platform.ServiceBoundaryConfig{Self: moduleName, Anchors: anchors, OpenedDataEpoch: openedEpoch, Runtime: runtimeAuthority.ReadRuntimeState, AllowedCallers: callers, Authorize: authorize}, application.operationHandlers()))
	application.host = httpservice.NewHost(config.Listen, handler)
	return application, nil
}

// Serve 运行独立HTTP服务；进程模板在收到信号或恢复切换时调用
// Shutdown 完成安全关闭。
func Serve(ctx context.Context, app *Application) error {
	return app.host.Listen()
}

// Shutdown 停止接受新请求并等待在途响应到安全点；sync.Once 保证
// 重复调用返回同一次结果，deadline 未安全返回 DEADLINE_EXCEEDED。
func Shutdown(ctx context.Context, app *Application) error {
	return app.host.Stop(ctx, nil)
}

// Health 只查看本进程状态，不访问远端服务。
func Health(ctx context.Context, app *Application) (httpservice.HealthStatus, error) {
	if app.host.Closed() {
		return httpservice.HealthStatus{}, platform.NewError(platform.CodeDependencyUnavailable, true, "进程已关闭")
	}
	return httpservice.Healthy(moduleName, http.StatusOK), nil
}

// Ready 读取运行状态并核对当前代次。
func Ready(ctx context.Context, app *Application) (_ httpservice.ServiceReadiness, caught error) {
	defer try.Return(&caught)
	health := try.Value(Health(ctx, app))
	view := try.Value(httpservice.ReadRuntime(ctx, app.runtime, app.openedEpoch))
	ready := health.Readiness(view, httpservice.ActiveEpoch(app.openedEpoch), false)
	ready.PublicRequestsAllowed = false
	ready.JournalRecovered = false
	return ready, nil
}

func (a *Application) Serve(ctx context.Context) error    { return Serve(ctx, a) }
func (a *Application) Shutdown(ctx context.Context) error { return Shutdown(ctx, a) }

// operationHandlers 绑定记忆管理和助手操作。
func (a *Application) operationHandlers() map[string]http.Handler {
	return map[string]http.Handler{
		"health":             apivalidate.Probe(a, Health),
		"ready":              apivalidate.Probe(a, Ready),
		"createAssistantRun": jsonOperation(assistant.CreateAssistantRun, http.StatusAccepted),
		"cancelAssistantRun": jsonOperation(assistant.CancelAssistantRun, http.StatusOK, func(i *assistant.CancelAssistantRunInput, r *http.Request) error {
			return matchPath(i.RunId, r.PathValue("runId"))
		}),
		"approveProposal": jsonOperation(proposal.ApproveProposal, http.StatusAccepted, func(i *proposal.ApproveProposalInput, r *http.Request) error {
			return matchPath(i.ProposalId, r.PathValue("proposalId"))
		}),
		"deleteAssistantConversation": idempotentOperation(assistant.DeleteAssistantConversation),
		"createEntry":                 jsonOperation(entry.CreateEntry, http.StatusCreated),
		"updateEntry": jsonOperation(entry.UpdateEntry, http.StatusOK, func(i *entry.UpdateEntryInput, r *http.Request) error {
			return matchPath(i.Entry.EntryId, r.PathValue("entryId"))
		}),
		"archiveEntry": jsonOperation(entry.ArchiveEntry, http.StatusOK, func(i *entry.ArchiveEntryInput, r *http.Request) error {
			return matchPath(i.EntryId, r.PathValue("entryId"))
		}),
		"restoreEntry": jsonOperation(entry.RestoreEntry, http.StatusOK, func(i *entry.RestoreEntryInput, r *http.Request) error {
			return matchPath(i.EntryId, r.PathValue("entryId"))
		}),
		"readEntry":          inputOperation(entry.ReadEntry),
		"listEntries":        queryOperation(entry.ListEntries, entry.ListEntriesInput{Limit: 20}),
		"listEntryRevisions": queryOperation(entry.ListEntryRevisions, entry.ListEntryRevisionsInput{Limit: 20}),
		"putMapping": jsonOperation(mapping.PutMapping, http.StatusOK, func(i *mapping.PutMappingInput, r *http.Request) error {
			return matchPath(i.Mapping.MappingId, r.PathValue("mappingId"))
		}),
		"removeMapping":   idempotentOperation(mapping.RemoveMapping),
		"listMappings":    inputOperation(mapping.ListMappings),
		"reorderMappings": jsonOperation(mapping.ReorderMappings, http.StatusOK),
		"putTaskBudget": jsonOperation(memorycontext.PutTaskBudget, http.StatusOK, func(i *memorycontext.PutTaskBudgetInput, r *http.Request) error {
			return matchPath(i.Budget.TaskId, r.PathValue("taskId"))
		}),
		"listTaskBudgets":           inputOperation(memorycontext.ListTaskBudgets),
		"resolveContext":            jsonOperation(memorycontext.ResolveContext, http.StatusOK),
		"readContextManifest":       inputOperation(memorycontext.ReadContextManifest),
		"appendAssistantMessage":    jsonOperation(assistant.AppendAssistantMessage, http.StatusCreated),
		"readAssistantConversation": queryOperation(assistant.ReadAssistantConversation, assistant.ReadAssistantConversationInput{Limit: 20}),
		"readAssistantRun":          inputOperation(assistant.ReadAssistantRun),
		"rejectProposal": jsonOperation(proposal.RejectProposal, http.StatusOK, func(i *proposal.RejectProposalInput, r *http.Request) error {
			return matchPath(i.ProposalId, r.PathValue("proposalId"))
		}),
	}
}
func jsonOperation[I, R any](fn func(context.Context, platform.OperationContext, I) (R, error), status int, bind ...func(*I, *http.Request) error) http.Handler {
	if len(bind) == 0 {
		return apivalidate.Handler(status, false, apivalidate.Body(fn, "记忆请求无法转换"))
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input I
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			op, _ := platform.OperationContextFrom(r.Context())
			apivalidate.WriteResult(w, op, http.StatusOK, nil, platform.NewError(platform.CodeValidation, false, "记忆请求无法转换"))
			return
		}
		for _, bindInput := range bind {
			if err := bindInput(&input, r); err != nil {
				op, _ := platform.OperationContextFrom(r.Context())
				apivalidate.WriteResult(w, op, http.StatusOK, nil, err)
				return
			}
		}
		op, _ := platform.OperationContextFrom(r.Context())
		result, err := fn(r.Context(), op, input)
		apivalidate.WriteResult(w, op, status, result, err)
	})
}

func inputOperation[I, R any](fn func(context.Context, platform.OperationContext, I) (R, error)) http.Handler {
	return apivalidate.Handler(http.StatusOK, false, apivalidate.Input(fn))
}
func queryOperation[I, R any](fn func(context.Context, platform.OperationContext, I) (R, error), defaults I) http.Handler {
	return apivalidate.Handler(http.StatusOK, false, apivalidate.Query(fn, defaults))
}
func idempotentOperation[I, R any](fn func(context.Context, platform.OperationContext, I) (R, error)) http.Handler {
	return apivalidate.Handler(http.StatusOK, false, apivalidate.Idempotent(fn))
}
func matchPath(body, path string) error {
	if body != path {
		return platform.NewError(platform.CodeValidation, false, "路径与请求对象不一致")
	}
	return nil
}
