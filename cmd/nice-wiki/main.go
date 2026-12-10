// nice-wiki 把单站点的业务模块装配为一个可执行文件。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/maintenance"
	"nice-wiki/libs/platform/privatehttp"
	"nice-wiki/modules/agent"
	"nice-wiki/modules/analytics"
	"nice-wiki/modules/content"
	"nice-wiki/modules/data-protection"
	"nice-wiki/modules/identity"
	"nice-wiki/modules/jobs"
	"nice-wiki/modules/knowledge"
	"nice-wiki/modules/localization"
	"nice-wiki/modules/media"
	"nice-wiki/modules/memory"
	"nice-wiki/modules/model-gateway"
	"nice-wiki/modules/portal"
	"nice-wiki/modules/public-site"
	"nice-wiki/modules/qa"
	"nice-wiki/modules/site-config"
	"nice-wiki/modules/traffic-guard"
)

var bootstrapServices = []platform.ServiceSpec{siteconfig.Service(), identity.Service(), jobs.Service(), trafficguard.Service()}
var siteServices = []platform.ServiceSpec{
	media.Service(), localization.Service(), content.Service(), publicsite.Service(), modelgateway.Service(), knowledge.Service(),
	memory.Service(), analytics.Service(), dataprotection.Service(), agent.Service(), qa.Service(), portal.Service(),
}

func main() {
	if handled, err := hermesSandboxChild(os.Args[1:]); handled {
		if err != nil {
			fmt.Fprintln(os.Stderr, "Hermes 隔离进程启动失败")
			os.Exit(lifecycle.ExitFailure)
		}
		return
	}
	if handled, err := knowledge.RunParserChild(); handled {
		if err != nil {
			os.Exit(lifecycle.ExitFailure)
		}
		return
	}
	code := start(os.Args[1:])
	if code == lifecycle.ExitForRestore {
		executable, err := os.Executable()
		if err == nil {
			err = syscall.Exec(executable, os.Args, os.Environ())
		}
		fmt.Fprintf(os.Stderr, "恢复后重启失败：%v\n", err)
		code = lifecycle.ExitFailure
	}
	os.Exit(code)
}

func start(args []string) int {
	flags := flag.NewFlagSet("nice-wiki", flag.ContinueOnError)
	settings := settings{}
	flags.StringVar(&settings.listen, "listen", "127.0.0.1:8080", "公开 HTTP 监听地址")
	flags.StringVar(&settings.directory, "data-dir", "nice-wiki-data", "站点数据库、正文与密钥目录")
	flags.StringVar(&settings.publicURL, "public-url", "", "访客使用的站点 URL，反向代理时填外部 HTTPS 地址")
	flags.Func("trusted-proxy-cidr", "可信反向代理的网段，可以重复指定", func(cidr string) error {
		settings.trustedProxyCIDRs = append(settings.trustedProxyCIDRs, cidr)
		return nil
	})
	flags.BoolVar(&settings.localHTTP, "allow-local-http", false, "允许回环 HTTP 供应方和开发 URL")
	flags.StringVar(&settings.mcpManifest, "mcp-deployment-manifest", "", "外部 MCP 可编辑部署文件的私有清单")
	flags.StringVar(&settings.hermesConfig, "hermes-config", "", "Hermes 维护账号与模型的私有配置文件")
	pack := flags.String("pack-theme", "", "将主题作者目录校验并打成 zip")
	catalog := flags.String("build-theme-market", "", "将市场 entries 目录构建成静态市场")
	themeOutput := flags.String("theme-output", "", "主题 zip 或静态市场的输出路径")
	licenses := flags.Bool("licenses", false, "输出内嵌运行时许可")
	archive := flags.String("restore-archive", "", "将 tar.gz 备份解包到一个新数据目录后退出")
	restoreSecrets := flags.String("restore-secrets-dir", "", "无密钥归档对应的原站点密钥目录")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return lifecycle.ExitOK
		}
		return lifecycle.ExitBadConfig
	}
	if flags.NArg() != 0 {
		flags.Usage()
		return lifecycle.ExitBadConfig
	}
	if *pack != "" || *catalog != "" {
		if *themeOutput == "" || (*pack != "" && *catalog != "") {
			fmt.Fprintln(os.Stderr, "请选择一种主题命令并填 --theme-output")
			return lifecycle.ExitBadConfig
		}
		var err error
		if *pack != "" {
			err = packTheme(*pack, *themeOutput)
		} else {
			err = buildThemeCatalog(*catalog, *themeOutput)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return lifecycle.ExitFailure
		}
		return lifecycle.ExitOK
	}
	if *licenses {
		if err := printLicenses(os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return lifecycle.ExitFailure
		}
		return lifecycle.ExitOK
	}
	if *archive != "" {
		if err := restoreArchive(*archive, settings.directory, *restoreSecrets); err != nil {
			fmt.Fprintln(os.Stderr, "恢复备份失败：", err)
			return lifecycle.ExitFailure
		}
		fmt.Fprintln(os.Stdout, "备份已恢复到", settings.directory)
		return lifecycle.ExitOK
	}
	if err := settings.normalize(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return lifecycle.ExitBadConfig
	}
	lock, err := lockDirectory(settings.directory)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return lifecycle.ExitFailure
	}
	defer lock.Close()

	modules := make([]string, 0, len(bootstrapServices)+len(siteServices))
	for _, spec := range append(append([]platform.ServiceSpec(nil), bootstrapServices...), siteServices...) {
		modules = append(modules, spec.Module)
	}
	configs, err := settings.configure(modules)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return lifecycle.ExitFailure
	}
	network := privatehttp.Install(modules)
	defer network.Close()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	mailbox, store, err := openMaintenance(settings.directory)
	if err != nil {
		fmt.Fprintln(os.Stderr, "维护信箱不可用")
		return lifecycle.ExitFailure
	}
	defer mailbox.Close()
	defer maintenance.Install(store)()
	console, removeConsole := maintenance.InstallConsole(store, settings.hermesConfig != "")
	defer removeConsole()
	counting, stopCounting := context.WithCancel(context.WithoutCancel(ctx))
	countsDone := make(chan struct{})
	go func() {
		defer close(countsDone)
		store.FlushVisitorLoop(counting)
	}()
	defer func() { stopCounting(); <-countsDone }()
	if settings.hermesConfig != "" {
		config, err := validateMaintenance(settings)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return lifecycle.ExitBadConfig
		}
		directory, err := prepareHermes(settings.directory)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return lifecycle.ExitFailure
		}
		work, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			superviseHermes(work, settings, config, store, console, directory)
		}()
		defer func() { cancel(); <-done }()
	}
	fmt.Fprintf(os.Stderr, "nice-wiki 启动，公开地址 %s\n", settings.publicURL)
	return runModules(ctx, network, configs)
}

type settings struct {
	listen, directory, publicURL string
	hermesConfig                 string
	mcpManifest                  string
	trustedProxyCIDRs            []string
	localHTTP                    bool
}

func (s *settings) normalize() error {
	if err := lifecycle.ValidateTrustedProxyCIDRs(s.trustedProxyCIDRs); err != nil {
		return err
	}
	host, _, err := net.SplitHostPort(s.listen)
	if err != nil {
		return errors.New("监听地址应包含主机和端口")
	}
	if s.publicURL == "" {
		if host == "" || host == "0.0.0.0" || host == "::" {
			return errors.New("请为对外监听指定公开站点 URL")
		}
		s.publicURL = "http://" + s.listen
	}
	allowLoopback := strings.HasPrefix(s.publicURL, "http://")
	s.publicURL, err = lifecycle.NormalizePublicURL(s.publicURL, allowLoopback)
	if err != nil {
		return err
	}
	s.localHTTP = s.localHTTP || allowLoopback
	root, err := filepath.Abs(s.directory)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		return err
	}
	s.directory, err = filepath.EvalSymlinks(root)
	return err
}

type moduleExit struct {
	name string
	code int
}

func runModules(parent context.Context, network *privatehttp.Network, configs map[string]platform.ServiceConfig) int {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	done := make(chan moduleExit, len(configs))
	started := 0
	launch := func(spec platform.ServiceSpec) {
		started++
		go func() {
			done <- moduleExit{spec.Module, lifecycle.RunConfiguredService(ctx, spec, configs[spec.Module])}
		}()
	}
	finish := func(first moduleExit) int {
		cancel()
		code := first.code
		if first.name != "" {
			fmt.Fprintf(os.Stderr, "模块 %s 退出，状态 %d\n", first.name, first.code)
			started--
		}
		for range started {
			exit := <-done
			if exit.code != lifecycle.ExitOK && (code == lifecycle.ExitOK || exit.code == lifecycle.ExitForRestore) {
				code = exit.code
			}
		}
		return code
	}
	for _, spec := range bootstrapServices {
		launch(spec)
		select {
		case <-network.Ready(spec.Module):
		case first := <-done:
			return finish(first)
		case <-ctx.Done():
			return finish(moduleExit{})
		}
	}
	// 注册和初始化由入口承接。依赖站点身份的模块会在初始化后就绪。
	for _, spec := range siteServices {
		if spec.Module != "portal" {
			launch(spec)
		}
	}
	launch(portal.Service())
	for _, spec := range siteServices {
		if spec.Module == "portal" {
			continue
		}
		select {
		case <-network.Ready(spec.Module):
		case first := <-done:
			return finish(first)
		case <-ctx.Done():
			return finish(moduleExit{})
		}
	}
	select {
	case first := <-done:
		return finish(first)
	case <-ctx.Done():
		return finish(moduleExit{})
	}
}

func printLicenses(w io.Writer) error { return writeLicenses(w, bundle()) }
