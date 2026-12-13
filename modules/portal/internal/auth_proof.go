package internal

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/mcpauth"
	"nice-wiki/libs/platform/serviceauth"
	"nice-wiki/libs/platform/try"
)

// IdentityAuthorizationClient仅访问identity的版本化权威授权接口。
type IdentityAuthorizationClient interface {
	CheckAuthorization(context.Context, any) (json.RawMessage, error)
}

type IdentityAuthResolver struct {
	Client IdentityAuthorizationClient
}

// Resolve不解读浏览器自报主体；access token由identity验签并核对当前版本。
func (r IdentityAuthResolver) Resolve(ctx context.Context, cookies SessionCookies, required PermissionRequirement) (_ AuthContext, caught error) {
	defer try.Return(&caught)
	try.RejectIf(r.Client == nil, platform.CodeDependencyUnavailable, true, "身份授权客户端未装配")
	raw := try.Value(r.Client.CheckAuthorization(ctx, map[string]any{
		"accessToken": cookies.SessionToken, "permission": required.Permission,
		"action": required.Action,
	}))
	var decision struct {
		Authorized bool                 `json:"authorized"`
		Auth       platform.AuthContext `json:"auth"`
	}
	try.RejectIf(json.Unmarshal(raw, &decision) != nil, platform.CodeDependencyUnavailable, true, "身份授权响应不合法")
	try.RejectIf(!decision.Authorized, platform.CodeForbidden, false, "当前账户无此操作权限")
	return decision.Auth, nil
}

// ResolveAuthContext 只接受显式装配的 identity 授权解析器；缺少权威
// 解析器时返回不可用，绝不把浏览器 header 当成权限上下文。
func ResolveAuthContext(ctx context.Context, op platform.OperationContext, input ResolveAuthContextInput) (_ ResolveAuthContextResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(input.Cookies.SessionToken == "" || input.Required.Permission == "", platform.CodeUnauthenticated, false, "会话或权限要求缺失")
	resolver, ok := authResolverFromContext(ctx)
	try.RejectIf(!ok, platform.CodeDependencyUnavailable, true, "身份授权解析器未装配")
	auth := try.Value(resolver.Resolve(ctx, input.Cookies, input.Required))
	try.RejectIf(auth.SubjectID == "" || auth.SiteID == "" || auth.ExpiresAt == "", platform.CodeUnauthenticated, false, "身份上下文不完整")
	return ResolveAuthContextResult{Auth: auth}, nil
}

// BuildInternalProof 签发绑定会话主体、路由模板和正文摘要的十秒内用户委托。
// 拥有方、方法与具体路径由同一请求的服务断言（aud/method/path/bodyHash/jti）
// 绑定并防重放；委托证明按合同沿调用链原样传递，因此不绑定单一拥有方。
// Nonce 只作入口审计关联，不在委托载荷中签名。
func BuildInternalProof(ctx context.Context, op platform.OperationContext, input BuildInternalProofInput) (_ BuildInternalProofResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(input.Auth.SubjectID == "" || input.Auth.SiteID == "" || input.Route.Definition.Owner == "" || !platform.ValidHash(input.RequestDigest), platform.CodeValidation, false, "委托证明输入不完整")
	key, ok := portalSignerFromContext(ctx)
	try.RejectIf(!ok, platform.CodeDependencyUnavailable, true, "入口签名密钥未装配")
	expiresAt, err := platform.ParseTimestamp(input.ExpiresAt)
	try.RejectIf(err != nil, platform.CodeValidation, false, "委托期限不合法")
	now := time.Now().UTC()
	try.RejectIf(expiresAt.Before(now) || expiresAt.After(now.Add(10*time.Second)), platform.CodeValidation, false, "委托期限超出十秒上限")
	actorExpiry, err := platform.ParseTimestamp(input.Auth.ExpiresAt)
	try.RejectIf(err != nil || expiresAt.After(actorExpiry), platform.CodeValidation, false, "委托期限超过会话期限")
	if op.Deadline != "" {
		deadline, deadlineErr := platform.ParseTimestamp(op.Deadline)
		try.RejectIf(deadlineErr != nil || expiresAt.After(deadline), platform.CodeValidation, false, "委托期限超过操作期限")
	}
	nonce := platform.NewIdentifier()
	claims := platform.DelegationClaims{
		Actor:          input.Auth,
		SessionVersion: int(input.Auth.SessionRevision),
		Route:          input.Route.Definition.PathTemplate,
		BodyHash:       input.RequestDigest,
		ExpiresAt:      input.ExpiresAt,
	}
	token := try.Value(serviceauth.SignDelegation(key, claims))
	return BuildInternalProofResult{Proof: InternalProof{
		Token:         token,
		Audience:      input.Route.Definition.Owner,
		ExpiresAt:     input.ExpiresAt,
		RequestDigest: input.RequestDigest,
		Nonce:         nonce,
	}}, nil
}

// AuthorizeRoute 是入口预检，拥有服务仍必须在服务端二次核权。
func AuthorizeRoute(input AuthorizeRouteInput) (_ AuthorizeRouteResult, caught error) {
	defer try.Return(&caught)
	required := input.Route.Definition.Permission
	if required.Permission == "anonymous" {
		return AuthorizeRouteResult{Accepted: true}, nil
	}
	if required.Permission == "service" {
		if input.Auth.Kind == "service" {
			return AuthorizeRouteResult{Accepted: true}, nil
		}
		return AuthorizeRouteResult{}, platform.NewError(platform.CodeForbidden, false, "服务路由不接受浏览器主体")
	}
	try.RejectIf(input.Auth.SubjectID == "" || input.Auth.SiteID == "", platform.CodeForbidden, false, "授权主体不完整")
	try.RejectIf(required.SiteID != "" && required.SiteID != input.Auth.SiteID, platform.CodeForbidden, false, "站点作用域不匹配")
	for _, grant := range input.Auth.Grants {
		if grant == required.Permission || grant == "superadmin" {
			return AuthorizeRouteResult{Accepted: true}, nil
		}
	}
	return AuthorizeRouteResult{}, platform.NewError(platform.CodeForbidden, false, "缺少路由权限")
}

// MCPPrincipal 是身份服务核对的外部客户端主体。
type MCPPrincipal struct {
	Auth  platform.AuthContext
	Scope string
}

type mcpPrincipalKey struct{}

func WithMCPPrincipal(ctx context.Context, principal MCPPrincipal) context.Context {
	return context.WithValue(ctx, mcpPrincipalKey{}, principal)
}

func (r IdentityAuthResolver) ResolveMCP(ctx context.Context, token string) (_ MCPPrincipal, caught error) {
	defer try.Return(&caught)
	try.RejectIf(r.Client == nil, platform.CodeDependencyUnavailable, true, "身份授权客户端未装配")
	raw := try.Value(r.Client.CheckAuthorization(ctx, map[string]any{"mcpToken": token, "permission": "portal.use", "action": mcpauth.Connect}))
	var decision struct {
		Authorized bool                 `json:"authorized"`
		Auth       platform.AuthContext `json:"auth"`
		Scope      string               `json:"mcpScope"`
	}
	try.RejectIf(json.Unmarshal(raw, &decision) != nil, platform.CodeDependencyUnavailable, true, "MCP 身份授权响应不可读")
	try.RejectIf(!decision.Authorized || !mcpauth.IsSession(decision.Auth.SessionID) || decision.Auth.Kind != "admin", platform.CodeForbidden, false, "当前 MCP 令牌无访问权限")
	return MCPPrincipal{Auth: decision.Auth, Scope: decision.Scope}, nil
}

// IdentityCSRFClient 是已登记 identity:verifySessionCSRF 的最小适配；
// portal 不保存会话或CSRF状态。
type IdentityCSRFClient interface {
	VerifySessionCSRF(context.Context, any) (json.RawMessage, error)
}

type CSRFVerifier struct {
	Client IdentityCSRFClient
}

func (v CSRFVerifier) VerifySessionCSRF(ctx context.Context, accessToken, csrfToken, origin string) (_ bool, caught error) {
	defer try.Return(&caught)
	try.RejectIf(v.Client == nil, platform.CodeDependencyUnavailable, true, "身份校验客户端未装配")
	try.RejectIf(accessToken == "" || csrfToken == "" || origin == "", platform.CodeValidation, false, "CSRF校验请求不完整")
	op, ok := platform.OperationContextFrom(ctx)
	try.RejectIf(!ok, platform.CodeDependencyUnavailable, true, "CSRF校验缺少可信操作上下文")
	raw := try.Value(v.Client.VerifySessionCSRF(platform.WithOperationContext(ctx, op), map[string]string{
		"accessToken": accessToken,
		"csrfToken":   csrfToken,
		"origin":      origin,
	}))
	var result struct {
		Valid bool `json:"valid"`
	}
	try.RejectIf(json.Unmarshal(raw, &result) != nil, platform.CodeDependencyUnavailable, true, "CSRF校验响应不合法")
	return result.Valid, nil
}

// PublicRequestHost 读取受信代理转发的单个公开 Host，来源协议仍由部署配置决定。
func PublicRequestHost(r *http.Request, trustedProxyCIDRs []string) string {
	hosts := r.Header.Values("X-Forwarded-Host")
	if len(hosts) == 1 && hosts[0] != "" && !strings.Contains(hosts[0], ",") && serviceauth.IsTrustedProxy(r.RemoteAddr, trustedProxyCIDRs) {
		return hosts[0]
	}
	return r.Host
}

// AssertSameOrigin 要求写入请求带完整 Origin，并按规范化的 scheme、host
// 和有效端口比较；不接受浏览器自造的任意来源。
func AssertSameOrigin(input AssertSameOriginInput) (_ AssertSameOriginResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(input.Origin == "" || input.Host == "" || len(input.ConfiguredOrigins) == 0, platform.CodeValidation, false, "来源缺失")
	origin := try.Value(normalizeOrigin(input.Origin))
	host := strings.ToLower(strings.TrimSpace(input.Host))
	try.RejectIf(host == "" || strings.ContainsAny(host, "/\\?#") || strings.Contains(host, "@"), platform.CodeValidation, false, "入口host不合法")
	for _, configured := range input.ConfiguredOrigins {
		candidate, candidateErr := normalizeOrigin(configured)
		if candidateErr != nil {
			continue
		}
		if candidate == origin && sameHost(origin, host) {
			return AssertSameOriginResult{Accepted: true}, nil
		}
	}
	return AssertSameOriginResult{}, platform.NewError(platform.CodeValidation, false, "来源与入口不一致")
}

// VerifyCSRF 校验写请求的 X-CSRF-Token。权威判断是 identity 核对 token 与
// 会话绑定；只有部署另行提供独立的 CSRF cookie 时才先做常量时间双提交比对。
func VerifyCSRF(ctx context.Context, op platform.OperationContext, input VerifyCSRFInput) (_ VerifyCSRFResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(ctx.Err() != nil, platform.CodeCancelled, true, "请求已取消")
	try.RejectIf(input.Supplied == "" || input.Cookies.SessionToken == "", platform.CodeUnauthenticated, false, "会话或CSRF凭据缺失")
	try.RejectIf(input.Cookies.CSRFCookie != "" && subtle.ConstantTimeCompare([]byte(input.Supplied), []byte(input.Cookies.CSRFCookie)) != 1, platform.CodeUnauthenticated, false, "CSRF校验失败")
	origin := originFromContext(ctx)
	try.RejectIf(origin == "", platform.CodeValidation, false, "CSRF来源缺失")
	identity, ok := proxyRuntimeFromContext(ctx)
	try.RejectIf(!ok || identity.Identity == nil, platform.CodeDependencyUnavailable, true, "身份校验依赖未装配")
	valid := try.Value(identity.Identity.VerifySessionCSRF(ctx, input.Cookies.SessionToken, input.Supplied, origin))
	try.RejectIf(!valid, platform.CodeUnauthenticated, false, "CSRF校验失败")
	return VerifyCSRFResult{Accepted: true}, nil
}

func normalizeOrigin(raw string) (_ string, caught error) {
	defer try.Return(&caught)
	parsed, err := url.Parse(raw)
	try.RejectIf(err != nil || parsed.Scheme == "" || parsed.Host == "" || parsed.User != nil || parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "", platform.CodeValidation, false, "Origin格式不合法")
	scheme := strings.ToLower(parsed.Scheme)
	try.RejectIf(scheme != "http" && scheme != "https", platform.CodeValidation, false, "Origin协议不受支持")
	host := strings.ToLower(parsed.Hostname())
	try.RejectIf(host == "", platform.CodeValidation, false, "Origin主机不合法")
	port := parsed.Port()
	if port == "" {
		port = "443"
		if scheme == "http" {
			port = "80"
		}
	}
	value, err := strconv.Atoi(port)
	try.RejectIf(err != nil || value < 1 || value > 65535, platform.CodeValidation, false, "Origin端口不合法")
	return scheme + "://" + net.JoinHostPort(host, strconv.Itoa(value)), nil
}

func sameHost(origin, host string) bool {
	parsed, err := url.Parse(origin)
	if err != nil {
		return false
	}
	candidate, err := normalizeOrigin(parsed.Scheme + "://" + strings.ToLower(strings.TrimSpace(host)))
	return err == nil && candidate == origin
}

// forwardableHeaders 是浏览器请求中允许原样转发给拥有服务的业务头白名单。
// 身份（Authorization/Cookie/X-CSRF-Token）、转发地址（Forwarded/X-Forwarded-*/
// X-Real-Ip）、hop-by-hop 头与平台可信头（X-Request-Id、X-Operation-Id、
// X-Cost-Class、X-Deadline、X-Cancellation-Id、X-Data-Epoch、X-Portal-Proof 等）
// 一律不转发；可信头只由入口按 platform.OperationContext 重新注入。Accept 由
// ForwardRequest 单独设置，Content-Length 由正文长度决定。
var forwardableHeaders = map[string]bool{
	"content-type": true, "accept-language": true,
	"if-match": true, "if-none-match": true, "if-modified-since": true,
	"if-unmodified-since": true, "if-range": true, "range": true,
	"last-event-id": true, "idempotency-key": true, "x-upload-offset": true, "x-chunk-sha256": true,
	"x-backup-download-token": true, "x-backup-passphrase": true,
}

// ValidateEnvelope 对入口请求执行有界检查；正文句柄只允许由入口生成。
func ValidateEnvelope(ctx context.Context, op platform.OperationContext, input ValidateEnvelopeInput) (_ ValidateEnvelopeResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(ctx.Err() != nil, platform.CodeCancelled, true, "请求已取消")
	try.RejectIf(input.Request.Method == "" || input.Request.EscapedPath == "" || input.Request.BodyHandle == "", platform.CodeValidation, false, "请求包络不完整")
	try.RejectIf(input.Limits.BodyBytes < 0 || input.Limits.HeaderBytes < 1024 || input.Limits.QueryBytes < 0, platform.CodeValidation, false, "请求预算不合法")
	try.RejectIf(!platform.ValidIdentifier(op.RequestID) || !platform.ValidIdentifier(op.OperationID), platform.CodeValidation, false, "请求标识不合法")
	if op.Deadline != "" {
		deadline, err := platform.ParseTimestamp(op.Deadline)
		try.RejectIf(err != nil || !deadline.After(time.Now()), platform.CodeDeadlineExceeded, true, "请求期限已过")
	}
	try.RejectIf(input.Limits.HeaderBytes > 0 && headerBytes(input.Request.Headers) > input.Limits.HeaderBytes, platform.CodeBudgetExceeded, false, "请求头超出上限")
	bodyBytes := try.Value(contentLength(input.Request.Headers))
	try.RejectIf(bodyBytes > input.Limits.BodyBytes, platform.CodeBudgetExceeded, false, "请求体超出路由上限")
	try.RejectIf(bodyBytes > 0 && !supportedMediaType(firstHeader(input.Request.Headers, "Content-Type")), platform.CodeValidation, false, "请求媒体类型不受支持")
	if query := firstHeader(input.Request.Headers, "X-Query-Bytes"); query != "" {
		value, parseErr := strconv.ParseInt(query, 10, 64)
		try.RejectIf(parseErr != nil || value < 0 || value > input.Limits.QueryBytes, platform.CodeBudgetExceeded, false, "查询参数超出上限")
	}
	var expected *Revision
	if raw := firstHeader(input.Request.Headers, "If-Match"); raw != "" {
		value, parseErr := strconv.ParseInt(strings.Trim(raw, "\""), 10, 64)
		try.RejectIf(parseErr != nil || value < 0, platform.CodeValidation, false, "期望版本不合法")
		revision := Revision(value)
		expected = &revision
	}
	return ValidateEnvelopeResult{Envelope: ValidatedEnvelope{
		RequestID:        op.RequestID,
		OperationID:      op.OperationID,
		ExpectedRevision: expected,
		Headers:          input.Request.Headers,
		BodyHandle:       input.Request.BodyHandle,
		BodyDigest:       platform.HashBytes(nil),
		BodyBytes:        bodyBytes,
	}}, nil
}

// NormalizeForwardHeaders 只保留业务头白名单，删除浏览器提交的身份、转发
// 地址、连接与平台可信头，并注入服务器 requestId/operationId；调用方随后
// 再注入服务断言。路由表当前未登记逐路由允许头，统一使用入口白名单。
func NormalizeForwardHeaders(input NormalizeForwardHeadersInput) (_ NormalizeForwardHeadersResult, caught error) {
	defer try.Return(&caught)
	result := HeaderMap{Entries: make([]HeaderEntry, 0, len(input.Headers.Entries)+4)}
	for _, entry := range input.Headers.Entries {
		name := strings.TrimSpace(entry.Name)
		if name == "" || len(entry.Values) == 0 || !forwardableHeaders[strings.ToLower(name)] {
			continue
		}
		try.RejectIf(strings.ContainsAny(name, "\r\n:"), platform.CodeValidation, false, "请求头名称不合法")
		values := make([]string, len(entry.Values))
		for i, value := range entry.Values {
			try.RejectIf(strings.ContainsAny(value, "\r\n") || len(value) > 8192, platform.CodeValidation, false, "请求头值不合法")
			values[i] = value
		}
		result.Entries = append(result.Entries, HeaderEntry{Name: canonicalHeader(name), Values: values})
	}
	if preference := languagePreference(input.Headers); preference != "" {
		result.Entries = append(result.Entries, HeaderEntry{Name: platform.HeaderLanguagePreference, Values: []string{preference}})
	}
	result.Entries = append(result.Entries,
		HeaderEntry{Name: platform.HeaderRequestID, Values: []string{input.Envelope.RequestID}},
		HeaderEntry{Name: platform.HeaderOperationID, Values: []string{input.Envelope.OperationID}},
	)
	return NormalizeForwardHeadersResult{Headers: result}, nil
}

var languageTag = regexp.MustCompile(`^[A-Za-z]{2,8}(-[A-Za-z0-9]{1,8}){0,4}$`)

// languagePreference 从 Cookie 里只取访客在语言切换器里选的 lang；Cookie 本身不转发，值不像语言标签就丢弃。
func languagePreference(headers HeaderMap) string {
	for _, entry := range headers.Entries {
		if !strings.EqualFold(strings.TrimSpace(entry.Name), "Cookie") {
			continue
		}
		for _, value := range entry.Values {
			cookies, _ := http.ParseCookie(value)
			for _, cookie := range cookies {
				if cookie.Name == "lang" && languageTag.MatchString(cookie.Value) {
					return cookie.Value
				}
			}
		}
	}
	return ""
}

func headerBytes(headers HeaderMap) int64 {
	var total int64
	for _, entry := range headers.Entries {
		total += int64(len(entry.Name))
		for _, value := range entry.Values {
			total += int64(len(value))
		}
	}
	return total
}

func contentLength(headers HeaderMap) (int64, error) {
	raw := firstHeader(headers, "Content-Length")
	if raw == "" {
		return 0, nil
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || value < 0 {
		return 0, platform.NewError(platform.CodeValidation, false, "Content-Length不合法")
	}
	return value, nil
}

func supportedMediaType(raw string) bool {
	switch mediaType := strings.ToLower(strings.TrimSpace(strings.SplitN(raw, ";", 2)[0])); mediaType {
	case "application/json", "application/problem+json", "application/octet-stream", "text/plain", "text/event-stream", "":
		return true
	default:
		return false
	}
}

func firstHeader(headers HeaderMap, wanted string) string {
	for _, entry := range headers.Entries {
		if strings.EqualFold(entry.Name, wanted) && len(entry.Values) > 0 {
			return entry.Values[0]
		}
	}
	return ""
}

func canonicalHeader(name string) string {
	parts := strings.Split(name, "-")
	for i := range parts {
		if parts[i] != "" {
			parts[i] = strings.ToUpper(parts[i][:1]) + strings.ToLower(parts[i][1:])
		}
	}
	return strings.Join(parts, "-")
}
