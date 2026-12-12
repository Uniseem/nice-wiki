// Package transport 提供已完成用例的 HTTP 映射；完整应用仍须绑定全部 OpenAPI 操作。
package transport

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/apivalidate"
	"nice-wiki/libs/platform/httpservice"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/privatehttp"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/knowledge/internal/admin"
	"nice-wiki/modules/knowledge/internal/build"
	"nice-wiki/modules/knowledge/internal/card"
	indexconfig "nice-wiki/modules/knowledge/internal/config"
	"nice-wiki/modules/knowledge/internal/gen"
	"nice-wiki/modules/knowledge/internal/overview"
	domainruntime "nice-wiki/modules/knowledge/internal/runtime"
	"nice-wiki/modules/knowledge/internal/search"
)

// NewOperationHandlers 返回真实已完成处理函数，交给平台 NewServiceHandler 完整校验。
// bind 由服务装配注入存储、网关、基准配置及签名器；缺失的操作不伪造占位。
func NewOperationHandlers(bind func(context.Context) context.Context) map[string]http.Handler {
	api := apivalidate.BoundAPI{Bind: bind, Missing: "请求缺少可信服务入口"}
	const invalid = "请求正文不可读"
	ok := func(run apivalidate.Operation) http.Handler { return api.Handle(http.StatusOK, run) }
	return map[string]http.Handler{
		"estimateRebuildPlan":  ok(apivalidate.Body(build.EstimateRebuildPlan, invalid, nil)),
		"approveRebuildPlan":   ok(apivalidate.Body(build.ApproveRebuildPlan, "重建批准路径与正文不一致", apivalidate.MatchPath("planId", "重建批准路径与正文不一致", func(i *build.ApproveRebuildPlanInput) string { return i.PlanId }))),
		"readJobRecovery":      ok(apivalidate.Body(domainruntime.ReadJobRecovery, "恢复路径与原任务不一致", apivalidate.MatchPath("jobId", "恢复路径与原任务不一致", func(i *domainruntime.ReadJobRecoveryInput) string { return i.JobID }))),
		"readIndexOptions":     ok(apivalidate.Read(admin.ReadIndexOptions, nil)),
		"putIndexConfig":       ok(apivalidate.Body(indexconfig.PutIndexConfig, invalid, nil)),
		"createBuild":          api.Handle(http.StatusAccepted, apivalidate.Body(build.CreateBuild, invalid, nil)),
		"cancelBuild":          ok(apivalidate.Body(build.CancelBuild, "构建取消路径与正文不一致", apivalidate.MatchPath("buildId", "构建取消路径与正文不一致", func(i *build.CancelBuildInput) string { return i.BuildId }))),
		"readIndexConfig":      ok(apivalidate.Read(indexconfig.ReadIndexConfig, nil)),
		"searchKnowledge":      ok(apivalidate.Body(search.Retrieve, invalid, nil)),
		"readSections":         ok(apivalidate.Body(search.ReadSections, invalid, nil)),
		"readDocumentIndex":    ok(apivalidate.Body(card.ReadDocumentIndex, invalid, nil)),
		"readSiteOverview":     ok(apivalidate.Body(overview.ReadSiteOverview, invalid, nil)),
		"refreshSiteOverview":  api.Handle(http.StatusAccepted, apivalidate.Body(overview.RefreshSiteOverview, invalid, nil)),
		"readDocumentChunks":   ok(apivalidate.Body(search.ReadDocumentChunks, invalid, nil)),
		"createQueryEmbedding": ok(apivalidate.Body(search.CreateQueryEmbedding, invalid, nil)),
		"getBuild": ok(apivalidate.Read(admin.GetBuild, func(r *http.Request) admin.GetBuildInput {
			return admin.GetBuildInput{BuildID: r.PathValue("buildId")}
		})),
		"listBuilds": ok(apivalidate.Read(admin.ListBuilds, func(r *http.Request) admin.ListBuildsInput {
			limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
			return admin.ListBuildsInput{DocumentID: r.URL.Query().Get("documentId"), Cursor: r.URL.Query().Get("cursor"), Limit: limit}
		})),
		"redactDiagnostics": ok(apivalidate.Read(admin.RedactDiagnostics, func(r *http.Request) admin.RedactDiagnosticsInput {
			counts, _ := strconv.ParseBool(r.URL.Query().Get("includeCounts"))
			return admin.RedactDiagnosticsInput{BuildID: r.PathValue("buildId"), IncludeCounts: counts}
		})),
	}
}

// Application 的HTTP与资源关闭顺序由platform.RunService统一监督。
type Application struct {
	server            *http.Server
	db                *sql.DB
	runtime           platform.SiteConfigClient
	epoch             string
	tasks             []platform.BackgroundTask
	prepared          bool
	draining, serving atomic.Bool
	closeOnce         sync.Once
	closeError        error
}

// NewApplication 核完整路由和后台入口；缺worker或控制操作时不返回假就绪容器。
func NewApplication(config platform.ServiceConfig, anchors platform.TrustAnchors, authority platform.SiteConfigClient, epoch string, db *sql.DB, bind func(context.Context) context.Context, authorize func(context.Context, platform.OperationContext, string, string) error, tasks []platform.BackgroundTask) (_ *Application, caught error) {
	defer try.Return(&caught)
	app := &Application{db: db, runtime: authority, epoch: epoch, tasks: tasks}
	handlers := NewOperationHandlers(bind)
	handlers["health"] = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		result, err := Health(r.Context(), app)
		apivalidate.WriteResult(w, platform.OperationContext{}, http.StatusOK, result, err)
	})
	handlers["ready"] = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		result, err := Ready(r.Context(), app)
		apivalidate.WriteResult(w, platform.OperationContext{}, http.StatusOK, result, err)
	})
	schema, err := gen.GetSwagger()
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "本域HTTP合同不可读")
	router := try.Value(apivalidate.NewServiceHandler(schema, platform.ServiceBoundaryConfig{Self: "knowledge", Anchors: anchors, Runtime: lifecycle.CachedRuntime(authority), OpenedDataEpoch: epoch, Authorize: authorize, MaxBodyBytes: 2 << 20, AllowedCallers: map[string][]string{
		"readIndexConfig": {"portal"}, "putIndexConfig": {"portal"}, "readIndexOptions": {"portal"}, "createBuild": {"portal"}, "cancelBuild": {"portal"}, "listBuilds": {"portal"}, "getBuild": {"portal"}, "redactDiagnostics": {"portal"}, "estimateRebuildPlan": {"portal"}, "approveRebuildPlan": {"portal"}, "searchKnowledge": {"qa"}, "readSections": {"qa"}, "readDocumentIndex": {"qa"}, "readDocumentChunks": {"qa"}, "readSiteOverview": {"qa"}, "refreshSiteOverview": {"portal"}, "createQueryEmbedding": {"qa"}, "readJobRecovery": {"jobs"}}, ServiceActorCallers: map[string][]string{"searchKnowledge": {"qa"}, "readSections": {"qa"}, "readDocumentIndex": {"qa"}, "readDocumentChunks": {"qa"}, "readSiteOverview": {"qa"}, "createQueryEmbedding": {"qa"}, "readJobRecovery": {"jobs"}}, MaintenanceOperations: map[string]bool{"readJobRecovery": true}}, handlers))
	present := map[string]bool{}
	for _, task := range tasks {
		if task.Run != nil {
			present[task.Name] = true
		}
	}
	for _, name := range []string{"knowledge.worker", "knowledge.events", "knowledge.outbox", "knowledge.recovery", "knowledge.gc"} {
		try.RejectIf(!present[name], platform.CodeDependencyUnavailable, false, "本域完整后台入口尚未装配")
	}
	app.prepared = true
	app.server = &http.Server{Addr: config.Listen, Handler: router, ReadHeaderTimeout: 5 * time.Second, MaxHeaderBytes: 64 << 10}
	return app, nil
}
func (a *Application) Serve(ctx context.Context) error    { return Serve(ctx, a) }
func (a *Application) Shutdown(ctx context.Context) error { return Shutdown(ctx, a) }
func (a *Application) BackgroundTasks() []platform.BackgroundTask {
	return append([]platform.BackgroundTask{}, a.tasks...)
}
func (a *Application) Drain(ctx context.Context) error {
	a.draining.Store(true)
	if a.server == nil {
		return nil
	}
	if err := a.server.Shutdown(ctx); err != nil {
		return platform.NormalizeIOError(err, platform.CodeInternal, false, "HTTP安全关闭未完成")
	}
	return nil
}

func Serve(ctx context.Context, app *Application) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(!app.prepared || app.server == nil, platform.CodeDependencyUnavailable, false, "本域应用尚未完整装配")
	try.RejectIf(!app.serving.CompareAndSwap(false, true), platform.CodeConflict, false, "同应用重复监听")
	listener, err := privatehttp.Listen(ctx, app.server.Addr)
	try.IO(err, platform.CodeDependencyUnavailable, false, "HTTP监听失败")
	app.server.BaseContext = func(net.Listener) context.Context { return ctx }
	err = app.server.Serve(listener)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return platform.NormalizeIOError(err, platform.CodeInternal, false, "HTTP服务停止")
}
func Shutdown(ctx context.Context, app *Application) error {
	app.closeOnce.Do(func() {
		if err := app.Drain(ctx); err != nil {
			app.closeError = err
			return
		}
		if err := app.db.Close(); err != nil {
			app.closeError = platform.NormalizeIOError(err, platform.CodeInternal, false, "私有存储关闭失败")
		}
	})
	return app.closeError
}
func Health(ctx context.Context, app *Application) (httpservice.HealthStatus, error) {
	status := "ready"
	if app.draining.Load() {
		status = "unavailable"
	}
	return httpservice.Healthy("knowledge", status, "knowledge.manage"), nil
}
func Ready(ctx context.Context, app *Application) (_ httpservice.ServiceReadiness, caught error) {
	defer try.Return(&caught)
	work, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	view := try.Value(lifecycle.ReadRuntime(work, app.runtime))
	try.RejectIf(!app.prepared || app.draining.Load() || view.DataEpoch != app.epoch, platform.CodeDependencyUnavailable, false, "本域应用或当前代次尚未就绪")
	try.IO(app.db.PingContext(work), platform.CodeDependencyUnavailable, false, "本域私有存储不可用")
	health, _ := Health(work, app)
	ready := health.Readiness(view, &app.epoch, true)
	ready.RuntimeRevision = view.Revision
	ready.SafePoint = false
	return ready, nil
}
