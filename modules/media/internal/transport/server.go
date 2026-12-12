// Package transport 实现 media 域的 HTTP 生命周期、匿名健康/就绪和
// 优雅关闭。业务路由待对应工作包实现后接入。
package transport

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"nice-wiki/libs/platform"
	api "nice-wiki/libs/platform/apivalidate"
	"nice-wiki/libs/platform/httpservice"
	"nice-wiki/libs/platform/privatehttp"
	"nice-wiki/libs/platform/problem"
	"nice-wiki/libs/platform/try"
	media "nice-wiki/modules/media/internal"
	"nice-wiki/modules/media/internal/gen"
)

const (
	moduleName = "media"
)

const (
	stateReady int32 = iota
	stateDraining
	stateClosed
)

// Application 是 media 装配完成后的内部容器，不作为HTTP DTO序列化。
type Application struct {
	config              platform.ServiceConfig
	runtime             platform.SiteConfigClient
	activeDataEpoch     platform.Identifier
	journalRecovered    bool
	restoreControlReady bool
	state               atomic.Int32
	serveStarted        atomic.Bool
	shutdownOnce        sync.Once
	shutdownErr         error
	backgroundTasks     []platform.BackgroundTask
	drainOnce           sync.Once
	drainErr            error
	httpServer          *http.Server
}

// NewApplication 只绑定真实已实现handler；缺任一OpenAPI处理器则失败关闭。
func NewApplication(config platform.ServiceConfig, anchors platform.TrustAnchors, runtimeAuthority platform.SiteConfigClient, activeDataEpoch platform.Identifier,
	authorize func(context.Context, platform.OperationContext, string, string) error) (_ *Application, caught error) {
	defer try.Return(&caught)
	application := &Application{config: config, runtime: runtimeAuthority, activeDataEpoch: activeDataEpoch, journalRecovered: media.LocalStorageRecovered(activeDataEpoch), restoreControlReady: true}
	spec, err := gen.GetSwagger()
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "媒体HTTP规格不可读")
	handler := try.Value(api.NewServiceHandler(spec, platform.ServiceBoundaryConfig{Self: moduleName, Anchors: anchors, Runtime: runtimeAuthority.ReadRuntimeState, OpenedDataEpoch: activeDataEpoch,
		AllowedCallers:        map[string][]string{"listAssetGroups": {"portal"}, "createAssetGroup": {"portal"}, "deleteAssetGroup": {"portal"}, "setAssetGroup": {"portal"}, "beginUpload": {"portal"}, "readUpload": {"portal"}, "abortUpload": {"portal"}, "putUploadChunk": {"portal"}, "completeUpload": {"portal"}, "attachImageVariants": {"portal"}, "readAsset": {"portal", "content", "site-config", "public-site", "localization", "knowledge", "model-gateway"}, "readAssetBytes": {"portal", "knowledge", "model-gateway"}, "headAssetBytes": {"portal", "knowledge", "model-gateway"}, "buildDeliveryManifest": {"public-site", "content", "portal"}, "acquireResourceReferences": {"content", "site-config"}, "confirmResourceReferences": {"content", "site-config"}, "releaseResourceReferences": {"content", "site-config"}, "readAssetReferences": {"portal"}, "listAssets": {"portal"}, "listUnusedAssets": {"portal"}, "listCleanupPlans": {"portal"}, "proposeManualCleanup": {"portal"}, "confirmManualCleanup": {"portal"}, "cancelManualCleanup": {"portal"}, "readJobRecovery": {"jobs"}},
		ServiceActorCallers:   map[string][]string{"readJobRecovery": {"jobs"}, "buildDeliveryManifest": {"public-site", "content"}, "readAsset": {"content", "site-config", "public-site", "localization", "knowledge", "model-gateway"}, "acquireResourceReferences": {"content", "site-config"}, "confirmResourceReferences": {"content", "site-config"}, "releaseResourceReferences": {"content", "site-config"}},
		MaintenanceOperations: map[string]bool{"putUploadChunk": true, "beginUpload": true, "completeUpload": true, "attachImageVariants": true, "acquireResourceReferences": true, "confirmResourceReferences": true, "releaseResourceReferences": true, "proposeManualCleanup": true, "confirmManualCleanup": true, "cancelManualCleanup": true, "readJobRecovery": true}, OperationBodyLimits: map[string]int64{"putUploadChunk": 8 << 20}, Authorize: authorize}, application.serviceHandlers()))
	application.httpServer = &http.Server{Addr: config.Listen, Handler: handler, ReadHeaderTimeout: 5 * time.Second, MaxHeaderBytes: 64 << 10}
	return application, nil
}

func (a *Application) serviceHandlers() map[string]http.Handler {
	ok := func(run api.Operation) http.Handler { return respond(run, false) }
	private := func(run api.Operation) http.Handler { return respond(run, true) }
	const groupError = "资源分组路径与正文不一致"
	const recoveryError = "恢复路径与原任务不一致"
	return map[string]http.Handler{
		"health":           ok(func(r *http.Request, _ platform.OperationContext) (any, error) { return Health(r.Context(), a) }),
		"ready":            ok(func(r *http.Request, _ platform.OperationContext) (any, error) { return Ready(r.Context(), a) }),
		"listAssetGroups":  private(api.Read(media.ListAssetGroups, nil)),
		"createAssetGroup": private(api.Body(media.CreateAssetGroup, "分组名称不可读", nil)),
		"deleteAssetGroup": private(api.Read(media.DeleteAssetGroup, func(r *http.Request) media.DeleteAssetGroupInput {
			return media.DeleteAssetGroupInput{GroupID: r.PathValue("groupId")}
		})),
		"setAssetGroup": private(api.Body(media.SetAssetGroup, groupError, api.MatchPath("assetId", groupError, func(i *media.SetAssetGroupInput) string { return i.AssetID }))),
		"beginUpload":   ok(api.Body(media.BeginUpload, "上传声明无法转换", nil)),
		"readUpload": ok(api.Read(media.ReadUpload, func(r *http.Request) media.ReadUploadInput {
			return media.ReadUploadInput{UploadId: r.PathValue("uploadId")}
		})),
		"abortUpload": ok(api.Read(media.AbortUpload, func(r *http.Request) media.AbortUploadInput {
			return media.AbortUploadInput{UploadId: r.PathValue("uploadId")}
		})),
		"putUploadChunk": http.HandlerFunc(serveUploadChunk),
		"completeUpload": ok(api.Body(media.CompleteUpload, "完成上传参数无法转换", func(r *http.Request, i *media.CompleteUploadInput) error {
			i.UploadId = r.PathValue("uploadId")
			return nil
		})),
		"attachImageVariants": ok(api.Body(media.AttachImageVariants, "变体参数无法转换", func(r *http.Request, i *media.AttachImageVariantsInput) error {
			i.AssetId = r.PathValue("assetId")
			return nil
		})),
		"readAssetBytes": assetBytes(false),
		"headAssetBytes": assetBytes(true),
		"buildDeliveryManifest": ok(func(r *http.Request, op platform.OperationContext) (any, error) {
			var input media.BuildDeliveryManifestInput
			if json.NewDecoder(r.Body).Decode(&input) != nil {
				return nil, platform.NewError(platform.CodeValidation, false, "交付清单请求无法转换")
			}
			return media.BuildDeliveryManifest(r, op, input)
		}),
		"acquireResourceReferences": private(api.Body(media.AcquireResourceReferences, "引用预留参数无法转换", nil)),
		"confirmResourceReferences": private(api.Body(media.ConfirmResourceReferences, "确认引用参数无法转换", nil)),
		"releaseResourceReferences": private(api.Body(media.ReleaseResourceReferences, "释放引用参数无法转换", nil)),
		"listAssets":                private(api.Read(media.ListAssets, assetPage)),
		"listUnusedAssets":          private(api.Read(media.ListUnusedAssets, assetPage)),
		"readAssetReferences": private(api.Read(media.ReadAssetReferences, func(r *http.Request) media.ReadAssetReferencesInput {
			return media.ReadAssetReferencesInput{AssetId: r.PathValue("assetId")}
		})),
		"readJobRecovery":      private(api.Body(media.ReadJobRecovery, recoveryError, api.MatchPath("jobId", recoveryError, func(i *media.ReadJobRecoveryInput) string { return i.JobID }))),
		"listCleanupPlans":     private(api.Read(media.ListCleanupPlans, nil)),
		"proposeManualCleanup": private(api.Body(media.ProposeManualCleanup, "人工清理选择无法转换", nil)),
		"confirmManualCleanup": private(api.Body(media.ConfirmManualCleanup, "人工确认材料无法转换", func(r *http.Request, i *media.ConfirmManualCleanupInput) error {
			i.PlanId = r.PathValue("planId")
			return nil
		})),
		"cancelManualCleanup": private(api.Read(media.CancelManualCleanup, func(r *http.Request) media.CancelManualCleanupInput {
			return media.CancelManualCleanupInput{PlanId: r.PathValue("planId")}
		})),
		"readAsset": private(func(r *http.Request, op platform.OperationContext) (any, error) {
			input := media.ReadAssetInput{AssetId: r.PathValue("assetId")}
			if text := r.URL.Query().Get("version"); text != "" {
				value, err := strconv.Atoi(text)
				if err != nil {
					return nil, platform.NewError(platform.CodeValidation, false, "资源版本无法转换")
				}
				input.Version = &value
			}
			return media.ReadAsset(r.Context(), op, input)
		}),
	}
}

func respond(run api.Operation, noStore bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		op, _ := platform.OperationContextFrom(r.Context())
		result, err := run(r, op)
		if err != nil {
			writeRequestProblem(w, r, err)
			return
		}
		if noStore {
			w.Header().Set("Cache-Control", "no-store")
		}
		api.WriteJSON(w, http.StatusOK, result)
	}
}

func assetPage(r *http.Request) media.ListAssetsInput {
	q := r.URL.Query()
	input := media.ListAssetsInput{Page: media.AssetPageRequest{Limit: 20, Cursor: q.Get("cursor")}}
	if raw := q.Get("limit"); raw != "" {
		value, _ := strconv.ParseInt(raw, 0, 64)
		input.Page.Limit = int(value)
	}
	if raw := q.Get("kind"); raw != "" {
		kind := gen.AssetKind(raw)
		input.Kind = &kind
	}
	if q.Has("groupId") {
		group := q.Get("groupId")
		input.GroupID = &group
	}
	return input
}

func assetBytes(head bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		op, _ := platform.OperationContextFrom(r.Context())
		if err := media.ServeAssetBytes(w, r, op, r.PathValue("assetId"), head); err != nil {
			writeRequestProblem(w, r, err)
		}
	}
}

func serveUploadChunk(w http.ResponseWriter, r *http.Request) {
	if r.ContentLength < 1 || r.ContentLength > 8<<20 {
		writeRequestProblem(w, r, platform.NewError(platform.CodeValidation, false, "分块必须有1至8MiB的明确Content-Length"))
		return
	}
	offset, err := strconv.Atoi(r.Header.Get("X-Upload-Offset"))
	if err != nil {
		writeRequestProblem(w, r, platform.NewError(platform.CodeValidation, false, "上传offset无法转换"))
		return
	}
	revision, err := strconv.Atoi(r.Header.Get("If-Match"))
	if err != nil {
		writeRequestProblem(w, r, platform.NewError(platform.CodeValidation, false, "上传revision无法转换"))
		return
	}
	op, _ := platform.OperationContextFrom(r.Context())
	result, err := media.PutUploadChunk(r.Context(), op, media.PutUploadChunkInput{UploadId: r.PathValue("uploadId"), ExpectedRevision: revision,
		Chunk: media.BinaryChunk{Offset: offset, Length: int(r.ContentLength), SHA256: r.Header.Get("X-Chunk-SHA256"), Reader: r.Body}})
	if err != nil {
		writeRequestProblem(w, r, err)
		return
	}
	api.WriteJSON(w, http.StatusOK, result)
}

func writeRequestProblem(w http.ResponseWriter, r *http.Request, err error) {
	op, _ := platform.OperationContextFrom(r.Context())
	_ = problem.WriteProblem(w, problem.FromError(err, op.RequestID))
}

// Serve 与 Shutdown 实现平台服务生命周期接口。
func (a *Application) Serve(ctx context.Context) error    { return Serve(ctx, a) }
func (a *Application) Shutdown(ctx context.Context) error { return Shutdown(ctx, a) }

// Serve 启动本域 HTTP server；平台进程模板负责在信号或恢复切换时调用
// Shutdown，重复启动不打开第二个监听器。
func Serve(ctx context.Context, app *Application) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(app == nil || app.httpServer == nil || ctx == nil, platform.CodeValidation, false, "HTTP应用句柄不完整")
	try.Check(ctx.Err())
	try.RejectIf(app.state.Load() != stateReady, platform.CodeConflict, false, "Application已不在可启动状态")
	try.RejectIf(!app.serveStarted.CompareAndSwap(false, true), platform.CodeConflict, false, "同Application重复启动Serve")
	err := privatehttp.ListenAndServe(app.httpServer)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	try.RejectIf(err != nil, platform.CodeInternal, false, "HTTP服务不可恢复错误")
	return nil
}

// Shutdown由平台在背景任务退出后调用；先复用Drain结果，再关闭私有库。
func Shutdown(ctx context.Context, app *Application) error {
	if app == nil || app.httpServer == nil || ctx == nil {
		return platform.NewError(platform.CodeValidation, false, "HTTP应用句柄不完整")
	}
	app.shutdownOnce.Do(func() {
		if err := app.Drain(ctx); err != nil {
			app.shutdownErr = err
			return
		}
		if err := media.CloseLocalBlobStore(); err != nil {
			app.shutdownErr = err
			return
		}
		app.state.Store(stateClosed)
	})
	return app.shutdownErr
}

// Health 仅读本进程状态，不查询远程依赖、模型或本域业务存储。
func Health(ctx context.Context, app *Application) (httpservice.HealthStatus, error) {
	if app == nil || app.httpServer == nil || app.state.Load() == stateClosed {
		return httpservice.HealthStatus{}, platform.NewError(platform.CodeDependencyUnavailable, true, "进程不可用")
	}
	return httpservice.Healthy(moduleName, http.StatusOK), nil
}

// Ready 确认运行权威与控制区安全状态；本工作包未接入业务journal时，
// 明确返回 DEPENDENCY_UNAVAILABLE，不以空状态冒充就绪。
func Ready(ctx context.Context, app *Application) (_ httpservice.ServiceReadiness, caught error) {
	defer try.Return(&caught)
	try.RejectIf(app == nil || app.httpServer == nil || app.state.Load() != stateReady, platform.CodeDependencyUnavailable, true, "服务尚未处于就绪生命周期")
	health := try.Value(Health(ctx, app))
	try.RejectIf(!app.restoreControlReady || !app.journalRecovered, platform.CodeDependencyUnavailable, true, "本域控制区或业务journal尚未恢复")
	view := try.Value(httpservice.ReadRuntime(ctx, app.runtime, app.activeDataEpoch))
	return health.Readiness(view, httpservice.ActiveEpoch(app.activeDataEpoch), false), nil
}

// InstallBackgroundTasks只由成功完成完整应用构造的启动链调用，不在此运行任务。
func (a *Application) InstallBackgroundTasks(tasks []platform.BackgroundTask) {
	a.backgroundTasks = append([]platform.BackgroundTask(nil), tasks...)
}

// BackgroundTasks供统一进程模板启动/取消与等待；返回独立切片避免运行期改注册表。
func (a *Application) BackgroundTasks() []platform.BackgroundTask {
	return append([]platform.BackgroundTask(nil), a.backgroundTasks...)
}

// Drain仅排空HTTP，不关闭后台还可能写入的私有库；关闭顺序由平台保证。
func (a *Application) Drain(ctx context.Context) error {
	a.drainOnce.Do(func() {
		a.state.CompareAndSwap(stateReady, stateDraining)
		if err := a.httpServer.Shutdown(ctx); err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				a.drainErr = platform.NewError(platform.CodeDeadlineExceeded, true, "资源入口未在关闭期限内排空")
			} else {
				a.drainErr = platform.NewError(platform.CodeInternal, false, "停止资源HTTP入口失败")
			}
		}
	})
	return a.drainErr
}
