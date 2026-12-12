// Package transport 实现 content 域的 HTTP 生命周期与匿名状态端点。
// 业务路由待本域 x-handler 工作包完成后接入；此阶段不返回伪成功。
package transport

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/apivalidate"
	"nice-wiki/libs/platform/httpservice"
	"nice-wiki/libs/platform/privatehttp"
)

const (
	moduleName = "content"
)

const (
	stateReady int32 = iota
	stateDraining
	stateClosed
)

// Application 是本域内部运行容器，不作为HTTP DTO序列化。
type Application struct {
	config              platform.ServiceConfig
	runtime             platform.SiteConfigClient
	openedEpoch         platform.Identifier
	journalRecovered    bool
	restoreControlReady bool
	businessReady       bool
	state               atomic.Int32
	serveStarted        atomic.Bool
	shutdownOnce        sync.Once
	shutdownErr         error
	httpServer          *http.Server
	closers             []func() error
	router              *apivalidate.PathRouter
	background          []platform.BackgroundTask
}

// NewApplication 创建仅含匿名状态路由的容器。businessReady 必须由后续
// 工作包在所有本域 handler、存储和后台任务均接入后置为true。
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
	application.httpServer = &http.Server{
		Addr:              config.Listen,
		Handler:           application.router,
		ReadHeaderTimeout: 5 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}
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
	a.state.CompareAndSwap(stateReady, stateDraining)
	if err := a.httpServer.Shutdown(ctx); err != nil {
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
func Serve(ctx context.Context, app *Application) error {
	if app == nil || app.httpServer == nil {
		return platform.NewError(platform.CodeValidation, false, "content应用未装配")
	}
	if !app.serveStarted.CompareAndSwap(false, true) {
		return platform.NewError(platform.CodeConflict, false, "同Application重复启动Serve")
	}
	shutdownDone := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			_ = Shutdown(shutdownCtx, app)
			cancel()
		case <-shutdownDone:
		}
	}()

	err := privatehttp.ListenAndServe(app.httpServer)
	close(shutdownDone)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	if err != nil {
		return platform.NewError(platform.CodeInternal, false, "HTTP服务不可恢复错误")
	}
	return nil
}

// Shutdown 拒绝新入口并等待HTTP在途请求到安全点。
func Shutdown(ctx context.Context, app *Application) error {
	if app == nil || app.httpServer == nil {
		return platform.NewError(platform.CodeValidation, false, "content应用未装配")
	}
	app.shutdownOnce.Do(func() {
		app.state.CompareAndSwap(stateReady, stateDraining)
		if err := app.httpServer.Shutdown(ctx); err != nil {
			if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
				app.shutdownErr = platform.NewError(platform.CodeDeadlineExceeded, true, "关闭期限内未能安全停止在途操作")
				return
			}
			app.shutdownErr = platform.NewError(platform.CodeInternal, false, "关闭HTTP服务失败")
			return
		}
		for i := len(app.closers) - 1; i >= 0; i-- {
			_ = app.closers[i]()
		}
		app.state.Store(stateClosed)
	})
	return app.shutdownErr
}

// Health 仅读本进程生命周期，不查询远程依赖、模型或业务存储。
func Health(ctx context.Context, app *Application) (httpservice.HealthStatus, error) {
	if app == nil || app.httpServer == nil || app.state.Load() == stateClosed {
		return httpservice.HealthStatus{}, platform.NewError(platform.CodeDependencyUnavailable, true, "进程已关闭或服务循环不可用")
	}
	return httpservice.Healthy(moduleName, http.StatusOK), nil
}

// Ready 检查控制区、运行权威和当前数据代次；业务依赖未完成时不返回就绪。
func Ready(ctx context.Context, app *Application) (httpservice.ServiceReadiness, error) {
	if app == nil || app.httpServer == nil || app.state.Load() == stateClosed {
		return httpservice.ServiceReadiness{}, platform.NewError(platform.CodeDependencyUnavailable, true, "进程已关闭或服务循环不可用")
	}
	if !app.journalRecovered || !app.restoreControlReady || !app.businessReady {
		return httpservice.ServiceReadiness{}, platform.NewError(platform.CodeDependencyUnavailable, true, "content启动依赖尚未完成")
	}
	health, err := Health(ctx, app)
	if err != nil {
		return httpservice.ServiceReadiness{}, err
	}
	view, err := httpservice.ReadRuntime(ctx, app.runtime, app.openedEpoch)
	if err != nil {
		return httpservice.ServiceReadiness{}, err
	}
	return health.Readiness(view, httpservice.ActiveEpoch(app.openedEpoch), true), nil
}
