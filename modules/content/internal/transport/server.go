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

	host       *httpservice.Host
	closers    []func() error
	router     *apivalidate.PathRouter
	background []platform.BackgroundTask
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
	application.host = httpservice.NewHost(config.Listen, application.router)
	return application
}

// SetBackground 登记随进程运行的后台任务（事件转发等）。
func (a *Application) SetBackground(tasks []platform.BackgroundTask) { a.background = tasks }

// BackgroundTasks 实现 platform.BackgroundApplication。
func (a *Application) BackgroundTasks() []platform.BackgroundTask {
	return append([]platform.BackgroundTask{}, a.background...)
}

// Drain 只停止接收新 HTTP 并等待在途请求；后台任务退出后才由 Shutdown 关闭存储。
func (a *Application) Drain(ctx context.Context) error {
	if err := a.host.StopHTTP(ctx); err != nil {
		return platform.NewError(platform.CodeDeadlineExceeded, true, "关闭期限内未能安全停止在途操作")
	}
	return nil
}

// OnShutdown 登记随进程关闭的资源（数据库、编辑锁等）。
func (a *Application) OnShutdown(closer func() error) { a.closers = append(a.closers, closer) }

// Serve 与 Shutdown 实现 platform.Application，供进程模板调用。
func (a *Application) Serve(ctx context.Context) error    { return Serve(ctx, a) }
func (a *Application) Shutdown(ctx context.Context) error { return Shutdown(ctx, a) }

// Serve 启动单个HTTP监听；ctx取消时请求安全关闭。
func Serve(ctx context.Context, app *Application) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(app == nil || app.host == nil, platform.CodeValidation, false, "content应用未装配")
	return app.host.ListenUntil(ctx, nil, app.Shutdown)
}

// Shutdown 拒绝新入口并等待HTTP在途请求到安全点。
func Shutdown(ctx context.Context, app *Application) error {
	if app == nil || app.host == nil {
		return platform.NewError(platform.CodeValidation, false, "content应用未装配")
	}
	return app.host.Stop(ctx, func() error {
		for i := len(app.closers) - 1; i >= 0; i-- {
			_ = app.closers[i]()
		}
		return nil
	})
}

// Health 只查看本进程状态，不访问远端服务。
func Health(ctx context.Context, app *Application) (httpservice.HealthStatus, error) {
	if app == nil || app.host.Closed() {
		return httpservice.HealthStatus{}, platform.NewError(platform.CodeDependencyUnavailable, true, "进程已关闭或服务循环不可用")
	}
	return httpservice.Healthy(moduleName, http.StatusOK), nil
}

// Ready 检查控制区、运行权威和当前数据代次；业务依赖未完成时不返回就绪。
func Ready(ctx context.Context, app *Application) (_ httpservice.ServiceReadiness, caught error) {
	defer try.Return(&caught)
	try.RejectIf(app == nil || app.host.Closed(), platform.CodeDependencyUnavailable, true, "进程已关闭或服务循环不可用")
	try.RejectIf(!app.journalRecovered || !app.restoreControlReady || !app.businessReady, platform.CodeDependencyUnavailable, true, "content启动依赖尚未完成")
	health := try.Value(Health(ctx, app))
	view := try.Value(httpservice.ReadRuntime(ctx, app.runtime, app.openedEpoch))
	return health.Readiness(view, httpservice.ActiveEpoch(app.openedEpoch), true), nil
}
