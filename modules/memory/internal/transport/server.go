// Package transport 实现 memory 域的 HTTP 生命周期：匿名健康/就绪、
// 优雅关闭与重复启动保护；业务路由随后续工作包接入。
package transport

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/apivalidate"
	"nice-wiki/libs/platform/httpservice"
	"nice-wiki/libs/platform/privatehttp"
	"nice-wiki/libs/platform/problem"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/memory/internal/assistant"
	memorycontext "nice-wiki/modules/memory/internal/context"
	"nice-wiki/modules/memory/internal/entry"
	"nice-wiki/modules/memory/internal/gen"
	"nice-wiki/modules/memory/internal/mapping"
	"nice-wiki/modules/memory/internal/proposal"
)

const (
	moduleName = "memory"
)

const (
	stateReady int32 = iota
	stateDraining
	stateClosed
)

// Application 是 memory 装配完成后的内部容器，不可作为HTTP业务DTO。
type Application struct {
	config      platform.ServiceConfig
	anchors     platform.TrustAnchors
	runtime     platform.SiteConfigClient
	openedEpoch platform.Identifier
	state       atomic.Int32

	serveStarted atomic.Bool
	shutdownOnce sync.Once
	shutdownErr  error
	httpServer   *http.Server
}

// NewApplication 组装匿名控制路由。当前业务 handler 尚未实现，
// BuildApplication 会在调用该构造器前按合同返回 DEPENDENCY_UNAVAILABLE。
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
	handler, err := apivalidate.NewServiceHandler(spec, platform.ServiceBoundaryConfig{Self: moduleName, Anchors: anchors, OpenedDataEpoch: openedEpoch, Runtime: runtimeAuthority.ReadRuntimeState, AllowedCallers: callers, Authorize: authorize}, application.operationHandlers())
	try.Check(err)
	application.httpServer = &http.Server{
		Addr:              config.Listen,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}
	return application, nil
}

// Serve 运行独立HTTP服务；进程模板在收到信号或恢复切换时调用
// Shutdown 完成安全关闭。
func Serve(ctx context.Context, app *Application) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(!app.serveStarted.CompareAndSwap(false, true), platform.CodeConflict, false, "同Application重复启动Serve")
	err := privatehttp.ListenAndServe(app.httpServer)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	try.RejectIf(err != nil, platform.CodeInternal, false, "HTTP服务不可恢复错误")
	return nil
}

// Shutdown 停止接受新请求并等待在途响应到安全点；sync.Once 保证
// 重复调用返回同一次结果，deadline 未安全返回 DEADLINE_EXCEEDED。
func Shutdown(ctx context.Context, app *Application) error {
	app.shutdownOnce.Do(func() {
		app.state.CompareAndSwap(stateReady, stateDraining)
		if err := app.httpServer.Shutdown(ctx); err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				app.shutdownErr = platform.NewError(platform.CodeDeadlineExceeded, true, "关闭期限内未能安全停止在途操作")
				return
			}
			app.shutdownErr = platform.NewError(platform.CodeInternal, false, "关闭HTTP服务失败")
			return
		}
		app.state.Store(stateClosed)
	})
	return app.shutdownErr
}

// Health 仅读本进程lifecycle，不查询远程依赖、模型或数据库。
func Health(ctx context.Context, app *Application) (httpservice.HealthStatus, error) {
	if app.state.Load() == stateClosed {
		return httpservice.HealthStatus{}, platform.NewError(platform.CodeDependencyUnavailable, true, "进程已关闭")
	}
	return httpservice.Healthy(moduleName, http.StatusOK), nil
}

// Ready 确认本域控制区、信任锚与运行权威可读；业务schema/journal
// 尚未实现时不会由该函数伪造成功，BuildApplication也不会返回Application。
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

func writeProblem(w http.ResponseWriter, err error) {
	_ = problem.WriteProblem(w, problem.FromError(err, platform.NewIdentifier()))
}

// operationHandlers 只登记已实现用例；统一工厂仍拒绝缺少其他操作的整个启动。
func (a *Application) operationHandlers() map[string]http.Handler {
	return map[string]http.Handler{
		"health": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			v, err := Health(r.Context(), a)
			respond(w, r, v, err, http.StatusOK)
		}),
		"ready": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			v, err := Ready(r.Context(), a)
			respond(w, r, v, err, http.StatusOK)
		}),
		"createAssistantRun": jsonOperation(assistant.CreateAssistantRun, http.StatusAccepted),
		"cancelAssistantRun": jsonOperation(assistant.CancelAssistantRun, http.StatusOK, func(i *assistant.CancelAssistantRunInput, r *http.Request) error {
			return matchPath(i.RunId, r.PathValue("runId"))
		}),
		"approveProposal": jsonOperation(proposal.ApproveProposal, http.StatusAccepted, func(i *proposal.ApproveProposalInput, r *http.Request) error {
			return matchPath(i.ProposalId, r.PathValue("proposalId"))
		}),
		"deleteAssistantConversation": jsonOperation(assistant.DeleteAssistantConversation, http.StatusOK, func(i *assistant.DeleteAssistantConversationInput, r *http.Request) error {
			i.ConversationId = r.PathValue("conversationId")
			i.IdempotencyKey = r.Header.Get("Idempotency-Key")
			return nil
		}),
		"createEntry": jsonOperation(entry.CreateEntry, http.StatusCreated),
		"updateEntry": jsonOperation(entry.UpdateEntry, http.StatusOK, func(i *entry.UpdateEntryInput, r *http.Request) error {
			return matchPath(i.Entry.EntryId, r.PathValue("entryId"))
		}),
		"archiveEntry": jsonOperation(entry.ArchiveEntry, http.StatusOK, func(i *entry.ArchiveEntryInput, r *http.Request) error {
			return matchPath(i.EntryId, r.PathValue("entryId"))
		}),
		"restoreEntry": jsonOperation(entry.RestoreEntry, http.StatusOK, func(i *entry.RestoreEntryInput, r *http.Request) error {
			return matchPath(i.EntryId, r.PathValue("entryId"))
		}),
		"readEntry": jsonOperation(entry.ReadEntry, http.StatusOK, func(i *entry.ReadEntryInput, r *http.Request) error {
			i.EntryId = r.PathValue("entryId")
			i.Version = optionalInt(r, "version")
			return nil
		}),
		"listEntries": jsonOperation(entry.ListEntries, http.StatusOK, func(i *entry.ListEntriesInput, r *http.Request) error {
			i.State = optionalString(r, "state")
			i.Language = optionalString(r, "language")
			i.Cursor = optionalString(r, "cursor")
			i.Limit = queryLimit(r)
			return nil
		}),
		"listEntryRevisions": jsonOperation(entry.ListEntryRevisions, http.StatusOK, func(i *entry.ListEntryRevisionsInput, r *http.Request) error {
			i.EntryId = r.PathValue("entryId")
			i.BeforeVersion = optionalInt(r, "beforeVersion")
			i.Limit = queryLimit(r)
			return nil
		}),
		"putMapping": jsonOperation(mapping.PutMapping, http.StatusOK, func(i *mapping.PutMappingInput, r *http.Request) error {
			return matchPath(i.Mapping.MappingId, r.PathValue("mappingId"))
		}),
		"removeMapping": jsonOperation(mapping.RemoveMapping, http.StatusOK, func(i *mapping.RemoveMappingInput, r *http.Request) error {
			i.MappingId = r.PathValue("mappingId")
			i.ExpectedRevision, _ = strconv.Atoi(r.URL.Query().Get("expectedRevision"))
			i.IdempotencyKey = r.Header.Get("Idempotency-Key")
			return nil
		}),
		"listMappings": jsonOperation(mapping.ListMappings, http.StatusOK, func(i *mapping.ListMappingsInput, r *http.Request) error {
			i.TaskId = r.URL.Query().Get("taskId")
			i.Language = optionalString(r, "language")
			return nil
		}),
		"reorderMappings": jsonOperation(mapping.ReorderMappings, http.StatusOK),
		"putTaskBudget": jsonOperation(memorycontext.PutTaskBudget, http.StatusOK, func(i *memorycontext.PutTaskBudgetInput, r *http.Request) error {
			return matchPath(i.Budget.TaskId, r.PathValue("taskId"))
		}),
		"listTaskBudgets": jsonOperation(memorycontext.ListTaskBudgets, http.StatusOK),
		"resolveContext":  jsonOperation(memorycontext.ResolveContext, http.StatusOK),
		"readContextManifest": jsonOperation(memorycontext.ReadContextManifest, http.StatusOK, func(i *memorycontext.ReadContextManifestInput, r *http.Request) error {
			i.VersionHash = r.PathValue("versionHash")
			return nil
		}),
		"appendAssistantMessage": jsonOperation(assistant.AppendAssistantMessage, http.StatusCreated),
		"readAssistantConversation": jsonOperation(assistant.ReadAssistantConversation, http.StatusOK, func(i *assistant.ReadAssistantConversationInput, r *http.Request) error {
			i.ConversationId = r.PathValue("conversationId")
			i.Cursor = optionalString(r, "cursor")
			i.Limit = queryLimit(r)
			return nil
		}),
		"readAssistantRun": jsonOperation(assistant.ReadAssistantRun, http.StatusOK, func(i *assistant.ReadAssistantRunInput, r *http.Request) error {
			i.RunId = r.PathValue("runId")
			return nil
		}),
		"rejectProposal": jsonOperation(proposal.RejectProposal, http.StatusOK, func(i *proposal.RejectProposalInput, r *http.Request) error {
			return matchPath(i.ProposalId, r.PathValue("proposalId"))
		}),
	}
}
func jsonOperation[I, R any](fn func(context.Context, platform.OperationContext, I) (R, error), status int, bind ...func(*I, *http.Request) error) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input I
		if r.Method != http.MethodGet && r.Method != http.MethodDelete {
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				writeProblem(w, platform.NewError(platform.CodeValidation, false, "记忆请求无法转换"))
				return
			}
		}
		for _, bindInput := range bind {
			if err := bindInput(&input, r); err != nil {
				writeProblem(w, err)
				return
			}
		}
		op, _ := platform.OperationContextFrom(r.Context())
		result, err := fn(r.Context(), op, input)
		respond(w, r, result, err, status)
	})
}
func respond(w http.ResponseWriter, r *http.Request, result any, err error, status int) {
	if err != nil {
		writeProblem(w, err)
		return
	}
	apivalidate.WriteJSON(w, status, result)
}
func matchPath(body, path string) error {
	if body != path {
		return platform.NewError(platform.CodeValidation, false, "路径与请求对象不一致")
	}
	return nil
}
func optionalString(r *http.Request, name string) *string {
	if !r.URL.Query().Has(name) {
		return nil
	}
	v := r.URL.Query().Get(name)
	return &v
}
func optionalInt(r *http.Request, name string) *int {
	if !r.URL.Query().Has(name) {
		return nil
	}
	v, _ := strconv.Atoi(r.URL.Query().Get(name))
	return &v
}
func queryLimit(r *http.Request) int {
	if !r.URL.Query().Has("limit") {
		return 20
	}
	v, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	return v
}
