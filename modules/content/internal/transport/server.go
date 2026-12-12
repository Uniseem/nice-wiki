// Package transport 装配 content 服务的 HTTP 路由、探针和资源释放流程。
package transport

import (
	"context"
	"net/http"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/apivalidate"
	"nice-wiki/libs/platform/httpservice"
	"nice-wiki/libs/platform/try"
)

const moduleName = "content"

// Application 是本域内部运行容器，不作为HTTP DTO序列化。
type Application struct {
	config              platform.ServiceConfig
	runtime             platform.SiteConfigClient
	openedEpoch         platform.Identifier
	journalRecovered    bool
	restoreControlReady bool
	businessReady       bool

	*httpservice.Container
	router *apivalidate.PathRouter
}

// NewApplication 创建探针与路径路由器，启动前由 RegisterRoutes 挂载业务入口。
func NewApplication(config platform.ServiceConfig, runtime platform.SiteConfigClient, openedEpoch platform.Identifier, journalRecovered, restoreControlReady, businessReady bool) *Application {
	application := &Application{
		config:              config,
		runtime:             runtime,
		openedEpoch:         openedEpoch,
		journalRecovered:    journalRecovered,
		restoreControlReady: restoreControlReady,
		businessReady:       businessReady,
	}
	mux := apivalidate.StatusMux(application, Health, Ready)
	application.router = apivalidate.NewPathRouter(mux)
	application.Container = httpservice.NewContainer(config.Listen, application.router)
	return application
}

// Health 只查看本进程状态，不访问远端服务。
func Health(ctx context.Context, app *Application) (httpservice.HealthStatus, error) {
	if app == nil || app.Host.Closed() {
		return httpservice.HealthStatus{}, platform.NewError(platform.CodeDependencyUnavailable, true, "进程已关闭或服务循环不可用")
	}
	return httpservice.Healthy(moduleName, http.StatusOK), nil
}

// Ready 检查控制区、运行权威和当前数据代次；业务依赖未完成时不返回就绪。
func Ready(ctx context.Context, app *Application) (_ httpservice.ServiceReadiness, caught error) {
	defer try.Return(&caught)
	try.RejectIf(app == nil || app.Host.Closed(), platform.CodeDependencyUnavailable, true, "进程已关闭或服务循环不可用")
	try.RejectIf(!app.journalRecovered || !app.restoreControlReady || !app.businessReady, platform.CodeDependencyUnavailable, true, "content启动依赖尚未完成")
	health := try.Value(Health(ctx, app))
	view := try.Value(httpservice.ReadRuntime(ctx, app.runtime, app.openedEpoch))
	return health.Readiness(view, httpservice.ActiveEpoch(app.openedEpoch), true), nil
}
