package lifecycle

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"io"
	"os"
	"path/filepath"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/serviceauth"
)

// LoadServiceIdentity 是各域共用的启动身份加载边界，不读取业务配置或模型密钥。
func LoadServiceIdentity(config platform.ServiceConfig) (platform.TrustAnchors, platform.SigningKey, error) {
	var anchors platform.TrustAnchors
	var key platform.SigningKey
	if err := readIdentityConfig(config.TrustAnchorRef, &anchors); err != nil {
		return anchors, key, err
	}
	if err := readIdentityConfig(config.SigningKeyRef, &key); err != nil {
		return anchors, key, err
	}
	if len(anchors.Services) == 0 || key.KeyID == "" || !filepath.IsAbs(key.PrivateKeyRef) {
		return platform.TrustAnchors{}, platform.SigningKey{}, platform.NewError(platform.CodeIntegrityError, false, "服务身份材料不完整")
	}
	private, err := serviceauth.LoadSigningKey(key)
	if err != nil {
		return platform.TrustAnchors{}, platform.SigningKey{}, err
	}
	public, err := base64.RawURLEncoding.DecodeString(anchors.ServiceKeyID(config.Module, key.KeyID))
	if err != nil || !bytes.Equal(public, private.Public().(ed25519.PublicKey)) {
		return platform.TrustAnchors{}, platform.SigningKey{}, platform.NewError(platform.CodeIntegrityError, false, "服务签名身份与本站信任锚不一致")
	}
	return anchors, key, nil
}

func readIdentityConfig(ref string, target any) error {
	file, err := os.Open(ref)
	if err != nil {
		return platform.NewError(platform.CodeDependencyUnavailable, false, "服务身份材料不可读")
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, (1<<20)+1))
	if err != nil || len(raw) > 1<<20 {
		return platform.NewError(platform.CodeIntegrityError, false, "服务身份材料超过预算")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return platform.NewError(platform.CodeIntegrityError, false, "服务身份材料结构不合法")
	}
	if decoder.Decode(new(any)) != io.EOF {
		return platform.NewError(platform.CodeIntegrityError, false, "服务身份材料含额外数据")
	}
	return nil
}

// LoadPortalDelegation 只给Portal装配独立委托私钥，不授予普通域代签能力。
func LoadPortalDelegation(config platform.ServiceConfig, anchors platform.TrustAnchors) (platform.SigningKey, error) {
	if config.Module != "portal" {
		return platform.SigningKey{}, platform.NewError(platform.CodeForbidden, false, "只有Portal可加载用户委托签名身份")
	}
	var key platform.SigningKey
	if err := readIdentityConfig(config.DelegationKeyRef, &key); err != nil {
		return key, err
	}
	if key.KeyID == "" || !filepath.IsAbs(key.PrivateKeyRef) {
		return platform.SigningKey{}, platform.NewError(platform.CodeIntegrityError, false, "委托签名身份材料不完整")
	}
	private, err := serviceauth.LoadSigningKey(key)
	if err != nil {
		return platform.SigningKey{}, err
	}
	public, err := base64.RawURLEncoding.DecodeString(anchors.DelegationKeyID(key.KeyID))
	if err != nil || !bytes.Equal(public, private.Public().(ed25519.PublicKey)) {
		return platform.SigningKey{}, platform.NewError(platform.CodeIntegrityError, false, "委托签名身份与本站信任锚不一致")
	}
	return key, nil
}

// LoadBudgetKey 装配 portal 与 traffic-guard 共用的匿名预算密钥；它独立于可轮换的服务签名密钥，没有配置时返回空密钥。
func LoadBudgetKey(config platform.ServiceConfig) (platform.SigningKey, error) {
	var key platform.SigningKey
	if config.BudgetKeyRef == "" {
		return key, nil
	}
	if err := readIdentityConfig(config.BudgetKeyRef, &key); err != nil {
		return platform.SigningKey{}, err
	}
	if key.KeyID == "" || !filepath.IsAbs(key.PrivateKeyRef) {
		return platform.SigningKey{}, platform.NewError(platform.CodeIntegrityError, false, "预算密钥材料不完整")
	}
	if _, err := serviceauth.LoadSigningKey(key); err != nil {
		return platform.SigningKey{}, err
	}
	return key, nil
}

// LoadServiceReferences 读取分服务启动使用的信任锚和签名引用。
// 保留依赖未就绪的错误语义，调用方仍负责本域身份匹配。
func LoadServiceReferences(config platform.ServiceConfig) (platform.TrustAnchors, platform.SigningKey, error) {
	anchors, err := LoadTrustAnchors(config.TrustAnchorRef)
	if err != nil {
		return anchors, platform.SigningKey{}, err
	}
	key, err := LoadSigningReference(config.SigningKeyRef)
	return anchors, key, err
}

// LoadTrustAnchors 校验服务公钥表，缺失时保留可重试的启动错误。
func LoadTrustAnchors(ref string) (platform.TrustAnchors, error) {
	raw, err := os.ReadFile(ref)
	if err != nil {
		return platform.TrustAnchors{}, platform.NewError(platform.CodeDependencyUnavailable, true, "服务身份信任锚不可读")
	}
	var anchors platform.TrustAnchors
	if err := json.Unmarshal(raw, &anchors); err != nil || len(anchors.Services) == 0 {
		return platform.TrustAnchors{}, platform.NewError(platform.CodeDependencyUnavailable, true, "服务身份信任锚不合法")
	}
	return anchors, nil
}

// LoadSigningReference 验证引用与私钥，私钥字节只驻留在鉴权缓存内。
func LoadSigningReference(ref string) (platform.SigningKey, error) {
	raw, err := os.ReadFile(ref)
	if err != nil {
		return platform.SigningKey{}, platform.NewError(platform.CodeDependencyUnavailable, true, "服务签名密钥引用不可读")
	}
	var key platform.SigningKey
	if err := json.Unmarshal(raw, &key); err != nil || key.KeyID == "" || !filepath.IsAbs(key.PrivateKeyRef) {
		return platform.SigningKey{}, platform.NewError(platform.CodeDependencyUnavailable, true, "服务签名密钥引用不合法")
	}
	if _, err := serviceauth.LoadSigningKey(key); err != nil {
		return platform.SigningKey{}, platform.NewError(platform.CodeDependencyUnavailable, true, "服务签名私钥不可用")
	}
	return key, nil
}
