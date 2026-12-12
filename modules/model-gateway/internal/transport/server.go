// Package transport 装配 model-gateway 服务的 HTTP 路由、探针和资源释放流程。
package transport

import (
	"context"
	"net/http"

	"nice-wiki/libs/platform/apivalidate"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/httpservice"
	"nice-wiki/libs/platform/try"
)

const moduleName = "model-gateway"

// Application 是本域启动后的内部容器，不能作为HTTP DTO序列化。
type Application struct {
	config              platform.ServiceConfig
	anchors             platform.TrustAnchors
	runtime             platform.SiteConfigClient
	activeDataEpoch     platform.Identifier
	journalRecovered    bool
	restoreControlReady bool
	businessReady       bool

	host               *httpservice.Host
	workerCancel       context.CancelFunc
	background         []platform.BackgroundTask
	closeResources     func(context.Context) error
	safePoint          func(context.Context) (bool, error)
	readInitialization func(context.Context) (bool, error)
}

// NewApplication 创建生命周期容器与匿名健康/就绪路由。只有在本域业务
// 依赖完成后，调用方才应把 businessReady 设为true并返回该容器。
func NewApplication(
	config platform.ServiceConfig,
	anchors platform.TrustAnchors,
	runtime platform.SiteConfigClient,
	activeDataEpoch platform.Identifier,
	journalRecovered, restoreControlReady, businessReady bool,
) *Application {
	application := &Application{
		config:              config,
		anchors:             anchors,
		runtime:             runtime,
		activeDataEpoch:     activeDataEpoch,
		journalRecovered:    journalRecovered,
		restoreControlReady: restoreControlReady,
		businessReady:       businessReady,
	}
	mux := apivalidate.StatusMux(application, Health, Ready)
	application.host = httpservice.NewHost(config.Listen, mux)
	return application
}

// Serve 与 Shutdown 实现 platform.Application，供进程模板调用。
func (a *Application) Serve(ctx context.Context) error    { return Serve(ctx, a) }
func (a *Application) Shutdown(ctx context.Context) error { return Shutdown(ctx, a) }

// Serve 启动单个HTTP监听；ctx取消时进入统一安全关闭流程。
func Serve(ctx context.Context, app *Application) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(app == nil || app.host == nil, platform.CodeValidation, false, "Application未装配")
	return app.host.Run(ctx, app.Drain)
}

// Shutdown 停止工作循环和 HTTP 入口后关闭本域资源。
func Shutdown(ctx context.Context, app *Application) error {
	if app == nil || app.host == nil {
		return platform.NewError(platform.CodeValidation, false, "Application未装配")
	}
	return app.host.CloseOnce(func() error {
		if err := app.Drain(ctx); err != nil {
			return err
		}
		if app.closeResources != nil {
			return app.closeResources(ctx)
		}
		return nil
	})
}

// Health 只查看本进程状态，不访问远端服务。
func Health(ctx context.Context, app *Application) (httpservice.HealthStatus, error) {
	if app == nil || !app.host.Active() {
		return httpservice.HealthStatus{}, platform.NewError(platform.CodeDependencyUnavailable, true, "服务循环不可用")
	}
	return httpservice.Healthy(moduleName, "ready"), nil
}

// Ready 检查控制区、运行权威、恢复状态和当前数据代次；业务依赖未完成
// 时保持失败，不以空数据库或未绑定handler宣称就绪。
func Ready(ctx context.Context, app *Application) (_ httpservice.ServiceReadiness, caught error) {
	defer try.Return(&caught)
	try.RejectIf(app == nil || !app.host.Active(), platform.CodeDependencyUnavailable, true, "服务循环不可用")
	try.RejectIf(!app.restoreControlReady || !app.journalRecovered || !app.businessReady, platform.CodeDependencyUnavailable, true, "model-gateway启动依赖尚未完成")
	view := try.Value(httpservice.ReadRuntime(ctx, app.runtime, app.activeDataEpoch))
	activeEpoch := app.activeDataEpoch
	if activeEpoch == "" {
		activeEpoch = view.DataEpoch
	}
	try.RejectIf(app.safePoint == nil || app.readInitialization == nil, platform.CodeDependencyUnavailable, false, "实际控制安全点未装配")
	safePoint := try.Value(app.safePoint(ctx))
	initialized := try.Value(app.readInitialization(ctx))
	health := try.Value(Health(ctx, app))
	ready := health.Readiness(view, httpservice.ActiveEpoch(activeEpoch), initialized)
	ready.RuntimeRevision = view.Revision
	ready.SafePoint = safePoint
	ready.PublicRequestsAllowed = ready.PublicRequestsAllowed && app.host.Ready()
	return ready, nil
}

// ConfigureBusiness仅由完整本域启动装配调用，不持有或复制通用任务实现。
func (a *Application) ConfigureBusiness(handler http.Handler, tasks []platform.BackgroundTask, closeResources func(context.Context) error, safePoint func(context.Context) (bool, error), readInitialization func(context.Context) (bool, error)) {
	mux := a.host.Handler.(*http.ServeMux)
	mux.Handle("/", handler)
	a.background = append([]platform.BackgroundTask{}, tasks...)
	a.closeResources = closeResources
	a.safePoint = safePoint
	a.readInitialization = readInitialization
}
func (a *Application) BackgroundTasks() []platform.BackgroundTask {
	return append([]platform.BackgroundTask{}, a.background...)
}

// Drain只停HTTP并等在途，等平台RunService取消并等完所有后台之后Shutdown才关私有库。
func (a *Application) Drain(ctx context.Context) error {
	a.host.BeginDrain()
	if a.workerCancel != nil {
		a.workerCancel()
	}
	if err := a.host.StopHTTP(ctx); err != nil {
		return platform.NormalizeIOError(err, platform.CodeDeadlineExceeded, true, "关闭期限内HTTP在途尚未排空")
	}
	return nil
}

var _ platform.BackgroundApplication = (*Application)(nil)
