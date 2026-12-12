// Package transport 实现 analytics 域的HTTP生命周期、匿名健康/就绪和
// 未实现业务能力的失败关闭路由。
package transport

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/apivalidate"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/privatehttp"
	"nice-wiki/libs/platform/problem"
	analytics "nice-wiki/modules/analytics/internal"
	"nice-wiki/modules/analytics/internal/gen"
)

const (
	moduleName    = "analytics"
	moduleVersion = "1"
)

const (
	stateReady int32 = iota
	stateDraining
	stateClosed
)

// Application 是本域装配完成后的内部容器；不作为HTTP DTO序列化。
type Application struct {
	config       platform.ServiceConfig
	anchors      platform.TrustAnchors
	runtime      platform.SiteConfigClient
	serveStarted atomic.Bool
	state        atomic.Int32
	shutdownOnce sync.Once
	shutdownErr  error
	httpServer   *http.Server

	// 业务存储、journal、worker及恢复回执待后续工作包接入。
	backgroundCancel context.CancelFunc
	backgroundDone   chan struct{}
	storage          *analytics.Runtime
	journalRecovered bool
}

// NewApplication 在平台入口一次绑定统计服务的所有路由。
func NewApplication(config platform.ServiceConfig, anchors platform.TrustAnchors, runtime platform.SiteConfigClient, storage *analytics.Runtime, identity *gen.IdentityClient) (*Application, error) {
	application := &Application{config: config, anchors: anchors, runtime: runtime, storage: storage, journalRecovered: storage != nil}
	spec, err := gen.GetSwagger()
	if err != nil {
		return nil, platform.NewError(platform.CodeIntegrityError, false, "统计接口规格不可读")
	}
	s := &server{app: application}
	handlers := map[string]http.Handler{
		"health":                   http.HandlerFunc(s.Health),
		"ready":                    http.HandlerFunc(s.Ready),
		"queryAudits":              s.json(s.QueryAudits),
		"appendAudit":              s.json(s.AppendAudit),
		"readAudit":                s.json(s.ReadAudit),
		"ingestBeacon":             http.HandlerFunc(writeUnavailable),
		"recordCrawlerAccess":      s.json(s.RecordCrawlerAccess),
		"ingestTrustedBeacon":      http.HandlerFunc(s.IngestTrustedBeacon),
		"readJobRecovery":          s.json(s.ReadJobRecovery),
		"queryContentGaps":         s.json(s.QueryContentGaps),
		"queryPageStatistics":      s.json(s.QueryPageStatistics),
		"queryUsageStatistics":     s.json(s.QueryUsageStatistics),
		"createExport":             s.json(s.CreateExport),
		"createAuditExport":        s.json(s.CreateAuditExport),
		"downloadStatisticsExport": http.HandlerFunc(s.DownloadStatisticsExport),
		"downloadAuditExport":      http.HandlerFunc(s.DownloadAuditExport),
		"reconcileUsage":           http.HandlerFunc(writeUnavailable),
		"listVisitors":             s.json(s.ListVisitors),
	}
	callers := map[string][]string{}
	services := map[string][]string{}
	maintenance := map[string]bool{}
	for _, path := range spec.Paths.Map() {
		for _, operation := range path.Operations() {
			id := strings.ToLower(operation.OperationID[:1]) + operation.OperationID[1:]
			if id == "health" || id == "ready" {
				continue
			}
			callers[id] = []string{"portal"}
			handler := handlers[id]
			if handler == nil {
				continue
			}
			// 旧绑定器额外拒绝重复单值请求头和无效的 RFC3339 时间。
			handlers[id] = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				for _, param := range operation.Parameters {
					p := param.Value
					if p.In == "header" && len(r.Header.Values(p.Name)) > 1 {
						http.Error(w, "请求头不能重复", http.StatusBadRequest)
						return
					}
					if p.In == "query" && p.Schema.Value.Format == "date-time" && r.URL.Query().Has(p.Name) {
						if _, err := time.Parse(time.RFC3339, r.URL.Query().Get(p.Name)); err != nil {
							http.Error(w, "时间格式不正确", http.StatusBadRequest)
							return
						}
					}
				}
				handler.ServeHTTP(w, r)
			})
		}
	}
	callers["ingestTrustedBeacon"] = []string{"portal"}
	services["ingestTrustedBeacon"] = callers["ingestTrustedBeacon"]
	callers["readJobRecovery"] = []string{"jobs"}
	services["readJobRecovery"] = callers["readJobRecovery"]
	maintenance["readJobRecovery"] = true
	callers["recordCrawlerAccess"] = []string{"public-site"}
	services["recordCrawlerAccess"] = callers["recordCrawlerAccess"]
	callers["appendAudit"] = []string{"identity", "site-config", "jobs", "content", "media", "public-site", "model-gateway", "knowledge", "qa", "localization", "memory", "traffic-guard", "analytics", "portal"}
	services["appendAudit"] = callers["appendAudit"]
	for _, id := range []string{"queryPageStatistics", "queryUsageStatistics", "queryAudits", "readAudit", "queryContentGaps", "downloadStatisticsExport", "downloadAuditExport"} {
		maintenance[id] = true
	}
	protected, err := apivalidate.NewServiceHandler(spec, platform.ServiceBoundaryConfig{Self: moduleName, Anchors: anchors, Runtime: lifecycle.CachedRuntime(runtime), OpenedDataEpoch: storage.Epoch, AllowedCallers: callers, ServiceActorCallers: services, MaintenanceOperations: maintenance, OperationBodyLimits: map[string]int64{"ingestBeacon": 2048, "ingestTrustedBeacon": 4096}, Authorize: apivalidate.NewIdentityAuthorizer(identity)}, handlers)
	if err != nil {
		return nil, err
	}
	application.httpServer = &http.Server{Addr: config.Listen, Handler: protected, ReadHeaderTimeout: 5 * time.Second, MaxHeaderBytes: 64 << 10}
	return application, nil
}

// Serve 实现 platform.Application，供统一进程模板调用。
func (a *Application) Serve(ctx context.Context) error {
	return Serve(ctx, a)
}

// Shutdown 实现 platform.Application，供统一进程模板调用。
func (a *Application) Shutdown(ctx context.Context) error {
	return Shutdown(ctx, a)
}

// Serve 运行独立HTTP服务；ctx取消时触发同一条优雅关闭路径。
func Serve(ctx context.Context, app *Application) error {
	if app == nil || app.httpServer == nil {
		return platform.NewError(platform.CodeInternal, false, "应用未完成装配")
	}
	if !app.serveStarted.CompareAndSwap(false, true) {
		return platform.NewError(platform.CodeConflict, false, "同Application重复启动Serve")
	}
	background, cancelBackground := context.WithCancel(ctx)
	app.backgroundCancel = cancelBackground
	app.backgroundDone = make(chan struct{})
	go func() { defer close(app.backgroundDone); _ = analytics.RunPageBackground(background, app.storage) }()
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = Shutdown(shutdownCtx, app)
	}()
	err := privatehttp.ListenAndServe(app.httpServer)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	if err != nil {
		return platform.NewError(platform.CodeInternal, false, "HTTP服务不可恢复错误")
	}
	return nil
}

// Shutdown 拒绝新请求并等待HTTP在途响应到安全点；sync.Once保证重复调用
// 返回同一次结果。本工作包没有业务DB或journal，相关资源由后续接入。
func Shutdown(ctx context.Context, app *Application) error {
	if app == nil || app.httpServer == nil {
		return platform.NewError(platform.CodeInternal, false, "应用未完成装配")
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
		if app.backgroundCancel != nil {
			app.backgroundCancel()
			select {
			case <-app.backgroundDone:
			case <-ctx.Done():
				app.shutdownErr = platform.NewError(platform.CodeDeadlineExceeded, true, "后台任务未能在期限内停止")
				return
			}
		}
		if err := analytics.DrainBeacons(ctx, app.storage); err != nil {
			app.shutdownErr = err
			return
		}
		if app.storage != nil {
			if err := app.storage.Close(); err != nil {
				app.shutdownErr = err
				return
			}
		}
		app.state.Store(stateClosed)
	})
	return app.shutdownErr
}

// Health 仅读本进程生命周期，不查询远程依赖、模型或业务数据库。
func Health(ctx context.Context, app *Application) (gen.HealthStatus, error) {
	if app == nil || app.httpServer == nil || app.state.Load() == stateClosed {
		return gen.HealthStatus{}, platform.NewError(platform.CodeDependencyUnavailable, true, "进程已关闭或服务循环不可用")
	}
	return gen.HealthStatus{
		Module:       moduleName,
		Version:      moduleVersion,
		Status:       http.StatusOK,
		Capabilities: []string{},
	}, nil
}

// Ready 只在运行权威可读且本域journal已恢复时就绪；当前工作包没有
// 完整快照/journal恢复，因此按合同返回DEPENDENCY_UNAVAILABLE。
func Ready(ctx context.Context, app *Application) (gen.ServiceReadiness, error) {
	if app == nil || app.state.Load() == stateClosed {
		return gen.ServiceReadiness{}, platform.NewError(platform.CodeDependencyUnavailable, true, "进程已关闭")
	}
	health, err := Health(ctx, app)
	if err != nil {
		return gen.ServiceReadiness{}, err
	}
	view, err := lifecycle.ReadRuntime(ctx, app.runtime)
	if err != nil {
		return gen.ServiceReadiness{}, err
	}
	if !app.journalRecovered {
		return gen.ServiceReadiness{}, platform.NewError(platform.CodeDependencyUnavailable, true, "analytics本域存储与journal尚未实现")
	}
	return gen.ServiceReadiness{
		Health:                health,
		ActiveDataEpoch:       nil,
		RuntimeRevision:       0,
		Maintenance:           view.Maintenance,
		PublicRequestsAllowed: false,
		Initialized:           false,
		JournalRecovered:      app.journalRecovered,
		SafePoint:             true,
	}, nil
}

type server struct {
	app *Application
}

func (s *server) Health(w http.ResponseWriter, r *http.Request) {
	status, err := Health(r.Context(), s.app)
	if err != nil {
		writeProblem(w, r, err)
		return
	}
	apivalidate.WriteJSON(w, http.StatusOK, status)
}

func (s *server) Ready(w http.ResponseWriter, r *http.Request) {
	readiness, err := Ready(r.Context(), s.app)
	if err != nil {
		writeProblem(w, r, err)
		return
	}
	apivalidate.WriteJSON(w, http.StatusOK, readiness)
}

// json 只处理已通过公共鉴权与 OpenAPI 校验的统计业务。
func (s *server) json(run func(*http.Request, platform.OperationContext) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		op, ok := platform.OperationContextFrom(r.Context())
		if !ok {
			writeProblem(w, r, platform.NewError(platform.CodeUnauthenticated, false, "缺少可信上下文"))
			return
		}
		result, err := run(r.WithContext(analytics.WithRuntime(r.Context(), s.app.storage)), op)
		if err != nil {
			writeProblem(w, r, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		apivalidate.WriteJSON(w, http.StatusOK, result)
	}
}

func (s *server) QueryAudits(r *http.Request, op platform.OperationContext) (any, error) {
	limit := int64(20)
	if value := r.URL.Query().Get("limit"); value != "" {
		limit, _ = strconv.ParseInt(value, 10, 64)
	}
	return analytics.QueryAudits(r.Context(), op, analytics.QueryAuditsInput{Cursor: r.URL.Query().Get("cursor"), Limit: limit, Action: r.URL.Query().Get("action"), From: r.URL.Query().Get("from"), To: r.URL.Query().Get("to"), Actor: op.Actor, DataEpoch: op.DataEpoch})
}

func (s *server) AppendAudit(r *http.Request, op platform.OperationContext) (any, error) {
	var body struct {
		AuditID           string  `json:"auditId"`
		ActorID           *string `json:"actorId"`
		Action            string  `json:"action"`
		ResourceID        string  `json:"resourceId"`
		ResultCode        string  `json:"resultCode"`
		Metadata          string  `json:"metadata"`
		ActorKind         *string `json:"actorKind"`
		OccurredAt        *string `json:"occurredAt"`
		SourceOperationID *string `json:"sourceOperationId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return nil, platform.NewError(platform.CodeValidation, false, "审计正文不可读")
	}
	actor := op.Actor.SubjectID
	if body.ActorID != nil {
		actor = *body.ActorID
	}
	return analytics.AppendAudit(r.Context(), op, analytics.AppendAuditInput{AuditID: body.AuditID, ActorID: actor, Action: body.Action, ResourceID: body.ResourceID, ResultCode: body.ResultCode, Metadata: body.Metadata, ActorKind: body.ActorKind, OccurredAt: body.OccurredAt, SourceOperationID: body.SourceOperationID, DataEpoch: op.DataEpoch})
}

func (s *server) ReadAudit(r *http.Request, op platform.OperationContext) (any, error) {
	return analytics.ReadAudit(r.Context(), op, analytics.ReadAuditInput{AuditID: r.PathValue("auditId"), Actor: op.Actor, DataEpoch: op.DataEpoch})
}

func (s *server) RecordCrawlerAccess(r *http.Request, op platform.OperationContext) (any, error) {
	var input analytics.RecordCrawlerAccessInput
	if json.NewDecoder(r.Body).Decode(&input) != nil {
		return nil, platform.NewError(platform.CodeValidation, false, "爬虫计数正文不可读")
	}
	input.DataEpoch = op.DataEpoch
	return analytics.RecordCrawlerAccess(r.Context(), op, input)
}

// IngestTrustedBeacon的全部正文由portal服务签名；本域不读取代理链或原始UA头。
func (s *server) IngestTrustedBeacon(w http.ResponseWriter, r *http.Request) {
	op, ok := platform.OperationContextFrom(r.Context())
	if !ok {
		writeProblem(w, r, platform.NewError(platform.CodeUnauthenticated, false, "缺少可信上下文"))
		return
	}
	var input analytics.IngestBeaconInput
	if json.NewDecoder(r.Body).Decode(&input) != nil {
		writeProblem(w, r, platform.NewError(platform.CodeValidation, false, "可信访问正文不可读"))
		return
	}
	if _, err := analytics.IngestBeacon(analytics.WithRuntime(r.Context(), s.app.storage), op, input); err != nil {
		writeProblem(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// ReadJobRecovery 只供 jobs 读取原聚合任务的恢复证明。
func (s *server) ReadJobRecovery(r *http.Request, op platform.OperationContext) (any, error) {
	var input analytics.ReadJobRecoveryInput
	if json.NewDecoder(r.Body).Decode(&input) != nil || input.JobID != r.PathValue("jobId") {
		return nil, platform.NewError(platform.CodeValidation, false, "恢复路径与原任务不一致")
	}
	return analytics.ReadJobRecovery(r.Context(), op, input)
}

func (s *server) QueryContentGaps(r *http.Request, op platform.OperationContext) (any, error) {
	q := r.URL.Query()
	return analytics.QueryContentGaps(r.Context(), op, analytics.QueryContentGapsInput{From: q.Get("from"), To: q.Get("to"), Actor: op.Actor, DataEpoch: op.DataEpoch})
}

func (s *server) QueryPageStatistics(r *http.Request, op platform.OperationContext) (any, error) {
	q := r.URL.Query()
	return analytics.QueryPageStatistics(r.Context(), op, analytics.QueryPageStatisticsInput{From: q.Get("from"), To: q.Get("to"), Locale: q.Get("locale"), DocumentID: q.Get("documentId"), Granularity: q.Get("granularity"), Actor: op.Actor, DataEpoch: op.DataEpoch})
}

func (s *server) QueryUsageStatistics(r *http.Request, op platform.OperationContext) (any, error) {
	q := r.URL.Query()
	return analytics.QueryUsageStatistics(r.Context(), op, analytics.QueryUsageStatisticsInput{From: q.Get("from"), To: q.Get("to"), CostClass: q.Get("costClass"), Actor: op.Actor, DataEpoch: op.DataEpoch})
}

func (s *server) CreateExport(r *http.Request, op platform.OperationContext) (any, error) {
	return s.createExport(r, op, false)
}
func (s *server) CreateAuditExport(r *http.Request, op platform.OperationContext) (any, error) {
	return s.createExport(r, op, true)
}
func (s *server) createExport(r *http.Request, op platform.OperationContext, audits bool) (any, error) {
	var body struct {
		Kind string `json:"kind"`
		From string `json:"from"`
		To   string `json:"to"`
	}
	if json.NewDecoder(r.Body).Decode(&body) != nil {
		return nil, platform.NewError(platform.CodeValidation, false, "导出条件不可读")
	}
	if (body.Kind == "audits") != audits {
		return nil, platform.NewError(platform.CodeForbidden, false, "导出类型与当前权限路由不同")
	}
	return analytics.CreateExport(r.Context(), op, analytics.CreateExportInput{Kind: body.Kind, From: body.From, To: body.To, Actor: op.Actor, DataEpoch: op.DataEpoch})
}
func (s *server) DownloadStatisticsExport(w http.ResponseWriter, r *http.Request) {
	s.downloadExport(w, r, r.PathValue("exportId"), false)
}
func (s *server) DownloadAuditExport(w http.ResponseWriter, r *http.Request) {
	s.downloadExport(w, r, r.PathValue("exportId"), true)
}
func (s *server) downloadExport(w http.ResponseWriter, r *http.Request, id string, audits bool) {
	op, ok := platform.OperationContextFrom(r.Context())
	if !ok {
		writeProblem(w, r, platform.NewError(platform.CodeUnauthenticated, false, "缺少可信上下文"))
		return
	}
	kind, err := analytics.ExportKind(r.Context(), s.app.storage, id)
	if err != nil {
		writeProblem(w, r, err)
		return
	}
	if (kind == "audits") != audits {
		writeProblem(w, r, platform.NewError(platform.CodeForbidden, false, "导出类型与当前权限路由不同"))
		return
	}
	file, ref, err := analytics.OpenExport(analytics.WithRuntime(r.Context(), s.app.storage), op, id, kind)
	if err != nil {
		writeProblem(w, r, err)
		return
	}
	defer file.Close()
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Length", strconv.FormatInt(ref.ByteSize, 10))
	w.Header().Set("Content-Disposition", `attachment; filename="analytics.csv"`)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.Copy(w, file)
}

func writeUnavailable(w http.ResponseWriter, r *http.Request) {
	writeProblem(w, r, platform.NewError(platform.CodeDependencyUnavailable, true, "analytics业务能力尚未实现"))
}

func writeProblem(w http.ResponseWriter, r *http.Request, err error) {
	requestID := platform.Identifier(r.Header.Get(platform.HeaderRequestID))
	if requestID == "" {
		requestID = platform.NewIdentifier()
	}
	_ = problem.WriteProblem(w, problem.FromError(err, requestID))
}

// ListVisitors 仅经当前stats.read授权的后台读取访客活动。
func (s *server) ListVisitors(r *http.Request, op platform.OperationContext) (any, error) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit == 0 {
		limit = 30
	}
	return analytics.ListVisitors(r.Context(), op, analytics.ListVisitorsInput{From: r.URL.Query().Get("from"), To: r.URL.Query().Get("to"), VisitorID: r.URL.Query().Get("visitorId"), Cursor: r.URL.Query().Get("cursor"), Limit: limit})
}
