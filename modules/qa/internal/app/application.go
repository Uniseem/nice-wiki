// Package app 装配服务探针和 HTTP 生命周期。
package app

import (
	"context"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/apivalidate"
	"nice-wiki/libs/platform/httpservice"
	"nice-wiki/modules/qa/internal/gen"
)

type Application struct {
	*httpservice.Server
	tasks []platform.BackgroundTask
}

func NewApplication(config platform.ServiceConfig, _ platform.TrustAnchors, runtime platform.SiteConfigClient, activeDataEpoch platform.Identifier) *Application {
	app := &Application{}
	app.Server = httpservice.New(config.Listen, runtime, activeDataEpoch, apivalidate.StatusMux(app, Health, Ready))
	return app
}

func (a *Application) Serve(ctx context.Context) error    { return Serve(ctx, a) }
func (a *Application) Shutdown(ctx context.Context) error { return Shutdown(ctx, a) }

func Serve(ctx context.Context, app *Application) error {
	if app == nil {
		return platform.NewError(platform.CodeValidation, false, "Application未装配")
	}
	return app.Server.Serve(ctx)
}

func Shutdown(ctx context.Context, app *Application) error {
	if app == nil {
		return platform.NewError(platform.CodeValidation, false, "Application未装配")
	}
	return app.Server.Shutdown(ctx)
}

func Health(ctx context.Context, app *Application) (gen.HealthStatus, error) {
	if app == nil || !app.Active() {
		return gen.HealthStatus{}, platform.NewError(platform.CodeDependencyUnavailable, true, "服务循环不可用")
	}
	return gen.HealthStatus{Module: "qa", Version: "1", Status: "ready", Capabilities: []string{}}, nil
}

func Ready(ctx context.Context, app *Application) (gen.ServiceReadiness, error) {
	if app == nil {
		return gen.ServiceReadiness{}, platform.NewError(platform.CodeDependencyUnavailable, true, "服务循环不可用")
	}
	view, err := app.ReadyView(ctx)
	if err != nil {
		return gen.ServiceReadiness{}, err
	}
	health, err := Health(ctx, app)
	if err != nil {
		return gen.ServiceReadiness{}, err
	}
	return gen.ServiceReadiness{
		Health: health, ActiveDataEpoch: &view.DataEpoch,
		Maintenance:           view.Maintenance,
		PublicRequestsAllowed: !view.Maintenance && view.Phase == platform.PhaseRunning,
		JournalRecovered:      true, SafePoint: true,
	}, nil
}

// SetBackgroundTasks 登记随进程运行的后台循环（事件转发等）。
func (a *Application) SetBackgroundTasks(tasks []platform.BackgroundTask) { a.tasks = tasks }

func (a *Application) BackgroundTasks() []platform.BackgroundTask {
	return append([]platform.BackgroundTask{}, a.tasks...)
}
