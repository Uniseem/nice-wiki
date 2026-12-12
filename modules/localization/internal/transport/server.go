// Package transport 装配 localization 服务的 HTTP 路由、探针和资源释放流程。
package transport

import (
	"context"
	"encoding/json"
	"net/http"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/apivalidate"
	"nice-wiki/libs/platform/httpservice"
	"nice-wiki/libs/platform/problem"
	"nice-wiki/libs/platform/try"
)

const moduleName = "localization"

// Application 是 localization 装配完成后的内部容器，不序列化到 HTTP。
type Application struct {
	config              platform.ServiceConfig
	anchors             platform.TrustAnchors
	runtime             platform.SiteConfigClient
	openedEpoch         platform.Identifier
	journalRecovered    bool
	restoreControlReady bool

	*httpservice.Container
	router *apivalidate.PathRouter
}

// NewApplication 组装 HTTP 容器并注册匿名健康/就绪路由。业务路由与
// worker 必须等对应合同函数实现后再接入。
func NewApplication(config platform.ServiceConfig, anchors platform.TrustAnchors, runtimeAuthority platform.SiteConfigClient, openedEpoch platform.Identifier) *Application {
	application := &Application{
		config:              config,
		anchors:             anchors,
		runtime:             runtimeAuthority,
		openedEpoch:         openedEpoch,
		restoreControlReady: len(anchors.Services) > 0,
	}
	mux := http.NewServeMux()
	application.registerHealthRoutes(mux)
	application.router = apivalidate.NewPathRouter(mux)
	application.Container = httpservice.NewContainer(config.Listen, application.router)
	return application
}

// Mount 把业务处理器挂到规格里除健康/就绪外的每个路由，并标记 journal 已恢复；
// closer 在关闭时释放存储等资源。
func (a *Application) Mount(handler http.Handler, paths map[string][]string, closer func()) {
	for path, methods := range paths {
		if path == "/healthz" || path == "/readyz" {
			continue
		}
		for _, method := range methods {
			a.router.Handle(method, path, handler)
		}
	}
	a.journalRecovered = true
	a.OnClose(func() error { closer(); return nil })
}

func (a *Application) registerHealthRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		status, err := Health(r.Context(), a)
		if err != nil {
			writeProblem(w, err)
			return
		}
		writeJSON(w, http.StatusOK, status)
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		readiness, err := Ready(r.Context(), a)
		if err != nil {
			writeProblem(w, err)
			return
		}
		writeJSON(w, http.StatusOK, readiness)
	})
}

// Health 只查看本进程状态，不访问远端服务。
func Health(ctx context.Context, app *Application) (httpservice.HealthStatus, error) {
	if app == nil || app.Host.Closed() {
		return httpservice.HealthStatus{}, platform.NewError(platform.CodeDependencyUnavailable, true, "进程已关闭或HTTP服务不可用")
	}
	return httpservice.Healthy(moduleName, "ready", "health", "ready"), nil
}

// Ready 返回运行权威快照；未恢复本域 journal 或控制信任锚时不宣称就绪。
func Ready(ctx context.Context, app *Application) (_ httpservice.ServiceReadiness, caught error) {
	defer try.Return(&caught)
	try.RejectIf(app == nil || app.Host.Closed(), platform.CodeDependencyUnavailable, true, "进程已关闭")
	health := try.Value(Health(ctx, app))
	try.RejectIf(app.runtime == nil, platform.CodeDependencyUnavailable, true, "运行权威不可用")
	view := try.Value(httpservice.ReadRuntime(ctx, app.runtime, app.openedEpoch))
	try.RejectIf(!app.restoreControlReady || !app.journalRecovered, platform.CodeDependencyUnavailable, true, "本域恢复资源尚未完成")
	return health.Readiness(view, &view.DataEpoch, false), nil
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func writeProblem(w http.ResponseWriter, err error) {
	_ = problem.WriteProblem(w, problem.FromError(err, platform.NewIdentifier()))
}

// SetBackgroundTasks 登记随进程运行的后台循环。
var _ platform.BackgroundApplication = (*Application)(nil)
