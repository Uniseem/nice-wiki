// Package lifecycle 实现服务配置加载、运行状态读取与进程模板。
//
// 各服务 main 只装配本域参数并调用 RunService，统一处理启动、信号和关闭。
package lifecycle

import (
	"bytes"
	"encoding/json"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"

	"golang.org/x/net/idna"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
)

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
