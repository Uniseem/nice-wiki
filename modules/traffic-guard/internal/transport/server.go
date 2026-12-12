// Package transport 装配服务探针和 HTTP 生命周期。
package transport

import (
	"context"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/apivalidate"
	"nice-wiki/libs/platform/httpservice"
	"nice-wiki/libs/platform/try"
)

type Application struct {
	*httpservice.Server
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

func Health(ctx context.Context, app *Application) (httpservice.HealthStatus, error) {
	if app == nil || !app.Active() {
		return httpservice.HealthStatus{}, platform.NewError(platform.CodeDependencyUnavailable, true, "服务循环不可用")
	}
	return httpservice.Healthy("traffic-guard", "ready"), nil
}

func Ready(ctx context.Context, app *Application) (_ httpservice.ServiceReadiness, caught error) {
	defer try.Return(&caught)
	try.RejectIf(app == nil, platform.CodeDependencyUnavailable, true, "服务循环不可用")
	view := try.Value(app.ReadyView(ctx))
	health := try.Value(Health(ctx, app))
	return health.Readiness(view, &view.DataEpoch, false), nil
}
