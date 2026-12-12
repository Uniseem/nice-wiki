// Package apivalidate 在 HTTP 入口按本域生成代码内嵌的 OpenAPI 规格统一校验请求
// （ADR0005 kin-openapi；ADR0006 边界一次校验）。入口之后的函数信任已校验的输入。
package apivalidate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	legacyrouter "github.com/getkin/kin-openapi/routers/legacy"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/audit"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/maintenance"
	"nice-wiki/libs/platform/opctx"
	"nice-wiki/libs/platform/problem"
)

// maxIssues 限制一次返回的字段问题数量。
const maxIssues = 20

// NewIdentityAuthorizer 只适配版本化即时授权，不复制会话或权限权威。
func NewIdentityAuthorizer(client platform.AuthorizationClient) func(context.Context, platform.OperationContext, string, string) error {
	return func(ctx context.Context, op platform.OperationContext, permission, action string) error {
		raw, err := client.CheckAuthorization(platform.WithOperationContext(ctx, op), map[string]any{
			"subjectId": op.Actor.SubjectID, "sessionId": op.Actor.SessionID, "siteId": op.Actor.SiteID,
			"permission": permission, "action": action, "resourceId": nil, "expectedPermissionRevision": op.Actor.PermissionRevision,
		})
		if err != nil {
			return err
		}
		var result struct {
			Authorized *bool `json:"authorized"`
		}
		if json.Unmarshal(raw, &result) != nil || result.Authorized == nil {
			return platform.NewError(platform.CodeDependencyUnavailable, true, "用户授权响应不可读")
		}
		if !*result.Authorized {
			return platform.NewError(platform.CodeForbidden, false, "当前账户无此操作权限")
		}
		return nil
	}
}

// NewServiceHandler 装配完整版本化接口；不完整handler/调用方策略在启动时失败。
// 健康与就绪保持匿名，其余接口均先验服务身份，再一次校验请求schema。
func NewServiceHandler(spec *openapi3.T, config platform.ServiceBoundaryConfig, handlers map[string]http.Handler) (http.Handler, error) {
	if spec == nil || config.Self == "" || config.Runtime == nil || config.MaxBodyBytes < 0 {
		return nil, platform.NewError(platform.CodeValidation, false, "服务入口配置不完整")
	}
	// oapi-codegen 内嵌规格会把 operationId 改成首字母大写，这里统一还原为合同里的 lowerCamel。
	for _, item := range spec.Paths.Map() {
		for _, operation := range item.Operations() {
			if operation.OperationID != "" {
				operation.OperationID = strings.ToLower(operation.OperationID[:1]) + operation.OperationID[1:]
			}
		}
	}
	stripUnsupportedKeywords(spec)
	handlers = lowerKeys(handlers)
	config.AllowedCallers = lowerKeys(config.AllowedCallers)
	config.ServiceActorCallers = lowerKeys(config.ServiceActorCallers)
	config.MaintenanceOperations = lowerKeys(config.MaintenanceOperations)
	config.OperationBodyLimits = lowerKeys(config.OperationBodyLimits)
	if config.AdmitBusiness == nil {
		config.AdmitBusiness = lifecycle.SimpleAdmission(config.Runtime, config.OpenedDataEpoch)
	}
	rewrite := rewriteColonRoutes(spec)
	router, err := requestRouter(spec)
	if err != nil {
		return nil, err
	}

	// 尚未实现的接口不阻止服务启动：请求在身份校验前直接得到 DEPENDENCY_UNAVAILABLE。
	unbound := map[string]bool{}
	for _, item := range spec.Paths.Map() {
		for _, operation := range item.Operations() {
			id := operation.OperationID
			if id == "" {
				return nil, platform.NewError(platform.CodeIntegrityError, false, "接口缺少 operationId")
			}
			if handlers[id] == nil {
				unbound[id] = true
				if os.Getenv("NW_DEBUG") != "" {
					fmt.Fprintf(os.Stderr, "未绑定接口 %s\n", id)
				}
				continue
			}
			if id == "health" || id == "ready" {
				continue
			}
			if len(config.AllowedCallers[id]) == 0 {
				return nil, platform.NewError(platform.CodeIntegrityError, false, "接口缺少固定调用服务策略：%s", id)
			}
			permission, _ := operation.Extensions["x-permission"].(string)
			if permission != "anonymous" && permission != "service" && config.Authorize == nil {
				return nil, platform.NewError(platform.CodeDependencyUnavailable, false, "用户权威授权回调未装配")
			}
		}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		routed := rewrite(r)
		route, params, err := router.FindRoute(routed)
		if err != nil {
			if os.Getenv("NW_DEBUG") != "" {
				fmt.Fprintf(os.Stderr, "路由未命中 %s %s host=%s: %v\n", r.Method, r.URL.Path, r.Host, err)
			}
			_ = problem.WriteProblem(w, problem.FromError(platform.NewError(platform.CodeNotFound, false, "接口路径不存在"), platform.NewIdentifier()))
			return
		}
		id := route.Operation.OperationID
		if unbound[id] {
			_ = problem.WriteProblem(w, problem.FromError(platform.NewError(platform.CodeDependencyUnavailable, true, "该接口尚未实现"), platform.NewIdentifier()))
			return
		}
		for name, value := range params {
			r.SetPathValue(name, value)
		}
		handler := handlers[id]
		if id == "health" || id == "ready" {
			if validateRequest(w, r, routed.URL, route, params) {
				handler.ServeHTTP(w, r)
			}
			return
		}
		limit := config.MaxBodyBytes
		if limit == 0 {
			limit = 16 << 20
		}
		if declared := config.OperationBodyLimits[id]; declared > 0 {
			limit = declared
		}
		r.Body = http.MaxBytesReader(w, r.Body, limit)
		view, err := config.Runtime(r.Context())
		if err != nil {
			_ = problem.WriteProblem(w, problem.FromError(err, platform.NewIdentifier()))
			return
		}
		if config.OpenedDataEpoch != "" && view.DataEpoch != config.OpenedDataEpoch {
			_ = problem.WriteProblem(w, problem.FromError(platform.NewError(platform.CodeVersionMismatch, false, "进程数据代次已变化，等待重启"), platform.NewIdentifier()))
			return
		}
		op, err := opctx.BuildOperationContext(r, config.Anchors, config.Self, view)
		if key := r.Header.Get("Idempotency-Key"); err == nil && key != "" {
			if !platform.ValidIdentifier(key) {
				err = platform.NewError(platform.CodeValidation, false, "请求幂等键不合法")
			} else {
				op.OperationID = key
				if r.Header.Get(platform.HeaderRootOperationID) == "" {
					op.RootOperationID = key
				}
			}
		}
		if err == nil && !slices.Contains(config.AllowedCallers[id], op.CallerService) {
			err = platform.NewError(platform.CodeForbidden, false, "该服务不允许调用此接口")
			if os.Getenv("NW_DEBUG") != "" {
				fmt.Fprintf(os.Stderr, "调用方不在允许列表 operation=%s caller=%s\n", id, op.CallerService)
			}
		}
		if err == nil && (view.Maintenance || view.Phase != platform.PhaseRunning) && !config.MaintenanceOperations[id] {
			err = platform.NewError(platform.CodeLocked, true, "当前维护阶段不开放该接口")
		}
		if err != nil {
			requestID := op.RequestID
			if requestID == "" {
				requestID = platform.NewIdentifier()
			}
			_ = problem.WriteProblem(w, problem.FromError(err, requestID))
			return
		}
		deadline, _ := platform.ParseTimestamp(op.Deadline)
		ctx, cancel := context.WithDeadline(r.Context(), deadline)
		defer cancel()
		ctx = platform.WithOperationContext(ctx, op)
		if proof := r.Header.Get(platform.HeaderPortalProof); proof != "" {
			ctx = platform.WithPortalProof(ctx, proof)
		}
		permission, _ := route.Operation.Extensions["x-permission"].(string)
		if permission != "anonymous" && permission != "service" {
			serviceAllowed := op.Actor.Kind == "service" && slices.Contains(config.ServiceActorCallers[id], op.CallerService)
			if !serviceAllowed {
				if op.Actor.Kind != "admin" || op.Actor.SessionID == "" || op.Actor.SessionRevision < 1 {
					err = platform.NewError(platform.CodeUnauthenticated, false, "此接口要求当前后台会话")
				} else {
					err = config.Authorize(ctx, op, permission, config.Self+":"+id)
				}
			}
			if err != nil {
				requestID := op.RequestID
				if requestID == "" {
					requestID = platform.NewIdentifier()
				}
				_ = problem.WriteProblem(w, problem.FromError(err, requestID))
				return
			}
		}
		recorder := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		request := r.WithContext(ctx)
		if validateRequest(recorder, request, routed.URL, route, params) {
			serveScoped(recorder, request, config, handler, op.RequestID)
		}
		audit.Record(config.Self, op, r.Method, id, params, recorder.status)
		if recorder.status >= http.StatusInternalServerError && op.Actor.SiteID != "" {
			fault := maintenance.Fault{Module: config.Self, Operation: id,
				Code: http.StatusText(recorder.status), Summary: "站点接口执行失败"}
			if permission == "anonymous" {
				maintenance.ReportVisitor(op, fault)
			} else {
				maintenance.Report(op, fault)
			}
		}
	}), nil
}

func serveScoped(w http.ResponseWriter, r *http.Request, config platform.ServiceBoundaryConfig, handler http.Handler, requestID string) {
	ctx, release, err := config.AdmitBusiness(r.Context())
	if err != nil {
		_ = problem.WriteProblem(w, problem.FromError(err, requestID))
		return
	}
	defer release()
	handler.ServeHTTP(w, r.WithContext(ctx))
}

// statusRecorder 记下响应状态码供审计使用；Unwrap 保留流式写出所需的 Flusher 等能力。
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }

// ServeEventStream 将单条增量事件写入SSE；读取、写入与心跳共享请求取消。
// 返回时流已经关闭；响应开始后调用方只记录错误码，不再写JSON错误。
func ServeEventStream(ctx context.Context, w http.ResponseWriter, stream platform.EventStream) error {
	return ServeJSONEventStream(ctx, w, envelopeJSONStream{source: stream})
}

type envelopeJSONStream struct{ source platform.EventStream }

func (s envelopeJSONStream) Next(ctx context.Context) (platform.SSEFrame, error) {
	event, err := s.source.Next(ctx)
	if err != nil {
		return platform.SSEFrame{}, err
	}
	raw, err := json.Marshal(event)
	if err != nil {
		return platform.SSEFrame{}, platform.NewError(platform.CodeIntegrityError, false, "事件无法编码")
	}
	return platform.SSEFrame{ID: s.source.LastID(), Event: "message", Data: raw}, nil
}

func (s envelopeJSONStream) Close() error { return s.source.Close() }

// ServeJSONEventStream 统一业务JSON流的SSE帧、心跳与背压；不增加领域包装。
// 返回前取消读取并关闭流，响应开始后由调用方结束连接，不追加Problem。
func ServeJSONEventStream(ctx context.Context, w http.ResponseWriter, stream platform.JSONEventStream) error {
	ctx, cancel := context.WithCancel(ctx)
	defer func() { cancel(); _ = stream.Close() }()
	type eventResult struct {
		frame platform.SSEFrame
		err   error
	}
	next := make(chan eventResult)
	go func() {
		for {
			frame, err := stream.Next(ctx)
			result := eventResult{frame: frame, err: err}
			select {
			case next <- result:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	controller := http.NewResponseController(w)
	var deadlineMu sync.Mutex
	setWriteDeadline := func() error {
		deadlineMu.Lock()
		defer deadlineMu.Unlock()
		deadline := time.Now().Add(30 * time.Second)
		if requested, ok := ctx.Deadline(); ok && requested.Before(deadline) {
			deadline = requested
		}
		if ctx.Err() != nil {
			deadline = time.Now()
		}
		return controller.SetWriteDeadline(deadline)
	}
	writeCancelled := make(chan struct{})
	stopWriteCancellation := context.AfterFunc(ctx, func() {
		defer close(writeCancelled)
		deadlineMu.Lock()
		defer deadlineMu.Unlock()
		_ = controller.SetWriteDeadline(time.Now())
	})
	defer func() {
		if !stopWriteCancellation() {
			<-writeCancelled
		}
	}()
	if err := setWriteDeadline(); err != nil {
		return platform.NewError(platform.CodeDependencyUnavailable, false, "事件响应不支持写截止")
	}
	if err := controller.Flush(); err != nil {
		return platform.NewError(platform.CodeCancelled, false, "事件连接已断开")
	}
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			if err := setWriteDeadline(); err != nil {
				return platform.NewError(platform.CodeCancelled, false, "事件连接写截止不可用")
			}
			if _, err := io.WriteString(w, ": heartbeat\n\n"); err != nil {
				return platform.NewError(platform.CodeCancelled, false, "事件连接已断开")
			}
			if err := controller.Flush(); err != nil {
				return platform.NewError(platform.CodeCancelled, false, "事件连接已断开")
			}
		case result := <-next:
			if errors.Is(result.err, io.EOF) {
				return nil
			}
			if result.err != nil {
				return result.err
			}
			frame := result.frame
			if len(frame.ID) > 4096 || strings.ContainsAny(frame.ID, "\x00\r\n") {
				return platform.NewError(platform.CodeIntegrityError, false, "事件游标不合法")
			}
			if !platform.ValidIdentifier(frame.Event) {
				return platform.NewError(platform.CodeIntegrityError, false, "事件名不合法")
			}
			if len(frame.Data) > 16<<20 {
				return platform.NewError(platform.CodeBudgetExceeded, false, "事件帧超过载荷上限")
			}
			var raw bytes.Buffer
			if err := json.Compact(&raw, frame.Data); err != nil {
				return platform.NewError(platform.CodeIntegrityError, false, "事件无法编码")
			}
			if err := setWriteDeadline(); err != nil {
				return platform.NewError(platform.CodeCancelled, false, "事件连接写截止不可用")
			}
			if _, err := fmt.Fprintf(w, "id: %s\nevent: %s\ndata: %s\n\n", frame.ID, frame.Event, raw.Bytes()); err != nil {
				return platform.NewError(platform.CodeCancelled, false, "事件连接已断开")
			}
			if err := controller.Flush(); err != nil {
				return platform.NewError(platform.CodeCancelled, false, "事件连接已断开")
			}
		}
	}
}

// NewPayloadValidator 复用内嵌自包含规格校验持久消息载荷；不会联网取引用。
// schema错误在启动时失败，载荷错误只返回安全说明，不回显取值。
func NewPayloadValidator(document []byte, schemaName string) (func(json.RawMessage) error, error) {
	validators, err := NewPayloadValidators(document, schemaName)
	return validators[schemaName], err
}

// NewPayloadValidators 在一次装配中只解析一次规格，每个载荷仍按自己的 schema 校验。
func NewPayloadValidators(document []byte, names ...string) (map[string]func(json.RawMessage) error, error) {
	loader := openapi3.NewLoader()
	spec, err := loader.LoadFromData(document)
	if err != nil {
		return nil, platform.NewError(platform.CodeIntegrityError, false, "消息载荷规格不可读")
	}
	return SchemaValidators(spec, names...)
}

// SchemaValidators 在服务启动时复用已加载的规格，调用方在开始处理请求前完成装配。
func SchemaValidators(spec *openapi3.T, names ...string) (map[string]func(json.RawMessage) error, error) {
	if spec == nil || spec.Components == nil {
		return nil, platform.NewError(platform.CodeIntegrityError, false, "消息载荷规格不可读")
	}
	stripUnsupportedKeywords(spec)
	validators := make(map[string]func(json.RawMessage) error, len(names))
	for _, schemaName := range names {
		ref := spec.Components.Schemas[schemaName]
		if ref == nil || ref.Value == nil {
			return nil, platform.NewError(platform.CodeIntegrityError, false, "消息载荷schema未登记")
		}
		if err := ref.Value.Validate(context.Background()); err != nil {
			return nil, platform.NewError(platform.CodeIntegrityError, false, "消息载荷schema不合法")
		}
		validators[schemaName] = func(raw json.RawMessage) error {
			var value any
			if json.Unmarshal(raw, &value) != nil || ref.Value.VisitJSON(value) != nil {
				return platform.NewError(platform.CodeValidation, false, "消息载荷不符合登记schema")
			}
			return nil
		}
	}
	return validators, nil
}

// stripUnsupportedKeywords 去掉 kin-openapi（OpenAPI 3.0）不认识的 if/then/else：它们只用于文档层面的
// 条件约束，边界校验以其余 schema 为准，保留会让整份规格无法加载。
func stripUnsupportedKeywords(spec *openapi3.T) {
	seen := map[*openapi3.Schema]bool{}
	var visit func(ref *openapi3.SchemaRef)
	visit = func(ref *openapi3.SchemaRef) {
		if ref == nil || ref.Value == nil || seen[ref.Value] {
			return
		}
		schema := ref.Value
		seen[schema] = true
		for _, key := range []string{"if", "then", "else"} {
			delete(schema.Extensions, key)
		}
		for _, property := range schema.Properties {
			visit(property)
		}
		visit(schema.Items)
		if schema.AdditionalProperties.Schema != nil {
			visit(schema.AdditionalProperties.Schema)
		}
		for _, group := range []openapi3.SchemaRefs{schema.OneOf, schema.AnyOf, schema.AllOf} {
			for _, member := range group {
				visit(member)
			}
		}
		visit(schema.Not)
	}
	if spec.Components != nil {
		for _, schema := range spec.Components.Schemas {
			visit(schema)
		}
	}
}

var colonAction = regexp.MustCompile(`\}:([A-Za-z0-9-]+)$`)

// rewriteColonRoutes 处理 "/documents/{documentId}:publish" 这类路径：kin-openapi 的 legacy 路由
// 不支持参数后面再跟字面量，所以把规格里的模板改成 "/documents/{documentId}/~publish"，
// 并返回一个函数在匹配前把请求路径做同样的改写。纯字面量路径（如 "/snapshots:export"）不受影响。
func rewriteColonRoutes(spec *openapi3.T) func(*http.Request) *http.Request {
	suffixes := map[string]bool{}
	literals := map[string]bool{}
	for path, item := range spec.Paths.Map() {
		if !strings.Contains(path, "{") {
			literals[path] = true
		}
		if match := colonAction.FindStringSubmatchIndex(path); match != nil {
			suffixes[path[match[2]:match[3]]] = true
			spec.Paths.Delete(path)
			spec.Paths.Set(path[:match[0]+1]+"/~"+path[match[2]:], item)
		}
	}
	// 返回的是只用于路由匹配的副本：服务断言签名的是原始请求路径，原请求不能改。
	return func(r *http.Request) *http.Request {
		if len(suffixes) == 0 || literals[r.URL.Path] {
			return r
		}
		index := strings.LastIndex(r.URL.Path, ":")
		if index < 1 || r.URL.Path[index-1] == '/' || !suffixes[r.URL.Path[index+1:]] || strings.Contains(r.URL.Path[index:], "/") {
			return r
		}
		routed := r.Clone(r.Context())
		routed.URL.Path = r.URL.Path[:index] + "/~" + r.URL.Path[index+1:]
		routed.URL.RawPath = ""
		return routed
	}
}

// NewRequestValidator 用本域生成代码 gen.GetSwagger() 返回的规格构建请求校验中间件。
// 路径、查询、请求头参数与请求体按规格校验（additionalProperties:false 拒绝未知字段，
// 长度、范围、枚举与必填按 schema），失败返回 VALIDATION Problem，字段问题只给位置与
// schema 关键字，不回显取值。服务身份、委托与运行代次由 opctx.BuildOperationContext
// 校验，这里不重复；规格未登记的路径交给后续路由返回 404/405。
func NewRequestValidator(spec *openapi3.T) (func(http.Handler) http.Handler, error) {
	router, err := requestRouter(spec)
	if err != nil {
		return nil, err
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			route, params, err := router.FindRoute(r)
			if err != nil || validateRequest(w, r, r.URL, route, params) {
				next.ServeHTTP(w, r)
			}
		})
	}, nil
}

func requestRouter(spec *openapi3.T) (routers.Router, error) {
	if spec == nil {
		return nil, platform.NewError(platform.CodeValidation, false, "接口规格缺失")
	}
	// 内嵌规格的 servers 是部署地址，入口只按路径匹配。
	spec.Servers = nil
	router, err := legacyrouter.NewRouter(spec, openapi3.DisableExamplesValidation(), openapi3.DisableSchemaDefaultsValidation())
	if err != nil {
		return nil, platform.NewError(platform.CodeIntegrityError, false, "接口规格无法建立校验路由")
	}
	return router, nil
}

// 复用首次匹配的路由和参数。只替换校验用的 URL，保留鉴权与限流后还原的请求体。
func validateRequest(w http.ResponseWriter, r *http.Request, path *url.URL, route *routers.Route, params map[string]string) bool {
	routed := r.WithContext(r.Context())
	routed.URL = path
	input := &openapi3filter.RequestValidationInput{
		Request: routed, PathParams: params, Route: route,
		Options: &openapi3filter.Options{AuthenticationFunc: openapi3filter.NoopAuthenticationFunc, MultiError: true},
	}
	err := openapi3filter.ValidateRequest(r.Context(), input)
	r.Body = routed.Body
	if err == nil {
		return true
	}
	requestID := r.Header.Get(platform.HeaderRequestID)
	if !platform.ValidIdentifier(requestID) {
		requestID = platform.NewIdentifier()
	}
	p := problem.FromError(platform.NewError(platform.CodeValidation, false, "请求不符合接口规格"), requestID)
	p.Issues = fieldIssues(err)
	_ = problem.WriteProblem(w, p)
	return false
}

// fieldIssues 把校验错误转为字段位置与原因，不回显请求取值。
func fieldIssues(err error) []platform.FieldIssue {
	errs := []error{err}
	var multi openapi3.MultiError
	if errors.As(err, &multi) {
		errs = multi
	}
	issues := make([]platform.FieldIssue, 0, len(errs))
	for _, e := range errs {
		field, reason := "request", "invalid"
		var requestErr *openapi3filter.RequestError
		if errors.As(e, &requestErr) {
			switch {
			case requestErr.Parameter != nil:
				field = requestErr.Parameter.In + "." + requestErr.Parameter.Name
			case requestErr.RequestBody != nil:
				field = "body"
			}
		}
		var schemaErr *openapi3.SchemaError
		if errors.As(e, &schemaErr) {
			if pointer := schemaErr.JSONPointer(); len(pointer) > 0 {
				field += "/" + strings.Join(pointer, "/")
			}
			if schemaErr.SchemaField != "" {
				reason = schemaErr.SchemaField
			}
		}
		issues = append(issues, platform.FieldIssue{Field: field, Reason: reason})
		if len(issues) == maxIssues {
			break
		}
	}
	return issues
}

// lowerKeys 把 operationId 键的首字母统一成小写；调用方可能用内嵌规格里的 PascalCase 写策略表。
func lowerKeys[V any](in map[string]V) map[string]V {
	if in == nil {
		return nil
	}
	out := make(map[string]V, len(in))
	for key, value := range in {
		if key != "" {
			out[strings.ToLower(key[:1])+key[1:]] = value
		}
	}
	return out
}

// WriteJSON 按给定状态码写入 JSON，缓存策略由各域路由设置。
func WriteJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// StatusMux 将领域探针的结果按原有 DTO 写出，探针不经过业务路由。
func StatusMux[A, H, R any](app *A, health func(context.Context, *A) (H, error), ready func(context.Context, *A) (R, error)) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", Probe(app, health))
	mux.HandleFunc("GET /readyz", Probe(app, ready))
	return mux
}

func Probe[A, T any](app *A, read func(context.Context, *A) (T, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		result, err := read(r.Context(), app)
		if err != nil {
			_ = problem.WriteProblem(w, problem.FromError(err, platform.NewIdentifier()))
			return
		}
		WriteJSON(w, http.StatusOK, result)
	}
}
