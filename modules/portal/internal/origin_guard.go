package internal

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/serviceauth"
	"nice-wiki/libs/platform/try"
)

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
func VerifyCSRF(ctx context.Context, op OperationContext, input VerifyCSRFInput) (_ VerifyCSRFResult, caught error) {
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
