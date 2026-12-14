// Package transport 装配 identity 服务的 HTTP 路由、探针和资源释放流程。
package transport

import (
	"context"
	"net/http"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/apivalidate"
	"nice-wiki/libs/platform/httpservice"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/serviceclient"
	"nice-wiki/libs/platform/try"
	identity "nice-wiki/modules/identity/internal"
	"nice-wiki/modules/identity/internal/gen"
)

type operationExecutor[I any, O any] func(context.Context, platform.OperationContext, I) (O, error)

const moduleName = "identity"

// Application 是 identity 装配完成后的内部容器（x-internal，不序列化）。
type Application struct {
	config              platform.ServiceConfig
	anchors             platform.TrustAnchors
	runtime             platform.SiteConfigClient
	store               *identity.Store
	openedEpoch         platform.Identifier
	sessionRuntime      identity.SessionRuntime
	loginRuntime        identity.LoginRuntime
	registrationRuntime identity.RegistrationClient
	admission           *lifecycle.Admission

	*httpservice.Container
}

// NewApplication 组装真实认证组并要求公共入口核对完整OpenAPI覆盖。
// 缺其余handler明确失败；openedEpoch绑定当前打开的业务代次。
func NewApplication(config platform.ServiceConfig, anchors platform.TrustAnchors, runtimeAuthority platform.SiteConfigClient, store *identity.Store, openedEpoch platform.Identifier, sessionRuntime identity.SessionRuntime) (_ *Application, caught error) {
	defer try.Return(&caught)
	admission := lifecycle.NewAdmission(moduleName, runtimeAuthority.ReadRuntimeState, openedEpoch)
	application := &Application{config: config, anchors: anchors, runtime: runtimeAuthority, store: store,
		openedEpoch: openedEpoch, sessionRuntime: sessionRuntime,
		loginRuntime:        identity.LoginRuntime{Client: serviceclient.NewTrafficGuardClient(config.Dependencies["traffic-guard"], moduleName, sessionRuntime.Key)},
		registrationRuntime: identity.RegistrationClient{Client: serviceclient.NewSiteConfigClient(config.Dependencies["site-config"], moduleName, sessionRuntime.Key)},
		admission:           admission}
	spec, err := gen.GetSwagger()
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "身份HTTP规格不可读取")
	handlers := application.operationHandlers()
	callers := map[string][]string{}
	for id := range handlers {
		if id != "health" && id != "ready" {
			callers[id] = []string{"portal"}
		}
	}
	callers["checkAuthorization"] = []string{"portal", "identity", "site-config", "content", "media", "public-site", "model-gateway", "knowledge", "qa", "localization", "memory", "traffic-guard", "jobs", "analytics"}
	maintenanceOperations := map[string]bool{
		"checkAuthorization": true, "verifySessionCSRF": true,
	}
	limits := map[string]int64{}
	for id := range handlers {
		limits[id] = 16 << 10
	}
	handler := try.Value(apivalidate.NewServiceHandler(spec, platform.ServiceBoundaryConfig{
		Self: moduleName, Anchors: anchors, OpenedDataEpoch: openedEpoch, AllowedCallers: callers,
		AdmitBusiness: admission.AdmitBusiness, OperationBodyLimits: limits,
		MaintenanceOperations: maintenanceOperations,
		Runtime:               lifecycle.CachedRuntime(runtimeAuthority),
		Authorize:             application.authorizeOperation,
	}, handlers))
	application.Container = httpservice.NewContainer(config.Listen, handler)
	return application, nil
}

// identityContext 只装配进程持有的资源；可信op由平台入口一次建立。
func (a *Application) identityContext(ctx context.Context) context.Context {
	ctx = identity.WithIdentityStore(ctx, a.store)
	ctx = identity.WithSessionRuntime(ctx, a.sessionRuntime)
	ctx = identity.WithSessionCursorKey(ctx, a.sessionRuntime.Key)
	ctx = identity.WithLoginRuntime(ctx, a.loginRuntime)
	return identity.WithRegistrationRuntime(ctx, a.registrationRuntime)
}

func (a *Application) authorizeOperation(ctx context.Context, op platform.OperationContext, permission, action string) (caught error) {
	defer try.Return(&caught)
	sessionID := op.Actor.SessionID
	decision := try.Value(identity.CheckAuthorization(a.identityContext(ctx), op, identity.AuthorizationRequest{
		SubjectID: op.Actor.SubjectID, SessionID: &sessionID, SiteID: op.Actor.SiteID, Permission: permission, Action: action}))
	try.RejectIf(!decision.Authorized, platform.CodeForbidden, false, "当前账户没有该操作权限")
	return nil
}

// operationHandlers 只登记真实已完成用例；缺其他合同操作时公共工厂拒绝整个启动。
func (a *Application) operationHandlers() map[string]http.Handler {
	handlers := map[string]http.Handler{
		"readRegistrationState":   jsonOperation(a, identity.ReadRegistrationState),
		"registerFirstSuperadmin": jsonOperation(a, identity.RegisterFirstSuperadmin),
		"createSession":           jsonOperation(a, identity.CreateSession),
		"refreshSession":          jsonOperation(a, identity.RefreshSession),
		"createAccount":           jsonOperation(a, identity.CreateAccount),
		"setAccountStatus": jsonOperation(a, identity.SetAccountStatus, func(r *http.Request, input *identity.SetAccountStatusInput) error {
			return apivalidate.Paths[identity.SetAccountStatusInput]("身份路径无法绑定", "accountId")(r, input)
		}),
		"setAccountPermissions": jsonOperation(a, identity.SetAccountPermissions, func(r *http.Request, input *identity.SetAccountPermissionsInput) error {
			return apivalidate.Paths[identity.SetAccountPermissionsInput]("身份路径无法绑定", "accountId")(r, input)
		}),
		"resetAccountPassword": jsonOperation(a, identity.ResetAccountPassword, func(r *http.Request, input *identity.ResetAccountPasswordInput) error {
			return apivalidate.Paths[identity.ResetAccountPasswordInput]("身份路径无法绑定", "accountId")(r, input)
		}),
		"readSelf":           jsonOperation(a, identity.ReadSelf),
		"readPreferences":    jsonOperation(a, identity.ReadPreferences),
		"updatePreferences":  jsonOperation(a, identity.UpdatePreferences),
		"changePassword":     jsonOperation(a, identity.ChangePassword),
		"verifySessionCSRF":  jsonOperation(a, identity.VerifySessionCSRF),
		"checkAuthorization": jsonOperation(a, identity.CheckAuthorization),
		"listMCPTokens":      jsonOperation(a, identity.ListMCPTokens),
		"createMCPToken":     jsonOperation(a, identity.CreateMCPToken),
		"revokeMCPToken": jsonOperation(a, identity.RevokeMCPToken, func(r *http.Request, input *identity.RevokeMCPTokenInput) error {
			return apivalidate.Paths[identity.RevokeMCPTokenInput]("身份路径无法绑定", "tokenId")(r, input)
		}),
		"health": apivalidate.Probe(a, Health),
		"ready":  apivalidate.Probe(a, Ready),
	}
	handlers["listAccounts"] = queryOperation(a, identity.ListAccounts)
	handlers["readSessions"] = queryOperation(a, identity.ReadSessions)
	handlers["revokeSession"] = queryOperation(a, identity.RevokeSession)
	return handlers
}

func jsonOperation[I, O any](a *Application, run operationExecutor[I, O], binds ...func(*http.Request, *I) error) http.Handler {
	return apivalidate.BoundAPI{Bind: a.BindIdentity, Missing: "可信服务入口缺失"}.Handle(http.StatusOK, true,
		apivalidate.JSONOperation(func(ctx context.Context, op platform.OperationContext, input I) (O, error) {
			return run(a.BindIdentity(ctx), op, input)
		}, "身份输入不可解码", binds...))
}

func queryOperation[I, O any](a *Application, run operationExecutor[I, O]) http.Handler {
	return apivalidate.BoundAPI{Bind: a.BindIdentity, Missing: "可信服务入口缺失"}.Handle(http.StatusOK, false,
		apivalidate.Query(func(ctx context.Context, op platform.OperationContext, input I) (O, error) {
			return run(a.BindIdentity(ctx), op, input)
		}))
}

func (a *Application) BindIdentity(ctx context.Context) context.Context {
	return a.identityContext(ctx)
}

func (a *Application) InstallBackgroundTasks(siteConfig platform.SiteConfigClient, publisher platform.EventPublisher) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(siteConfig == nil || publisher == nil || !platform.ValidIdentifier(a.openedEpoch), platform.CodeDependencyUnavailable, false, "身份后台真实运行依赖未装配")
	try.RejectIf(len(a.BackgroundTasks()) != 0, platform.CodeConflict, false, "身份后台入口重复装配")
	a.SetBackgroundTasks(try.Value(identity.NewBackgroundTasks(a.store, siteConfig, a.admission, publisher, a.openedEpoch, a.sessionRuntime)))
	a.OnClose(a.store.Close)
	return nil
}

// Health 只查看本进程状态，不访问远端服务。
func Health(ctx context.Context, app *Application) (httpservice.HealthStatus, error) {
	if app.Host.Closed() {
		return httpservice.HealthStatus{}, platform.NewError(platform.CodeDependencyUnavailable, true, "进程已关闭")
	}
	return httpservice.Healthy(moduleName, http.StatusOK), nil
}

// Ready 确认本域配置、信任锚、业务库schema与决定日志完整且运行权威
// 可达；数据代次与打开时不一致返回503。就绪不代表维护已解除。
func Ready(ctx context.Context, app *Application) (_ httpservice.ServiceReadiness, caught error) {
	defer try.Return(&caught)
	health := try.Value(Health(ctx, app))
	view := try.Value(httpservice.ReadRuntime(ctx, app.runtime, app.openedEpoch))
	initialized := try.Value(app.store.HasSuperadmin(ctx))
	openedEpoch := string(app.openedEpoch)
	ready := health.Readiness(view, &openedEpoch, initialized)
	ready.JournalRecovered = app.store.JournalRecovered
	return ready, nil
}
