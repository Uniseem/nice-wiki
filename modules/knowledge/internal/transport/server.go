// Package transport 提供已完成用例的 HTTP 映射；完整应用仍须绑定全部 OpenAPI 操作。
package transport

import (
	"context"
	"database/sql"
	"net/http"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/apivalidate"
	"nice-wiki/libs/platform/httpservice"
	"nice-wiki/libs/platform/lifecycle"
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
		"estimateRebuildPlan":  ok(apivalidate.Post(build.EstimateRebuildPlan)),
		"approveRebuildPlan":   ok(apivalidate.Body(build.ApproveRebuildPlan, "重建批准路径与正文不一致", apivalidate.MatchPath("planId", "重建批准路径与正文不一致", func(i *build.ApproveRebuildPlanInput) string { return i.PlanId }))),
		"readJobRecovery":      ok(apivalidate.Body(domainruntime.ReadJobRecovery, "恢复路径与原任务不一致", apivalidate.MatchPath("jobId", "恢复路径与原任务不一致", func(i *domainruntime.ReadJobRecoveryInput) string { return i.JobID }))),
		"readIndexOptions":     ok(apivalidate.Read(admin.ReadIndexOptions, nil)),
		"putIndexConfig":       ok(apivalidate.Post(indexconfig.PutIndexConfig)),
		"createBuild":          api.Handle(http.StatusAccepted, apivalidate.Post(build.CreateBuild)),
		"cancelBuild":          ok(apivalidate.Body(build.CancelBuild, "构建取消路径与正文不一致", apivalidate.MatchPath("buildId", "构建取消路径与正文不一致", func(i *build.CancelBuildInput) string { return i.BuildId }))),
		"readIndexConfig":      ok(apivalidate.Read(indexconfig.ReadIndexConfig, nil)),
		"searchKnowledge":      ok(apivalidate.Post(search.Retrieve)),
		"readSections":         ok(apivalidate.Post(search.ReadSections)),
		"readDocumentIndex":    ok(apivalidate.Post(card.ReadDocumentIndex)),
		"readSiteOverview":     ok(apivalidate.Post(overview.ReadSiteOverview)),
		"refreshSiteOverview":  api.Handle(http.StatusAccepted, apivalidate.Post(overview.RefreshSiteOverview)),
		"readDocumentChunks":   ok(apivalidate.Post(search.ReadDocumentChunks)),
		"createQueryEmbedding": ok(apivalidate.Post(search.CreateQueryEmbedding)),
		"getBuild":             ok(apivalidate.Input(admin.GetBuild)),
		"listBuilds":           ok(apivalidate.Input(admin.ListBuilds)),
		"redactDiagnostics":    ok(apivalidate.Input(admin.RedactDiagnostics)),
	}
}

// Application 的HTTP与资源关闭顺序由platform.RunService统一监督。
type Application struct {
	*httpservice.Container
	db       *sql.DB
	runtime  platform.SiteConfigClient
	epoch    string
	prepared bool
}

// NewApplication 核完整路由和后台入口；缺worker或控制操作时不返回假就绪容器。
func NewApplication(config platform.ServiceConfig, anchors platform.TrustAnchors, authority platform.SiteConfigClient, epoch string, db *sql.DB, bind func(context.Context) context.Context, authorize func(context.Context, platform.OperationContext, string, string) error, tasks []platform.BackgroundTask) (_ *Application, caught error) {
	defer try.Return(&caught)
	app := &Application{db: db, runtime: authority, epoch: epoch, Container: httpservice.NewContainer(config.Listen, nil), prepared: true}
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
	app.Host.Server.Handler = router
	app.SetBackgroundTasks(tasks)
	app.OnClose(db.Close)
	return app, nil
}
func Health(ctx context.Context, app *Application) (httpservice.HealthStatus, error) {
	return httpservice.Healthy("knowledge", "ready", "knowledge.manage"), nil
}
func Ready(ctx context.Context, app *Application) (_ httpservice.ServiceReadiness, caught error) {
	defer try.Return(&caught)
	work, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	view := try.Value(lifecycle.ReadRuntime(work, app.runtime))
	try.RejectIf(!app.prepared || !app.Host.Ready() || view.DataEpoch != app.epoch, platform.CodeDependencyUnavailable, false, "本域应用或当前代次尚未就绪")
	try.IO(app.db.PingContext(work), platform.CodeDependencyUnavailable, false, "本域私有存储不可用")
	health, _ := Health(work, app)
	ready := health.Readiness(view, &app.epoch, true)
	ready.RuntimeRevision = view.Revision
	ready.SafePoint = false
	return ready, nil
}
