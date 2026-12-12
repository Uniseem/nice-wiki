// Package lifecycle 实现服务配置加载、运行状态读取与进程模板。
//
// 各服务 main 只装配本域参数并调用 RunService，统一处理启动、信号和关闭。
package lifecycle

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	_ "time/tzdata"

	"golang.org/x/net/idna"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/audit"
	"nice-wiki/libs/platform/serviceauth"
	"nice-wiki/libs/platform/try"
)

// 退出码语义：0正常、1失败、2配置错误。
const (
	ExitOK          = 0
	ExitFailure     = 1
	ExitBadConfig   = 2
	shutdownGrace   = 30 * time.Second
	configErrFormat = "配置错误：输出errorCode后退出\n"
)

// RunService 统一加载配置和处理信号，单文件与分服务模式共用应用生命周期。
func RunService(spec platform.ServiceSpec) int {
	config, err := LoadServiceConfig(os.Args[1:], os.Environ())
	if err != nil {
		fmt.Fprint(os.Stderr, configErrFormat)
		return ExitBadConfig
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return RunConfiguredService(ctx, spec, config)
}

// RunConfiguredService 使用装配器提供的配置和生命周期，保留各模块的迁移、后台任务及关闭顺序。
func RunConfiguredService(parent context.Context, spec platform.ServiceSpec, config platform.ServiceConfig) int {
	if spec.BuildApplication == nil || spec.Module != config.Module {
		fmt.Fprint(os.Stderr, configErrFormat)
		return ExitBadConfig
	}
	ctx, stop := context.WithCancel(parent)
	defer stop()
	auditContext, stopAudit := context.WithCancel(context.WithoutCancel(ctx))
	defer stopAudit()
	if _, key, err := LoadServiceIdentity(config); err == nil {
		audit.Install(auditContext, config, key)
	}
	application, err := spec.BuildApplication(ctx, config)
	// 站点还没初始化时，依赖站点身份的服务先等着（每 3 秒重试），初始化一完成就能起来，不必靠进程守护反复重启。
	for err != nil && errorCodeOf(err) == platform.CodeNotFound && strings.Contains(messageOf(err), "尚未完成初始化") && ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return ExitOK
		case <-time.After(3 * time.Second):
		}
		application, err = spec.BuildApplication(ctx, config)
	}
	if err != nil {
		if ctx.Err() != nil {
			return ExitOK
		}
		fmt.Fprintf(os.Stderr, "装配失败，errorCode=%s %s\n", errorCodeOf(err), messageOf(err))
		return ExitFailure
	}
	hosted, hasBackground := application.(platform.BackgroundApplication)
	var tasks []platform.BackgroundTask
	if hasBackground {
		tasks = hosted.BackgroundTasks()
	}
	names := make(map[string]bool, len(tasks))
	for _, task := range tasks {
		if !platform.ValidIdentifier(task.Name) || names[task.Name] || task.Run == nil {
			fmt.Fprint(os.Stderr, "后台入口配置不合法\n")
			_ = shutdown(application)
			return ExitFailure
		}
		names[task.Name] = true
	}
	var background sync.WaitGroup
	backgroundDone := make(chan error, len(tasks))
	for _, task := range tasks {
		background.Add(1)
		go func(task platform.BackgroundTask) {
			defer background.Done()
			work := context.WithValue(ctx, recoveryTaskKey{}, recoveryTask{spec.Module, task.Name})
			result := task.Run(work)
			if ctx.Err() == nil {
				backgroundDone <- result
			}
		}(task)
	}
	// 共享一个30秒关闭预算；后台仍可能写库时不先关闭业务句柄。
	finish := func(code int) int {
		stop()
		closeCtx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
		defer cancel()
		if hasBackground {
			if err := hosted.Drain(closeCtx); err != nil {
				fmt.Fprintf(os.Stderr, "停止入口失败，errorCode=%s\n", errorCodeOf(err))
				return ExitFailure
			}
		}
		stopped := make(chan struct{})
		go func() { background.Wait(); close(stopped) }()
		select {
		case <-stopped:
		case <-closeCtx.Done():
			fmt.Fprint(os.Stderr, "后台任务未在关闭期限内停止，保留恢复决定\n")
			return ExitFailure
		}
		if err := application.Shutdown(closeCtx); err != nil {
			fmt.Fprintf(os.Stderr, "关闭失败，errorCode=%s\n", errorCodeOf(err))
			return ExitFailure
		}
		return code
	}
	serveDone := make(chan error, 1)
	go func() { serveDone <- application.Serve(ctx) }()
	select {
	case err := <-serveDone:
		if ctx.Err() != nil {
			return finish(ExitOK)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "运行失败，errorCode=%s %s\n", errorCodeOf(err), messageOf(err))
		}
		return finish(ExitFailure)
	case err := <-backgroundDone:
		if ctx.Err() != nil {
			return finish(ExitOK)
		}
		fmt.Fprintf(os.Stderr, "后台入口提前结束，errorCode=%s %s\n", errorCodeOf(err), messageOf(err))
		return finish(ExitFailure)
	case <-ctx.Done():
		fmt.Fprint(os.Stderr, "收到停止信号，开始安全关闭\n")
		return finish(ExitOK)
	}
}

// Service 将模块的具体应用工厂接到统一生命周期。
func Service[A platform.Application](module string, build func(context.Context, platform.ServiceConfig) (A, error)) platform.ServiceSpec {
	return platform.ServiceSpec{Module: module, BuildApplication: func(ctx context.Context, config platform.ServiceConfig) (platform.Application, error) {
		return build(ctx, config)
	}}
}

// shutdown 以30秒上限安全关闭；超时或失败由调用方决定退出码。
func shutdown(application platform.Application) error {
	ctx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
	defer cancel()
	return application.Shutdown(ctx)
}

// messageOf 只取登记错误里的固定中文说明，不含密钥或请求内容。
func messageOf(err error) string {
	var libErr *platform.Error
	if errors.As(err, &libErr) {
		return libErr.Message
	}
	return ""
}

func errorCodeOf(err error) string {
	var libErr *platform.Error
	if errors.As(err, &libErr) {
		return libErr.Code
	}
	return platform.CodeInternal
}

// LoadServiceIdentity 是各域共用的启动身份加载边界，不读取业务配置或模型密钥。
func LoadServiceIdentity(config platform.ServiceConfig) (_ platform.TrustAnchors, _ platform.SigningKey, caught error) {
	defer try.Return(&caught)
	var anchors platform.TrustAnchors
	var key platform.SigningKey
	if err := readIdentityConfig(config.TrustAnchorRef, &anchors); err != nil {
		return anchors, key, err
	}
	if err := readIdentityConfig(config.SigningKeyRef, &key); err != nil {
		return anchors, key, err
	}
	try.RejectIf(len(anchors.Services) == 0 || key.KeyID == "" || !filepath.IsAbs(key.PrivateKeyRef), platform.CodeIntegrityError, false, "服务身份材料不完整")
	private := try.Value(serviceauth.LoadSigningKey(key))
	public, err := base64.RawURLEncoding.DecodeString(anchors.ServiceKeyID(config.Module, key.KeyID))
	try.RejectIf(err != nil || !bytes.Equal(public, private.Public().(ed25519.PublicKey)), platform.CodeIntegrityError, false, "服务签名身份与本站信任锚不一致")
	return anchors, key, nil
}

func readIdentityConfig(ref string, target any) (caught error) {
	defer try.Return(&caught)
	file, err := os.Open(ref)
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, false, "服务身份材料不可读")
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, (1<<20)+1))
	try.RejectIf(err != nil || len(raw) > 1<<20, platform.CodeIntegrityError, false, "服务身份材料超过预算")
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	try.RejectIf(decoder.Decode(target) != nil, platform.CodeIntegrityError, false, "服务身份材料结构不合法")
	try.RejectIf(decoder.Decode(new(any)) != io.EOF, platform.CodeIntegrityError, false, "服务身份材料含额外数据")
	return nil
}

// LoadPortalDelegation 只给Portal装配独立委托私钥，不授予普通域代签能力。
func LoadPortalDelegation(config platform.ServiceConfig, anchors platform.TrustAnchors) (_ platform.SigningKey, caught error) {
	defer try.Return(&caught)
	try.RejectIf(config.Module != "portal", platform.CodeForbidden, false, "只有Portal可加载用户委托签名身份")
	var key platform.SigningKey
	if err := readIdentityConfig(config.DelegationKeyRef, &key); err != nil {
		return key, err
	}
	try.RejectIf(key.KeyID == "" || !filepath.IsAbs(key.PrivateKeyRef), platform.CodeIntegrityError, false, "委托签名身份材料不完整")
	private := try.Value(serviceauth.LoadSigningKey(key))
	public, err := base64.RawURLEncoding.DecodeString(anchors.DelegationKeyID(key.KeyID))
	try.RejectIf(err != nil || !bytes.Equal(public, private.Public().(ed25519.PublicKey)), platform.CodeIntegrityError, false, "委托签名身份与本站信任锚不一致")
	return key, nil
}

// LoadBudgetKey 装配 portal 与 traffic-guard 共用的匿名预算密钥；它独立于可轮换的服务签名密钥，没有配置时返回空密钥。
func LoadBudgetKey(config platform.ServiceConfig) (_ platform.SigningKey, caught error) {
	defer try.Return(&caught)
	var key platform.SigningKey
	if config.BudgetKeyRef == "" {
		return key, nil
	}
	try.Check(readIdentityConfig(config.BudgetKeyRef, &key))
	try.RejectIf(key.KeyID == "" || !filepath.IsAbs(key.PrivateKeyRef), platform.CodeIntegrityError, false, "预算密钥材料不完整")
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

// 命令行与环境变量约定。
const (
	envPrefix       = "NW_"
	defaultListen   = "127.0.0.1:8080"
	maxDependencies = 32
)

// LoadServiceConfig 按CLI>env>文件>内置默认加载并严格校验服务配置：
// 只接受--config/--data-dir/--listen与NW_前缀环境变量；配置文件
// 拒绝未知字段；secret只保存引用路径，不读入日志。
func LoadServiceConfig(args []string, env []string) (_ platform.ServiceConfig, caught error) {
	defer try.Return(&caught)
	flags, err := parseFlags(args)
	try.Check(err)
	config := platform.ServiceConfig{
		Listen:       defaultListen,
		Dependencies: map[string]string{},
	}
	if flags.configPath != "" {
		try.Check(loadConfigFile(flags.configPath, &config))
	}
	if config.Dependencies == nil {
		config.Dependencies = map[string]string{}
	}
	try.Check(applyEnv(env, &config))
	applyFlags(flags, &config)
	if config.ReportingTimeZone != "" {
		try.RejectIf(config.Module != "analytics" || config.ReportingTimeZone == "Local", platform.CodeValidation, false, "报表时区只供统计域可信部署配置且不能使用宿主本地时区")
		if _, err := time.LoadLocation(config.ReportingTimeZone); err != nil {
			return platform.ServiceConfig{}, platform.NewError(platform.CodeValidation, false, "报表时区必须为有效IANA名称")
		}
	}
	// 旧版允许空的 Git 配置。现有服务均不接收 Git 凭据或主机列表。
	try.RejectIf(len(config.GitCredentialRefs) != 0 || len(config.AllowedGitHosts) != 0, platform.CodeValidation, false, "当前服务不支持备份 Git 配置")
	if config.PublicBaseURL != "" {
		config.PublicBaseURL, err = NormalizePublicURL(config.PublicBaseURL, config.AllowLocalHTTP)
		try.Check(err)
	}
	try.Check(validateConfig(config))
	return config, nil
}

// NormalizePublicURL 规范受信部署地址：IDNA Lookup、HTTPS与显式本地HTTP。
// 保留部署basePath，拒绝带凭据、查询、片段、控制字符、连续斜杠或路径穿越的地址。
func NormalizePublicURL(raw string, allowLocalHTTP bool) (string, error) {
	invalid := func() (string, error) {
		return "", platform.NewError(platform.CodeValidation, false, "公开地址不合法")
	}
	if strings.ContainsAny(raw, "\x00\r\n\t\\") {
		return invalid()
	}
	u, err := url.Parse(raw)
	if err != nil || !u.IsAbs() || u.Opaque != "" || u.Hostname() == "" || u.User != nil || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" || strings.Contains(raw, "#") {
		return invalid()
	}
	if strings.Contains(u.Path, "//") || strings.Contains(u.RawPath, "//") {
		return invalid()
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	local := host == "localhost"
	ip := net.ParseIP(host)
	if ip != nil {
		host = ip.String()
		local = ip.IsLoopback()
	} else {
		host, err = idna.Lookup.ToASCII(host)
		if err != nil || host == "" || len(host) > 253 {
			return invalid()
		}
	}
	u.Scheme = strings.ToLower(u.Scheme)
	if u.Scheme != "https" && !(u.Scheme == "http" && allowLocalHTTP && local) {
		return invalid()
	}
	port := u.Port()
	if port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return invalid()
		}
		port = strconv.Itoa(n)
		if (u.Scheme == "https" && n == 443) || (u.Scheme == "http" && n == 80) {
			port = ""
		}
	}
	if port != "" {
		u.Host = net.JoinHostPort(host, port)
	} else if ip != nil && ip.To4() == nil {
		u.Host = "[" + host + "]"
	} else {
		u.Host = host
	}
	for _, segment := range strings.Split(u.EscapedPath(), "/") {
		decoded, err := url.PathUnescape(segment)
		if err != nil || decoded == "." || decoded == ".." || strings.ContainsAny(decoded, "/\\\x00\r\n") {
			return invalid()
		}
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = strings.TrimRight(u.RawPath, "/")
	return u.String(), nil
}

// CanonicalPublicOrigin 从已经通过部署边界校验的规范地址提取Origin。
func CanonicalPublicOrigin(publicBaseURL string) (string, error) {
	u, err := url.Parse(publicBaseURL)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil {
		return "", platform.NewError(platform.CodeValidation, false, "可信公开地址缺少Origin")
	}
	return u.Scheme + "://" + u.Host, nil
}

// ValidatePrivatePath 在打开私有权威前拒绝目录链链接、特殊文件及硬链接文件。
// allowMissing只允许首次创建时尚不存在的尾部，不改变现有文件的类型要求。
func ValidatePrivatePath(path, kind string, allowMissing bool) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(!filepath.IsAbs(path) || (kind != "directory" && kind != "regular-file"), platform.CodeValidation, false, "私有路径声明不合法")
	for _, part := range strings.Split(path, string(filepath.Separator)) {
		try.RejectIf(part == "." || part == "..", platform.CodeIntegrityError, false, "私有路径含相对跳转")
	}
	clean := filepath.Clean(path)
	volume := filepath.VolumeName(clean)
	current := volume + string(filepath.Separator)
	try.RejectIf(clean == current && kind == "regular-file", platform.CodeIntegrityError, false, "根目录不能作为私有权威文件")
	parts := strings.Split(strings.TrimPrefix(clean, current), string(filepath.Separator))
	if clean == current {
		parts = nil
	}
	for index, part := range parts {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if os.IsNotExist(err) && allowMissing {
			return nil
		}
		try.RejectIf(err != nil, platform.CodeIntegrityError, false, "私有权威路径不可读取")
		try.RejectIf(info.Mode()&os.ModeSymlink != 0, platform.CodeIntegrityError, false, "私有权威路径包含符号链接")
		leaf := index == len(parts)-1
		if !leaf || kind == "directory" {
			try.RejectIf(!info.IsDir(), platform.CodeIntegrityError, false, "私有目录链包含非目录")
		} else {
			try.RejectIf(!info.Mode().IsRegular(), platform.CodeIntegrityError, false, "私有权威不是正规文件")
			try.Check(checkSingleFileLink(current, info))
		}
	}
	return nil
}

type flagSet struct {
	configPath string
	dataDir    string
	listen     string
}

// parseFlags 只接受--config/--data-dir/--listen，未知参数拒绝。
func parseFlags(args []string) (flagSet, error) {
	var flags flagSet
	for i := 0; i < len(args); i++ {
		name, value, hasValue := splitFlag(args[i])
		consume := func() (string, error) {
			if hasValue {
				return value, nil
			}
			if i+1 >= len(args) {
				return "", platform.NewError(platform.CodeValidation, false, "参数缺少取值 %s", name)
			}
			i++
			return args[i], nil
		}
		switch name {
		case "--config":
			next, err := consume()
			if err != nil {
				return flags, err
			}
			flags.configPath = next
		case "--data-dir":
			next, err := consume()
			if err != nil {
				return flags, err
			}
			flags.dataDir = next
		case "--listen":
			next, err := consume()
			if err != nil {
				return flags, err
			}
			flags.listen = next
		default:
			return flags, platform.NewError(platform.CodeValidation, false, "未知命令行参数")
		}
	}
	return flags, nil
}

func splitFlag(arg string) (name, value string, hasValue bool) {
	if idx := strings.Index(arg, "="); idx >= 0 {
		return arg[:idx], arg[idx+1:], true
	}
	return arg, "", false
}

// loadConfigFile 读取JSON配置文件；未知字段一律拒绝。
func loadConfigFile(path string, config *platform.ServiceConfig) (caught error) {
	defer try.Return(&caught)
	raw, err := os.ReadFile(path)
	try.RejectIf(err != nil, platform.CodeValidation, false, "配置文件不可读")
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	try.RejectIf(decoder.Decode(config) != nil, platform.CodeValidation, false, "配置文件包含未知字段或格式不合法")
	return nil
}

// applyEnv 只读取NW_前缀环境变量；依赖地址形如NW_DEP_<SLUG>。
func applyEnv(env []string, config *platform.ServiceConfig) error {
	for _, entry := range env {
		name, value, found := strings.Cut(entry, "=")
		if !found || !strings.HasPrefix(name, envPrefix) {
			continue
		}
		key := strings.TrimPrefix(name, envPrefix)
		switch key {
		case "MODULE":
			config.Module = value
		case "LISTEN":
			config.Listen = value
		case "DATA_DIR":
			config.DataRoot = value
		case "TRUST_ANCHOR_REF":
			config.TrustAnchorRef = value
		case "SIGNING_KEY_REF":
			config.SigningKeyRef = value
		case "DELEGATION_KEY_REF":
			config.DelegationKeyRef = value
		case "MASTER_KEY_REF":
			config.MasterKeyRef = value
		case "BUDGET_KEY_REF":
			config.BudgetKeyRef = value
		case "PUBLIC_BASE_URL":
			config.PublicBaseURL = value
		case "TRUSTED_PROXY_CIDRS":
			config.TrustedProxyCIDRs = nil
			if value != "" {
				for _, cidr := range strings.Split(value, ",") {
					config.TrustedProxyCIDRs = append(config.TrustedProxyCIDRs, strings.TrimSpace(cidr))
				}
			}
		case "ALLOW_LOCAL_HTTP":
			allowed, err := strconv.ParseBool(value)
			if err != nil {
				return platform.NewError(platform.CodeValidation, false, "本地HTTP开关必须为布尔值")
			}
			config.AllowLocalHTTP = allowed
		default:
			if slug, ok := strings.CutPrefix(key, "DEP_"); ok && value != "" {
				config.Dependencies[strings.ToLower(slug)] = value
			}
		}
	}
	return nil
}

func applyFlags(flags flagSet, config *platform.ServiceConfig) {
	if flags.dataDir != "" {
		config.DataRoot = flags.dataDir
	}
	if flags.listen != "" {
		config.Listen = flags.listen
	}
}

// ValidateTrustedProxyCIDRs 核对分服务和单文件启动使用的可信代理网段。
func ValidateTrustedProxyCIDRs(cidrs []string) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(len(cidrs) > 32, platform.CodeValidation, false, "可信代理网段数量超限")
	for _, cidr := range cidrs {
		prefix, err := netip.ParsePrefix(cidr)
		try.RejectIf(err != nil || prefix != prefix.Masked() || prefix.Addr().Is4In6(), platform.CodeValidation, false, "可信代理必须为规范IP网段")
	}
	return nil
}

// validateConfig 校验端口、数据根、依赖地址与secret引用。
func validateConfig(config platform.ServiceConfig) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(config.Module == "", platform.CodeValidation, false, "缺少服务slug")
	if _, err := splitListen(config.Listen); err != nil {
		return err
	}
	try.RejectIf(!filepath.IsAbs(config.DataRoot), platform.CodeValidation, false, "数据根必须为绝对路径")
	try.RejectIf(config.TrustAnchorRef == "" || config.SigningKeyRef == "", platform.CodeValidation, false, "缺少公钥表或私钥引用")
	try.RejectIf(config.DelegationKeyRef != "" && !filepath.IsAbs(config.DelegationKeyRef), platform.CodeValidation, false, "委托私钥引用必须为绝对路径")
	try.RejectIf(config.BudgetKeyRef != "" && !filepath.IsAbs(config.BudgetKeyRef), platform.CodeValidation, false, "预算密钥引用必须为绝对路径")
	try.RejectIf(config.MasterKeyRef != "" && !filepath.IsAbs(config.MasterKeyRef), platform.CodeValidation, false, "主密钥引用必须为绝对路径")
	try.RejectIf(len(config.Dependencies) > maxDependencies, platform.CodeValidation, false, "依赖地址数量超限")
	try.Check(ValidateTrustedProxyCIDRs(config.TrustedProxyCIDRs))
	for slug, raw := range config.Dependencies {
		try.RejectIf(slug == "", platform.CodeValidation, false, "依赖slug不能为空")
		parsed, err := url.Parse(raw)
		try.RejectIf(err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "", platform.CodeValidation, false, "依赖地址不合法")
		try.RejectIf(parsed.User != nil, platform.CodeValidation, false, "依赖地址不得包含URL凭证")
	}

	return nil
}

// splitListen 校验host:port并返回端口。
func splitListen(listen string) (_ int, caught error) {
	defer try.Return(&caught)
	_, portText, found := strings.Cut(listen, ":")
	try.RejectIf(!found, platform.CodeValidation, false, "监听地址必须为host:port")
	port, err := strconv.Atoi(portText)
	try.RejectIf(err != nil || port < 1 || port > 65535, platform.CodeValidation, false, "监听端口不合法")
	return port, nil
}

// EnsureDataLayout 建立业务、控制和恢复目录，不打开服务私有存储。
func EnsureDataLayout(dataRoot string) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(!filepath.IsAbs(dataRoot), platform.CodeValidation, false, "数据根必须为绝对路径")
	for _, name := range [...]string{"active", "control", "restore"} {
		try.RejectIf(os.MkdirAll(filepath.Join(dataRoot, name), 0o700) != nil, platform.CodeInternal, false, "建立本域数据目录失败")
	}
	return nil
}

// EnsurePrivateDataLayout 在建目录前后分别核对私有路径。
func EnsurePrivateDataLayout(dataRoot string) (caught error) {
	defer try.Return(&caught)
	for _, name := range []string{"active", "control", "restore"} {
		path := filepath.Join(dataRoot, name)
		try.Check(ValidatePrivatePath(path, "directory", true))
		try.RejectIf(os.MkdirAll(path, 0o700) != nil, platform.CodeInternal, false, "建立本域数据目录失败")
		try.Check(ValidatePrivatePath(path, "directory", false))
	}
	return nil
}
