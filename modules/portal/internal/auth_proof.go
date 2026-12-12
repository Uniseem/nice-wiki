package internal

import (
	"context"
	"encoding/json"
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
func ResolveAuthContext(ctx context.Context, op OperationContext, input ResolveAuthContextInput) (_ ResolveAuthContextResult, caught error) {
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
func BuildInternalProof(ctx context.Context, op OperationContext, input BuildInternalProofInput) (_ BuildInternalProofResult, caught error) {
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
	token, err := serviceauth.SignDelegation(key, claims)
	try.Check(err)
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
