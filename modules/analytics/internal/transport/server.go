// Package transport 装配 analytics 服务的 HTTP 路由、探针和资源释放流程。
package transport

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/apivalidate"
	"nice-wiki/libs/platform/httpservice"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/problem"
	"nice-wiki/libs/platform/try"
	analytics "nice-wiki/modules/analytics/internal"
	"nice-wiki/modules/analytics/internal/gen"
)

const moduleName = "analytics"

// Application 是本域装配完成后的内部容器；不作为HTTP DTO序列化。
type Application struct {
	config  platform.ServiceConfig
	anchors platform.TrustAnchors
	runtime platform.SiteConfigClient

	host             *httpservice.Host
	backgroundCancel context.CancelFunc
	backgroundDone   chan struct{}
	storage          *analytics.Runtime
	journalRecovered bool
}

// NewApplication 在平台入口一次绑定统计服务的所有路由。
func NewApplication(config platform.ServiceConfig, anchors platform.TrustAnchors, runtime platform.SiteConfigClient, storage *analytics.Runtime, identity *gen.IdentityClient) (_ *Application, caught error) {
	defer try.Return(&caught)
	application := &Application{config: config, anchors: anchors, runtime: runtime, storage: storage, journalRecovered: storage != nil}
	spec, err := gen.GetSwagger()
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "统计接口规格不可读")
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
	protected := try.Value(apivalidate.NewServiceHandler(spec, platform.ServiceBoundaryConfig{Self: moduleName, Anchors: anchors, Runtime: lifecycle.CachedRuntime(runtime), OpenedDataEpoch: storage.Epoch, AllowedCallers: callers, ServiceActorCallers: services, MaintenanceOperations: maintenance, OperationBodyLimits: map[string]int64{"ingestBeacon": 2048, "ingestTrustedBeacon": 4096}, Authorize: apivalidate.NewIdentityAuthorizer(identity)}, handlers))
	application.host = httpservice.NewHost(config.Listen, protected)
	return application, nil
}

// Serve 实现 platform.Application，供统一进程模板调用。
func (a *Application) Serve(ctx context.Context) error {
	return Serve(ctx, a)
}

// Shutdown 排空在途请求和后台统计，再提交余下的访问记录并关闭存储。
func (a *Application) Shutdown(ctx context.Context) error {
	return Shutdown(ctx, a)
}

// Serve 运行独立HTTP服务；ctx取消时触发同一条优雅关闭路径。
func Serve(ctx context.Context, app *Application) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(app == nil || app.host == nil, platform.CodeInternal, false, "应用未完成装配")
	return app.host.ListenUntil(ctx, func() {
		background, cancel := context.WithCancel(ctx)
		app.backgroundCancel = cancel
		app.backgroundDone = make(chan struct{})
		go func() { defer close(app.backgroundDone); _ = analytics.RunPageBackground(background, app.storage) }()
	}, app.Shutdown)
}

// Shutdown 排空在途请求和后台统计，再提交余下的访问记录并关闭存储。
func Shutdown(ctx context.Context, app *Application) error {
	if app == nil || app.host == nil {
		return platform.NewError(platform.CodeInternal, false, "应用未完成装配")
	}
	return app.host.Stop(ctx, func() error {
		if app.backgroundCancel != nil {
			app.backgroundCancel()
			select {
			case <-app.backgroundDone:
			case <-ctx.Done():
				return platform.NewError(platform.CodeDeadlineExceeded, true, "后台任务未能在期限内停止")
			}
		}
		if err := analytics.DrainBeacons(ctx, app.storage); err != nil {
			return err
		}
		if app.storage != nil {
			return app.storage.Close()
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

// Ready 检查运行状态和统计存储的日志恢复结果。
func Ready(ctx context.Context, app *Application) (_ httpservice.ServiceReadiness, caught error) {
	defer try.Return(&caught)
	try.RejectIf(app == nil || app.host.Closed(), platform.CodeDependencyUnavailable, true, "进程已关闭")
	health := try.Value(Health(ctx, app))
	view := try.Value(lifecycle.ReadRuntime(ctx, app.runtime))
	try.RejectIf(!app.journalRecovered, platform.CodeDependencyUnavailable, true, "analytics本域存储与journal尚未实现")
	ready := health.Readiness(view, nil, false)
	ready.PublicRequestsAllowed = false
	return ready, nil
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
func (s *server) createExport(r *http.Request, op platform.OperationContext, audits bool) (_ any, caught error) {
	defer try.Return(&caught)
	var body struct {
		Kind string `json:"kind"`
		From string `json:"from"`
		To   string `json:"to"`
	}
	try.RejectIf(json.NewDecoder(r.Body).Decode(&body) != nil, platform.CodeValidation, false, "导出条件不可读")
	try.RejectIf((body.Kind == "audits") != audits, platform.CodeForbidden, false, "导出类型与当前权限路由不同")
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
