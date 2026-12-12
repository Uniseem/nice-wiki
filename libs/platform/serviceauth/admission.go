package serviceauth

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"io"
	"strings"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
)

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
