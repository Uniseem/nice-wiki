// Package transport 装配 site-config 服务的 HTTP 路由、探针和资源释放流程。
package transport

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/apivalidate"
	"nice-wiki/libs/platform/httpservice"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/try"
	siteconfig "nice-wiki/modules/site-config/internal"
	"nice-wiki/modules/site-config/internal/gen"
)

const moduleName = "site-config"

// Application 是 site-config 装配完成后的内部容器（x-internal，不序列化）。
// runtime 是本域权威读取器：本域即运行状态权威，读取自身控制库而非
// 远端 HTTP。
type Application struct {
	config      platform.ServiceConfig
	anchors     platform.TrustAnchors
	runtime     platform.SiteConfigClient
	active      *siteconfig.ActiveStore
	relay       siteconfig.RelayRuntime
	openedEpoch platform.Identifier

	*httpservice.Container
}

// NewApplication 只向统一入口提供真实已实现的handler；缺登记操作时
// 平台工厂返回错误，不能把部分业务接线伪装成完整服务就绪。
func NewApplication(config platform.ServiceConfig, anchors platform.TrustAnchors, runtimeAuthority platform.SiteConfigClient, activeStore *siteconfig.ActiveStore, admission *lifecycle.Admission, relayRuntime siteconfig.RelayRuntime, openedEpoch platform.Identifier, startBackgroundTasks bool,
	authorize func(context.Context, platform.OperationContext, string, string) error) (_ *Application, caught error) {
	defer try.Return(&caught)
	application := &Application{config: config, anchors: anchors, runtime: runtimeAuthority, active: activeStore, relay: relayRuntime, openedEpoch: openedEpoch}
	spec, err := gen.GetSwagger()
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "本域HTTP规格不可读")
	handler := try.Value(apivalidate.NewServiceHandler(spec, platform.ServiceBoundaryConfig{
		Self: moduleName, Anchors: anchors, Runtime: runtimeAuthority.ReadRuntimeState, OpenedDataEpoch: openedEpoch,
		AdmitBusiness:  admission.AdmitBusiness,
		AllowedCallers: serviceCallers(),
		ServiceActorCallers: map[string][]string{
			"readSiteConfig":            {"portal", "public-site", "content", "media", "localization", "identity", "knowledge", "model-gateway", "memory", "qa", "analytics", "traffic-guard", "jobs"},
			"readConfigObject":          {"public-site"},
			"resumeInitialization":      {"site-config"},
			"readHomeReferenceDecision": {"media"},
			"readPublicHome":            {"portal", "public-site"},
			"readPublicAppearance":      {"portal", "public-site"},
			"readThemePackage":          {"portal", "public-site"},
			"listResourceReferences":    {"media"},
		},
		MaintenanceOperations: map[string]bool{"readRuntimeState": true, "readInitializationStatus": true,
			"updateSiteConfig": true, "updateHome": true, "updateBranding": true, "updateFooter": true, "updateBanner": true, "restoreConfigRevision": true, "readHomeReferenceDecision": true},
		Authorize: authorize,
	}, application.serviceHandlers()))
	application.Container = httpservice.NewContainer(config.Listen, handler)
	application.OnClose(activeStore.Close)
	if closer, ok := runtimeAuthority.(interface{ Close() error }); ok {
		application.OnClose(closer.Close)
	}
	if !startBackgroundTasks {
		return application, nil
	}
	tasks := []platform.BackgroundTask{{Name: "site-config.home-reference-recovery", Run: func(ctx context.Context) error {
		return lifecycle.RunRecoveryLoop(ctx, platform.RecoveryLoopConfig{PollMillis: 1000, Runtime: admission.WriteRuntime, AdmitBatch: admission.AdmitBusiness,
			Recover: func(work context.Context) (caught error) {
				defer try.Return(&caught)
				op, _ := application.homeRecoveryOperation(work)
				result, err := siteconfig.RecoverHomeReferences(work, op, siteconfig.RecoverHomeReferencesInput{})
				try.RejectIf(err == nil && result.PendingCount > 0, platform.CodeDependencyUnavailable, true, "首页资源引用仍待收敛")
				var failure *platform.Error
				try.RejectIf(errors.As(err, &failure) && failure.Code == platform.CodeLocked, platform.CodeLocked, true, "首页恢复写窗口已暂停")
				return err
			}})
	}}}
	tasks = append(tasks, platform.BackgroundTask{Name: "site-config.outbox-relay", Run: func(ctx context.Context) error { return runRelayLoop(ctx, application) }})
	application.SetBackgroundTasks(tasks)
	application.SetBackgroundTasks(append(application.BackgroundTasks(), platform.BackgroundTask{Name: "site-config.outbox-relay", Run: func(ctx context.Context) error {
		return runRelayLoop(ctx, application)
	}}))
	return application, nil
}

func (a *Application) serviceHandlers() map[string]http.Handler {
	return map[string]http.Handler{
		"health":            apivalidate.Probe(a, Health),
		"ready":             apivalidate.Probe(a, Ready),
		"readSiteConfig":    serveJSON(siteconfig.ReadSiteConfig),
		"updateSiteConfig":  serveJSON(siteconfig.UpdateSiteConfig),
		"updateHome":        serveJSON(siteconfig.UpdateHome),
		"updateBranding":    serveJSON(siteconfig.UpdateBranding),
		"updateFooter":      serveJSON(siteconfig.UpdateFooter),
		"updateBanner":      serveJSON(siteconfig.UpdateBanner),
		"readConfigHistory": queryOperation(siteconfig.ReadConfigHistory, siteconfig.ReadConfigHistoryInput{}),
		"restoreConfigRevision": apivalidate.Handler(http.StatusOK, false, apivalidate.Body(siteconfig.RestoreConfigRevision, "请求正文无法转换", func(r *http.Request, i *siteconfig.RestoreConfigRevisionInput) error {
			i.RevisionID = r.PathValue("revisionId")
			return nil
		})),
		"listResourceReferences":   queryOperation(siteconfig.ListResourceReferences, siteconfig.ListResourceReferencesInput{Page: siteconfig.ResourceReferencePageRequest{Limit: 20}}),
		"readRuntimeState":         serveJSON(siteconfig.ReadRuntimeState),
		"readInitializationStatus": serveJSON(siteconfig.ReadInitializationStatus),
		"initializeSite":           serveJSON(siteconfig.InitializeSite),
		"resumeInitialization":     serveJSON(siteconfig.ResumeInitialization),
		"abortInitialization":      serveJSON(siteconfig.AbortInitialization),
		"readConfigObject":         http.HandlerFunc(serveConfigObject),
		"readAppearance":           serveJSON(siteconfig.ReadAppearance),
		"updateAppearance":         serveJSON(siteconfig.UpdateAppearance),
		"readPublicAppearance":     serveJSON(siteconfig.ReadPublicAppearance),
		"installTheme":             http.HandlerFunc(serveInstallTheme),
		"deleteTheme": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			op, _ := platform.OperationContextFrom(r.Context())
			result, err := siteconfig.DeleteTheme(r.Context(), op, r.PathValue("digest"))
			if err != nil {
				apivalidate.WriteRequestProblem(w, r, err)
				return
			}
			apivalidate.WriteJSON(w, http.StatusOK, result)
		}),
		"readThemePackage": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			op, _ := platform.OperationContextFrom(r.Context())
			raw, err := siteconfig.ReadThemePackage(r.Context(), op, r.PathValue("digest"))
			if err != nil {
				apivalidate.WriteRequestProblem(w, r, err)
				return
			}
			w.Header().Set("Content-Type", "application/zip")
			w.Header().Set("Content-Disposition", `attachment; filename="theme.zip"`)
			w.Header().Set("Cache-Control", "no-store")
			_, _ = w.Write(raw)
		}),
		"readThemeMarket":    serveJSON(siteconfig.ReadThemeMarket),
		"updateThemeMarket":  serveJSON(siteconfig.UpdateThemeMarket),
		"installMarketTheme": serveJSON(siteconfig.InstallMarketTheme),
		"readMarketThemePreview": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			op, _ := platform.OperationContextFrom(r.Context())
			raw, contentType, err := siteconfig.ReadMarketThemePreview(r.Context(), op, r.PathValue("themeId"), r.PathValue("version"))
			if err != nil {
				apivalidate.WriteRequestProblem(w, r, err)
				return
			}
			w.Header().Set("Content-Type", contentType)
			w.Header().Set("Cache-Control", "private, max-age=600")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			_, _ = w.Write(raw)
		}),
		"readPublicHome":            apivalidate.Handler(http.StatusOK, true, apivalidate.Input(siteconfig.ReadPublicHome)),
		"readHomeReferenceDecision": inputOperation(siteconfig.ReadHomeReferenceDecision),
	}
}

func inputOperation[I, O any](run func(context.Context, platform.OperationContext, I) (O, error)) http.Handler {
	return apivalidate.Handler(http.StatusOK, false, apivalidate.Input(run))
}
func queryOperation[I, O any](run func(context.Context, platform.OperationContext, I) (O, error), defaults I) http.Handler {
	return apivalidate.Handler(http.StatusOK, false, apivalidate.Query(run, defaults))
}

func serveJSON[Input, Result any](handler func(context.Context, platform.OperationContext, Input) (Result, error)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 身份、期限与结构由NewServiceHandler一次建立；此处仅协议转换。
		op, _ := platform.OperationContextFrom(r.Context())
		var input Input
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				apivalidate.WriteRequestProblem(w, r, platform.NewError(platform.CodeValidation, false, "请求正文无法转换"))
				return
			}
		}
		result, err := handler(r.Context(), op, input)
		if err != nil {
			apivalidate.WriteRequestProblem(w, r, err)
			return
		}
		apivalidate.WriteJSON(w, http.StatusOK, result)
	})
}

func serveConfigObject(w http.ResponseWriter, r *http.Request) {
	op, _ := platform.OperationContextFrom(r.Context())
	version, err := strconv.Atoi(r.URL.Query().Get("version"))
	if err != nil {
		apivalidate.WriteRequestProblem(w, r, platform.NewError(platform.CodeValidation, false, "对象版本无法转换"))
		return
	}
	result, err := siteconfig.ReadConfigObject(r.Context(), op, siteconfig.ReadConfigObjectInput{ObjectId: r.PathValue("objectId"), Version: version, ExpectedHash: r.URL.Query().Get("expectedHash")})
	if err != nil {
		apivalidate.WriteRequestProblem(w, r, err)
		return
	}
	defer result.Reader.Close()
	if deadline, ok := r.Context().Deadline(); ok {
		if err := http.NewResponseController(w).SetWriteDeadline(deadline); err != nil {
			apivalidate.WriteRequestProblem(w, r, platform.NewError(platform.CodeDependencyUnavailable, false, "对象响应不支持写截止"))
			return
		}
	}
	w.Header().Set("ETag", strconv.Quote(result.Object.Sha256))
	w.Header().Set("Content-Type", result.Object.MediaType)
	w.Header().Set("Content-Length", strconv.Itoa(result.Object.ByteSize))
	w.Header().Set("X-Object-Id", result.Object.ObjectId)
	w.Header().Set("X-Object-Version", strconv.Itoa(result.Object.Version))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	// 响应开始后不再附JSON错误；Content-Length令客户端识别截断。
	_, _ = io.CopyN(w, result.Reader, int64(result.Object.ByteSize))
}

// serveInstallTheme 读取上传的外观包（合同已限定 Content-Length 不超过 2MiB）。
func serveInstallTheme(w http.ResponseWriter, r *http.Request) {
	op, _ := platform.OperationContextFrom(r.Context())
	raw, err := io.ReadAll(io.LimitReader(r.Body, r.ContentLength))
	if err != nil || int64(len(raw)) != r.ContentLength {
		apivalidate.WriteRequestProblem(w, r, platform.NewError(platform.CodeValidation, false, "外观包读取不完整"))
		return
	}
	result, err := siteconfig.InstallTheme(r.Context(), op, raw)
	if err != nil {
		apivalidate.WriteRequestProblem(w, r, err)
		return
	}
	apivalidate.WriteJSON(w, http.StatusOK, result)
}

func serviceCallers() map[string][]string {
	stateful := []string{"identity", "site-config", "content", "media", "public-site", "model-gateway", "knowledge", "qa", "localization", "memory", "traffic-guard", "jobs", "analytics"}
	runtime := append(append([]string{}, stateful...), "portal", "agent")
	callers := map[string][]string{
		"readRuntimeState":         runtime,
		"readSiteConfig":           {"portal", "public-site", "content", "media", "localization", "identity", "knowledge", "model-gateway", "memory", "qa", "analytics", "traffic-guard", "jobs"},
		"readConfigObject":         {"portal", "public-site"},
		"readInitializationStatus": {"portal", "identity", "site-config", "knowledge", "model-gateway", "memory", "qa", "analytics", "traffic-guard", "jobs", "content", "media", "localization", "public-site"}, "resumeInitialization": {"portal", "site-config"},
		"readPublicHome": {"portal", "public-site"}, "listResourceReferences": {"portal", "media"}, "readHomeReferenceDecision": {"media"},
		"readPublicAppearance": {"portal", "public-site"}, "readThemePackage": {"portal", "public-site"},
	}
	for _, id := range []string{"initializeSite", "abortInitialization", "updateSiteConfig", "updateHome", "updateBranding", "updateFooter", "updateBanner", "readConfigHistory", "restoreConfigRevision",
		"readAppearance", "updateAppearance", "installTheme", "deleteTheme", "readThemeMarket", "updateThemeMarket", "readMarketThemePreview", "installMarketTheme"} {
		callers[id] = []string{"portal"}
	}
	return callers
}

func runRelayLoop(ctx context.Context, app *Application) error {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return nil
		}
		if view, err := app.runtime.ReadRuntimeState(ctx); err == nil {
			id := platform.NewIdentifier()
			op := platform.OperationContext{RequestID: id, OperationID: id, RootOperationID: id, CallerService: moduleName,
				DataEpoch: view.DataEpoch, Deadline: platform.Timestamp(time.Now().UTC().Add(30 * time.Second).Format(time.RFC3339Nano)),
				Actor: platform.AuthContext{Kind: "service", SubjectID: moduleName, SiteID: "system"}}
			_, relayErr := siteconfig.RelayOutbox(siteconfig.WithRelayRuntime(platform.WithOperationContext(ctx, op), app.relay), op, siteconfig.RelayOutboxInput{BatchLimit: 100})
			if relayErr != nil {
				var failure *platform.Error
				if !errors.As(relayErr, &failure) || (failure.Code != platform.CodeLocked && failure.Code != platform.CodeDependencyUnavailable && failure.Code != platform.CodeVersionMismatch) {
					return relayErr
				}
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

// Health 只查看本进程状态，不访问远端服务。
func Health(ctx context.Context, app *Application) (httpservice.HealthStatus, error) {
	if app.Host.Closed() {
		return httpservice.HealthStatus{}, platform.NewError(platform.CodeDependencyUnavailable, true, "进程已关闭")
	}
	return httpservice.Healthy(moduleName, http.StatusOK), nil
}

// Ready 确认本域配置与信任锚完整、自身运行权威可读；就绪不代表维护已
// 解除。本域即运行权威，经本地控制库读取（site-config本域读取自身权威），
// 控制库、active schema 或公告 journal 不可用时如实返回
// DEPENDENCY_UNAVAILABLE/INTEGRITY_ERROR（503/422），不以未知状态放行。
func Ready(ctx context.Context, app *Application) (_ httpservice.ServiceReadiness, caught error) {
	defer try.Return(&caught)
	health := try.Value(Health(ctx, app))
	view := try.Value(httpservice.ReadRuntime(ctx, app.runtime, app.openedEpoch))
	activeEpoch := string(app.openedEpoch)
	if activeEpoch == "" {
		activeEpoch = string(view.DataEpoch)
	}
	try.RejectIf(app.active == nil, platform.CodeDependencyUnavailable, true, "active业务库未装配")
	initialized := try.Value(app.active.ValidateActiveReady(ctx, platform.Identifier(activeEpoch)))
	readiness := health.Readiness(view, nil, initialized)
	if initialized {
		readiness.ActiveDataEpoch = &activeEpoch
	}
	if detailed, ok := app.runtime.(interface {
		ReadRuntimeStateDetails(context.Context) (gen.RuntimeState, error)
	}); ok {
		state := try.Value(detailed.ReadRuntimeStateDetails(ctx))
		readiness.RuntimeRevision = int64(state.Revision)
	}
	return readiness, nil
}

func (a *Application) homeRecoveryOperation(ctx context.Context) (platform.OperationContext, time.Time) {
	deadline := time.Now().UTC().Add(30 * time.Second)
	if existing, ok := ctx.Deadline(); ok && existing.Before(deadline) {
		deadline = existing
	}
	id := platform.NewIdentifier()
	stamp := platform.Timestamp(deadline.UTC().Format(time.RFC3339Nano))
	return platform.OperationContext{RequestID: id, OperationID: id, RootOperationID: id, CallerService: moduleName, DataEpoch: a.openedEpoch, Deadline: stamp,
		Actor: platform.AuthContext{Kind: "service", SubjectID: moduleName, SiteID: "system", Grants: []string{}, ExpiresAt: stamp}}, deadline
}
