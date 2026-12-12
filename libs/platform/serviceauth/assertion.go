// Package serviceauth 实现服务断言与用户委托证明的签发和验证。
//
// 服务间每个请求携带≤60秒的Ed25519 JWS断言（iss=调用服务、aud=目标服务、
// method、path、bodyHash、jti），接收方按公钥表验证并拒绝重放。
package serviceauth

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/privatehttp"
	"nice-wiki/libs/platform/try"
)

// 断言有效期与验证偏差上限。
const (
	AssertionTTL   = 60 * time.Second
	ClockSkew      = 30 * time.Second
	MaxTokenLength = 4096
	// algNone出现即拒绝；本库只接受EdDSA。
	algEdDSA = "EdDSA"
)

type cacheEntry struct {
	key     ed25519.PrivateKey
	modTime time.Time
	size    int64
}

var keyCache sync.Map // privateKeyRef -> cacheEntry

// PrivateNetworkScopes 只从真实连接及部署信任链派生当前和前一UTC日网络HMAC。
// 原始地址仅在本次调用内使用，错误不含地址；未受信连接的转发头完全忽略。
func PrivateNetworkScopes(key platform.SigningKey, remoteAddr, forwardedFor string, trustedProxyCIDRs []string, now time.Time) (_ []platform.Hash, caught error) {
	defer try.Return(&caught)
	peer := try.Value(privateNetworkPeer(remoteAddr, forwardedFor, trustedProxyCIDRs))
	day := now.UTC()
	scopes := make([]platform.Hash, 0, 2)
	for _, date := range []time.Time{day, day.AddDate(0, 0, -1)} {
		digest := try.Value(PrivateOperationDigest(key, "network/day/v1/"+date.Format("2006-01-02"), []byte(peer.String())))
		scopes = append(scopes, digest)
	}
	return scopes, nil
}

// LoadSigningKey 读取并解析secret文件中的Ed25519私钥（PKCS8 PEM）；
// 按路径与修改时间缓存，私钥字节只驻留内存、不进日志。
func LoadSigningKey(key platform.SigningKey) (_ ed25519.PrivateKey, caught error) {
	defer try.Return(&caught)
	try.RejectIf(key.PrivateKeyRef == "" || key.KeyID == "", platform.CodeValidation, false, "私钥引用不完整")
	info, err := os.Stat(key.PrivateKeyRef)
	try.RejectIf(err != nil, platform.CodeInternal, false, "私钥文件不可读")
	if cached, ok := keyCache.Load(key.PrivateKeyRef); ok {
		entry := cached.(cacheEntry)
		if entry.modTime.Equal(info.ModTime()) && entry.size == info.Size() {
			return entry.key, nil
		}
	}
	raw, err := os.ReadFile(key.PrivateKeyRef)
	try.RejectIf(err != nil, platform.CodeInternal, false, "私钥文件不可读")
	block, _ := pem.Decode(raw)
	try.RejectIf(block == nil || block.Type != "PRIVATE KEY", platform.CodeInternal, false, "私钥文件格式不合法")
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	try.RejectIf(err != nil, platform.CodeInternal, false, "私钥解析失败")
	keyBytes, ok := parsed.(ed25519.PrivateKey)
	try.RejectIf(!ok, platform.CodeInternal, false, "私钥不是Ed25519")
	entry := cacheEntry{key: keyBytes, modTime: info.ModTime(), size: info.Size()}
	keyCache.Store(key.PrivateKeyRef, entry)
	return keyBytes, nil
}

// SignAssertion 为一次服务间请求签发短期JWS compact断言。
// 每次生成新jti；不缓存、不记录。
func SignAssertion(key platform.SigningKey, claims platform.AssertionClaims) (_ string, caught error) {
	defer try.Return(&caught)
	issuedAt, err := platform.ParseTimestamp(claims.IssuedAt)
	try.RejectIf(err != nil, platform.CodeValidation, false, "断言签发时间不合法")
	expiresAt, err := platform.ParseTimestamp(claims.ExpiresAt)
	try.RejectIf(err != nil, platform.CodeValidation, false, "断言过期时间不合法")
	switch {
	case claims.SiteID != "" && !platform.ValidIdentifier(claims.SiteID):
		return "", platform.NewError(platform.CodeValidation, false, "断言站点作用域不合法")
	case !validLoginScopes(claims):
		return "", platform.NewError(platform.CodeValidation, false, "登录网络作用域来源不合法")
	case claims.Issuer == "" || claims.Audience == "" || claims.Method == "" || claims.Path == "":
		return "", platform.NewError(platform.CodeValidation, false, "断言声明不完整")
	case !platform.ValidHash(claims.BodyHash):
		return "", platform.NewError(platform.CodeValidation, false, "断言正文摘要不合法")
	case !platform.ValidIdentifier(claims.JTI):
		return "", platform.NewError(platform.CodeValidation, false, "断言jti不合法")
	case expiresAt.Sub(issuedAt) <= 0 || expiresAt.Sub(issuedAt) > AssertionTTL:
		return "", platform.NewError(platform.CodeValidation, false, "断言有效期必须大于0且不超过60秒")
	}
	privateKey, err := LoadSigningKey(key)
	try.Check(err)
	header, err := json.Marshal(map[string]string{"alg": algEdDSA, "kid": key.KeyID, "typ": "JWT"})
	try.RejectIf(err != nil, platform.CodeInternal, false, "断言头编码失败")
	payload, err := json.Marshal(claims)
	try.RejectIf(err != nil, platform.CodeInternal, false, "断言载荷编码失败")
	signingInput := base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(payload)
	signature := ed25519.Sign(privateKey, []byte(signingInput))
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(signature), nil
}

// VerifyAssertion 验证服务间请求断言：只接受EdDSA与已登记keyId，
// 核audience、method、path、bodyHash与有效期（±30秒偏差），
// jti在有效期内只接受一次。返回已验证的调用服务slug所在的声明。
func VerifyAssertion(anchors platform.TrustAnchors, token string, expect platform.AssertionExpectation) (_ platform.AssertionClaims, caught error) {
	defer try.Return(&caught)
	try.RejectIf(token == "" || len(token) > MaxTokenLength, platform.CodeUnauthenticated, false, "断言缺失或超长")
	parts := strings.Split(token, ".")
	try.RejectIf(len(parts) != 3, platform.CodeUnauthenticated, false, "断言格式不合法")
	headerRaw, err := base64.RawURLEncoding.DecodeString(parts[0])
	try.RejectIf(err != nil, platform.CodeUnauthenticated, false, "断言头不合法")
	var header struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
		Typ string `json:"typ"`
	}
	try.RejectIf(json.Unmarshal(headerRaw, &header) != nil, platform.CodeUnauthenticated, false, "断言头不合法")
	if header.Alg != algEdDSA || header.Kid == "" {
		// 拒绝未知key与非EdDSA算法（含alg=none）。
		return platform.AssertionClaims{}, platform.NewError(platform.CodeUnauthenticated, false, "断言算法或密钥不受支持")
	}
	payloadRaw, err := base64.RawURLEncoding.DecodeString(parts[1])
	try.RejectIf(err != nil, platform.CodeUnauthenticated, false, "断言载荷不合法")
	var claims platform.AssertionClaims
	decoder := json.NewDecoder(bytes.NewReader(payloadRaw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&claims); err != nil || decoder.Decode(new(any)) != io.EOF {
		return platform.AssertionClaims{}, platform.NewError(platform.CodeUnauthenticated, false, "断言载荷不合法")
	}
	publicKeyRaw := anchors.ServiceKeyID(claims.Issuer, header.Kid)
	try.RejectIf(publicKeyRaw == "", platform.CodeUnauthenticated, false, "断言签名密钥未登记")
	publicKeyBytes, err := base64.RawURLEncoding.DecodeString(publicKeyRaw)
	try.RejectIf(err != nil || len(publicKeyBytes) != ed25519.PublicKeySize, platform.CodeUnauthenticated, false, "登记公钥不合法")
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	try.RejectIf(err != nil, platform.CodeUnauthenticated, false, "断言签名不合法")
	try.RejectIf(!ed25519.Verify(ed25519.PublicKey(publicKeyBytes), []byte(parts[0]+"."+parts[1]), signature), platform.CodeUnauthenticated, false, "断言签名验证失败")
	try.Check(checkAssertionClaims(claims, expect))
	try.Check(claimReplay(claims))
	return claims, nil
}

func checkAssertionClaims(claims platform.AssertionClaims, expect platform.AssertionExpectation) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(claims.SiteID != "" && !platform.ValidIdentifier(claims.SiteID), platform.CodeUnauthenticated, false, "断言站点作用域不合法")
	try.RejectIf(!validLoginScopes(claims) || !validBudgetScopes(claims), platform.CodeUnauthenticated, false, "登录网络作用域来源不合法")
	issuedAt, err := platform.ParseTimestamp(claims.IssuedAt)
	try.RejectIf(err != nil || claims.Audience == "", platform.CodeUnauthenticated, false, "断言声明不完整")
	expiresAt, err := platform.ParseTimestamp(claims.ExpiresAt)
	try.RejectIf(err != nil, platform.CodeUnauthenticated, false, "断言声明不完整")
	now := time.Now()
	try.RejectIf(now.Add(ClockSkew).Before(issuedAt) || now.Add(-ClockSkew).After(expiresAt), platform.CodeUnauthenticated, false, "断言已过期或未生效")
	try.RejectIf(expiresAt.Sub(issuedAt) > AssertionTTL+ClockSkew, platform.CodeUnauthenticated, false, "断言有效期超长")
	try.RejectIf(claims.Audience != expect.Audience || claims.Method != expect.Method || claims.Path != expect.Path || claims.BodyHash != expect.BodyHash, platform.CodeUnauthenticated, false, "断言与请求不符")
	return nil
}

func validLoginScopes(claims platform.AssertionClaims) bool {
	if len(claims.LoginNetworkScopes) == 0 {
		return true
	}
	if claims.Issuer != "portal" || claims.Audience != "identity" || len(claims.LoginNetworkScopes) > 2 {
		return false
	}
	for _, scope := range claims.LoginNetworkScopes {
		if !platform.ValidHash(scope) {
			return false
		}
	}
	return true
}

var replayMu sync.Mutex

// claimReplay 维护进程内jti重放缓存；重复断言返回CONFLICT。
func claimReplay(claims platform.AssertionClaims) error {
	expiresAt, err := platform.ParseTimestamp(claims.ExpiresAt)
	if err != nil {
		return platform.NewError(platform.CodeUnauthenticated, false, "断言声明不完整")
	}
	replayMu.Lock()
	defer replayMu.Unlock()
	now := time.Now()
	key := claims.Issuer + "\x00" + claims.JTI
	if cached, ok := replayCache[key]; ok && cached.After(now.Add(-ClockSkew)) {
		return platform.NewError(platform.CodeConflict, false, "断言jti重放")
	}
	for k, expiry := range replayCache {
		if expiry.Before(now.Add(-ClockSkew)) {
			delete(replayCache, k)
		}
	}
	replayCache[key] = expiresAt
	return nil
}

var replayCache = map[string]time.Time{}

// SignOutboundRequest 为出站请求签发并附加服务断言与操作上下文头。
// 请求正文读取SHA-256后原样回填，供后续传输使用。
func SignOutboundRequest(ctx context.Context, r *http.Request, issuer, audience string, key platform.SigningKey) (caught error) {
	defer try.Return(&caught)
	var bodyHash platform.Hash
	var body []byte
	if r.Body != nil && r.ContentLength != 0 {
		readBody, err := io.ReadAll(r.Body)
		try.RejectIf(err != nil, platform.CodeInternal, false, "读取请求正文失败")
		r.Body.Close()
		body = readBody
		bodyHash = platform.HashBytes(body)
		r.Body = io.NopCloser(bytes.NewReader(body))
	} else {
		bodyHash = platform.HashBytes(nil)
	}
	now := time.Now().UTC()
	claims := platform.AssertionClaims{
		Issuer:    issuer,
		Audience:  audience,
		Method:    r.Method,
		Path:      r.URL.Path,
		BodyHash:  bodyHash,
		IssuedAt:  platform.Timestamp(now.Format(time.RFC3339Nano)),
		ExpiresAt: platform.Timestamp(now.Add(AssertionTTL).Format(time.RFC3339Nano)),
		JTI:       platform.NewIdentifier(),
	}
	if op, ok := platform.OperationContextFrom(ctx); ok {
		claims.SiteID = op.Actor.SiteID
		if issuer == "portal" && audience == "traffic-guard" {
			claims.NetworkBudgetScopes = append([]platform.Hash(nil), op.NetworkBudgetScopes...)
		}
		if issuer == "portal" && audience == "identity" {
			claims.LoginNetworkScopes = append([]platform.Hash(nil), op.LoginNetworkScopes...)
		}
	}
	token := try.Value(SignAssertion(key, claims))
	r.Header.Set(platform.HeaderAuthorization, platform.AssertionScheme+token)
	applyOperationHeaders(ctx, r)
	return nil
}

// applyOperationHeaders 把调用链上的操作上下文与委托证明写入出站请求头。
func applyOperationHeaders(ctx context.Context, r *http.Request) {
	if ctx == nil {
		return
	}
	if op, ok := platform.OperationContextFrom(ctx); ok {
		r.Header.Set(platform.HeaderRequestID, op.RequestID)
		r.Header.Set(platform.HeaderOperationID, op.OperationID)
		r.Header.Set(platform.HeaderRootOperationID, op.RootOperationID)
		if op.CostClass != "" {
			r.Header.Set(platform.HeaderCostClass, op.CostClass)
		}
		if op.Deadline != "" {
			r.Header.Set(platform.HeaderDeadline, string(op.Deadline))
		}
		if op.CancellationID != "" {
			r.Header.Set(platform.HeaderCancellationID, op.CancellationID)
		}
		if op.DataEpoch != "" {
			r.Header.Set(platform.HeaderDataEpoch, op.DataEpoch)
		}
	}
	if proof := platform.PortalProofFrom(ctx); proof != "" {
		r.Header.Set(platform.HeaderPortalProof, proof)
	} else {
		r.Header.Del(platform.HeaderPortalProof)
	}
}

// SigningTransport 返回自动附加服务断言的http.RoundTripper，
// 供生成的生产方客户端复用；每次请求签发新断言。
func SigningTransport(issuer, audience string, key platform.SigningKey, next http.RoundTripper) http.RoundTripper {
	if next == nil {
		next = http.DefaultTransport
	}
	return &signingTransport{issuer: issuer, audience: audience, key: key, next: next}
}

type signingTransport struct {
	issuer   string
	audience string
	key      platform.SigningKey
	next     http.RoundTripper
}

func (t *signingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if err := SignOutboundRequest(r.Context(), r, t.issuer, t.audience, t.key); err != nil {
		return nil, err
	}
	return privatehttp.RoundTrip(r, t.audience, t.next)
}

// privateNetworkPeer 是唯一的可信代理链解析，原地址只在内存使用。
// ClientAddress 按受信代理链取出访客的真实地址；只给入口做离线国家查询等不落地的用途。
func ClientAddress(remoteAddr, forwardedFor string, trustedProxyCIDRs []string) (netip.Addr, error) {
	return privateNetworkPeer(remoteAddr, forwardedFor, trustedProxyCIDRs)
}

// IsTrustedProxy 根据直接连接的对端判断是否采用代理提供的入口信息。
func IsTrustedProxy(remoteAddr string, trustedProxyCIDRs []string) bool {
	if len(trustedProxyCIDRs) == 0 {
		return false
	}
	remote, err := netip.ParseAddrPort(remoteAddr)
	return err == nil && remote.Addr().Zone() == "" && proxyTrust(trustedProxyCIDRs)(remote.Addr().Unmap())
}

func proxyTrust(cidrs []string) func(netip.Addr) bool {
	prefixes := make([]netip.Prefix, len(cidrs))
	for i, cidr := range cidrs {
		prefixes[i] = netip.MustParsePrefix(cidr)
	}
	return func(addr netip.Addr) bool {
		for _, prefix := range prefixes {
			if prefix.Contains(addr) {
				return true
			}
		}
		return false
	}
}

func privateNetworkPeer(remoteAddr, forwardedFor string, trustedProxyCIDRs []string) (netip.Addr, error) {
	invalid := func() (netip.Addr, error) {
		return netip.Addr{}, platform.NewError(platform.CodeValidation, false, "网络来源或代理链不合法")
	}
	remote, err := netip.ParseAddrPort(remoteAddr)
	if err != nil || remote.Addr().Zone() != "" {
		return invalid()
	}
	peer := remote.Addr().Unmap()
	trusted := proxyTrust(trustedProxyCIDRs)
	if trusted(peer) {
		if forwardedFor == "" || len(forwardedFor) > 4096 {
			return invalid()
		}
		hops := strings.Split(forwardedFor, ",")
		if len(hops) > 16 {
			return invalid()
		}
		for i := len(hops) - 1; i >= 0 && trusted(peer); i-- {
			addr, err := netip.ParseAddr(strings.TrimSpace(hops[i]))
			if err != nil || addr.Zone() != "" {
				return invalid()
			}
			peer = addr.Unmap()
		}
	}
	return peer, nil
}

// PrivateBudgetNetworkScopes 固定30日当前/前期别名，IPv6使用/64，登录日范围不受影响。
func PrivateBudgetNetworkScopes(key platform.SigningKey, remoteAddr, forwardedFor string, trustedProxyCIDRs []string, siteID platform.Identifier, now time.Time) (_ []platform.Hash, caught error) {
	defer try.Return(&caught)
	peer := try.Value(privateNetworkPeer(remoteAddr, forwardedFor, trustedProxyCIDRs))
	try.RejectIf(!platform.ValidIdentifier(siteID), platform.CodeValidation, false, "预算站点标识不合法")
	if peer.Is6() {
		prefix, err := peer.Prefix(64)
		try.RejectIf(err != nil, platform.CodeValidation, false, "预算网络前缀不合法")
		peer = prefix.Masked().Addr()
	}
	period := now.UTC().Unix() / (30 * 24 * 60 * 60)
	site := platform.HashBytes([]byte(siteID))
	scopes := make([]platform.Hash, 0, 2)
	for _, index := range []int64{period, period - 1} {
		scope := "guard/network/30d/v1/" + site + "/" + strconv.FormatInt(index, 10)
		digest := try.Value(PrivateOperationDigest(key, scope, []byte(peer.String())))
		scopes = append(scopes, digest)
	}
	return scopes, nil
}

func validBudgetScopes(claims platform.AssertionClaims) bool {
	if len(claims.NetworkBudgetScopes) == 0 {
		return true
	}
	if claims.Issuer != "portal" || claims.Audience != "traffic-guard" || len(claims.NetworkBudgetScopes) > 4 {
		return false
	}
	for _, scope := range claims.NetworkBudgetScopes {
		if !platform.ValidHash(scope) {
			return false
		}
	}
	return true
}

// ResolveVisitorAddress 复用唯一可信代理链；结果只可在内存转交受签名内部请求。
func ResolveVisitorAddress(remoteAddr, forwardedFor string, trustedProxyCIDRs []string) (string, error) {
	peer, err := privateNetworkPeer(remoteAddr, forwardedFor, trustedProxyCIDRs)
	if err != nil {
		return "", err
	}
	return peer.String(), nil
}

const admissionTokenPurpose = "nw-admission-v1"
const guardSessionPurpose = "nw-guard-session-v1"

// SignAdmissionPermit 对完整费用许可签名，token本身不进入签名输入。
func SignAdmissionPermit(key platform.SigningKey, permit platform.AdmissionPermit) (_ platform.AdmissionPermit, caught error) {
	defer try.Return(&caught)
	permit.Token = ""
	try.Check(validateAdmissionClaims(permit))
	token := try.Value(signGuardClaims(key, admissionTokenPurpose, permit))
	permit.Token = token
	return permit, nil
}

// VerifyAdmissionPermit 固定使用traffic-guard公钥与模型网关用途；不重新签发或续命。
// 调用方仍核对当前epoch、请求/主体归属和已消费许可事实。
func VerifyAdmissionPermit(anchors platform.TrustAnchors, token string) (_ platform.AdmissionPermit, caught error) {
	defer try.Return(&caught)
	var permit platform.AdmissionPermit
	try.Check(verifyGuardClaims(anchors, token, admissionTokenPurpose, &permit))
	try.RejectIf(permit.Token != "", platform.CodeUnauthenticated, false, "许可签名载荷不合法")
	try.Check(validateAdmissionClaims(permit))
	permit.Token = token
	return permit, nil
}

func validateAdmissionClaims(permit platform.AdmissionPermit) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(permit.Audience != "model-gateway" || permit.Action == "" || len(permit.Action) > 128 || !platform.ValidIdentifier(permit.AdmissionID) || !platform.ValidIdentifier(permit.RequestID) || !platform.ValidIdentifier(permit.SubjectID) || !platform.ValidIdentifier(permit.SessionBudgetScope) || !platform.ValidIdentifier(permit.NetworkBudgetScope) || !platform.ValidIdentifier(permit.DataEpoch), platform.CodeUnauthenticated, false, "费用许可声明不完整")
	expires, err := platform.ParseTimestamp(permit.ExpiresAt)
	try.RejectIf(err != nil || !expires.After(time.Now()) || expires.After(time.Now().Add(5*time.Minute)), platform.CodeUnauthenticated, false, "费用许可已到期或有效期超限")
	return nil
}

// SignGuardSession 签发至多十分钟的挑战通过证明；服务令牌不可充当此证明。
func SignGuardSession(key platform.SigningKey, claims platform.GuardSessionClaims) (string, error) {
	claims.Audience = "portal"
	if err := validateGuardSession(claims); err != nil {
		return "", err
	}
	return signGuardClaims(key, guardSessionPurpose, claims)
}

func VerifyGuardSession(anchors platform.TrustAnchors, token string) (_ platform.GuardSessionClaims, caught error) {
	defer try.Return(&caught)
	var claims platform.GuardSessionClaims
	try.Check(verifyGuardClaims(anchors, token, guardSessionPurpose, &claims))
	try.Check(validateGuardSession(claims))
	return claims, nil
}

func validateGuardSession(claims platform.GuardSessionClaims) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(claims.Audience != "portal" || !platform.ValidIdentifier(claims.SubjectID) || !platform.ValidIdentifier(claims.SessionID) || !platform.ValidIdentifier(claims.SiteID) || !platform.ValidIdentifier(claims.DataEpoch), platform.CodeUnauthenticated, false, "挑战通过证明声明不完整")
	expires, err := platform.ParseTimestamp(claims.ExpiresAt)
	try.RejectIf(err != nil || !expires.After(time.Now()) || expires.After(time.Now().Add(10*time.Minute)), platform.CodeUnauthenticated, false, "挑战通过证明已到期或有效期超限")
	return nil
}

func signGuardClaims(key platform.SigningKey, purpose string, claims any) (_ string, caught error) {
	defer try.Return(&caught)
	private, err := LoadSigningKey(key)
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "风控签名密钥不可用")
	header, err := platform.CanonicalJSON(map[string]string{"alg": algEdDSA, "kid": key.KeyID, "typ": purpose})
	try.Check(err)
	payload, err := platform.CanonicalJSON(claims)
	try.Check(err)
	input := base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(payload)
	return input + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(private, []byte(input))), nil
}

func verifyGuardClaims(anchors platform.TrustAnchors, token, purpose string, result any) (caught error) {
	defer try.Return(&caught)
	invalid := func() error {
		return platform.NewError(platform.CodeUnauthenticated, false, "风控凭证验签失败")
	}
	if len(token) > 8192 {
		return invalid()
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return invalid()
	}
	headerRaw, err := base64.RawURLEncoding.DecodeString(parts[0])
	try.Replace(err, invalid)
	var header struct {
		Alg   string `json:"alg"`
		KeyID string `json:"kid"`
		Type  string `json:"typ"`
	}
	decoder := json.NewDecoder(bytes.NewReader(headerRaw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&header) != nil || header.Alg != algEdDSA || header.Type != purpose || header.KeyID == "" {
		return invalid()
	}
	if decoder.Decode(new(any)) != io.EOF {
		return invalid()
	}
	public, err := base64.RawURLEncoding.DecodeString(anchors.ServiceKeyID("traffic-guard", header.KeyID))
	if err != nil || len(public) != ed25519.PublicKeySize {
		return invalid()
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || !ed25519.Verify(ed25519.PublicKey(public), []byte(parts[0]+"."+parts[1]), signature) {
		return invalid()
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	try.Replace(err, invalid)
	decoder = json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	if decoder.Decode(result) != nil || decoder.Decode(new(any)) != io.EOF {
		return invalid()
	}
	return nil
}
