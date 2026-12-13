// Package transport 装配 memory 服务的 HTTP 路由、探针和资源释放流程。
package transport

import (
	"context"
	"encoding/json"
	"net/http"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/apivalidate"
	"nice-wiki/libs/platform/httpservice"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/try"
	memorycontext "nice-wiki/modules/memory/internal/context"
	"nice-wiki/modules/memory/internal/entry"
	"nice-wiki/modules/memory/internal/gen"
	memoryruntime "nice-wiki/modules/memory/internal/runtime"
)

const moduleName = "memory"

// Application 是 memory 装配完成后的内部容器，不可作为HTTP业务DTO。
type Application struct {
	config      platform.ServiceConfig
	anchors     platform.TrustAnchors
	runtime     platform.SiteConfigClient
	openedEpoch platform.Identifier
	store       *memoryruntime.Store

	*httpservice.Container
}

// NewApplication 装配业务入口和匿名探针。
func NewApplication(config platform.ServiceConfig, anchors platform.TrustAnchors, runtimeAuthority platform.SiteConfigClient, openedEpoch platform.Identifier, authorize func(context.Context, platform.OperationContext, string, string) error, store *memoryruntime.Store) (_ *Application, caught error) {
	defer try.Return(&caught)
	application := &Application{
		config:      config,
		anchors:     anchors,
		runtime:     runtimeAuthority,
		openedEpoch: openedEpoch,
		store:       store,
	}
	spec, err := gen.GetSwagger()
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "记忆 HTTP 规格不可读取")
	callers := map[string][]string{}
	for id := range application.operationHandlers() {
		callers[id] = []string{"portal"}
	}
	callers["resolveContext"] = []string{"qa", "knowledge", "localization", "content"}
	handler := try.Value(apivalidate.NewServiceHandler(spec, platform.ServiceBoundaryConfig{Self: moduleName, Anchors: anchors, OpenedDataEpoch: openedEpoch, Runtime: runtimeAuthority.ReadRuntimeState, AllowedCallers: callers, Authorize: authorize}, application.operationHandlers()))
	application.Container = httpservice.NewContainer(config.Listen, handler)
	application.SetBackgroundTasks([]platform.BackgroundTask{{Name: "memory.outbox", Run: func(work context.Context) error {
		return lifecycle.RunRecoveryLoop(work, platform.RecoveryLoopConfig{PollMillis: 1000, Runtime: store.WriteWindow, Recover: store.RelayBatch})
	}}})
	application.OnShutdown(func(context.Context) error { return store.Close() })
	return application, nil
}

// Health 只查看本进程状态，不访问远端服务。
func Health(ctx context.Context, app *Application) (httpservice.HealthStatus, error) {
	if app.Host.Closed() {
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

// operationHandlers 绑定记忆管理和上下文读取。
func (a *Application) operationHandlers() map[string]http.Handler {
	return map[string]http.Handler{
		"health":      apivalidate.Probe(a, Health),
		"ready":       apivalidate.Probe(a, Ready),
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
		"readEntry":          inputOperation(entry.ReadEntry),
		"listEntries":        queryOperation(entry.ListEntries, entry.ListEntriesInput{Limit: 20}),
		"listEntryRevisions": queryOperation(entry.ListEntryRevisions, entry.ListEntryRevisionsInput{Limit: 20}),
		"resolveContext":     jsonOperation(memorycontext.ResolveContext, http.StatusOK),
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
	return apivalidate.Handler(http.StatusOK, false, apivalidate.Query(fn))
}
func queryOperation[I, R any](fn func(context.Context, platform.OperationContext, I) (R, error), defaults I) http.Handler {
	return apivalidate.Handler(http.StatusOK, false, apivalidate.Query(fn, defaults))
}
func matchPath(body, path string) error {
	if body != path {
		return platform.NewError(platform.CodeValidation, false, "路径与请求对象不一致")
	}
	return nil
}
