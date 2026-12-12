// Package transport 实现 public-site 的 HTTP 生命周期与匿名状态端点。
// 未绑定的业务路由不在这里用占位结果冒充成功。
package transport

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/apivalidate"
	"nice-wiki/libs/platform/httpservice"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/privatehttp"
	"nice-wiki/libs/platform/problem"
	"nice-wiki/libs/platform/try"
	publicsite "nice-wiki/modules/public-site/internal"
	"nice-wiki/modules/public-site/internal/gen"
)

const (
	moduleName  = "public-site"
	readyBudget = 1500 * time.Millisecond
)

const (
	stateReady int32 = iota
	stateDraining
	stateClosed
)

// Application 是本域内部运行容器，不作为 HTTP DTO 序列化。
type Application struct {
	config              platform.ServiceConfig
	runtime             platform.SiteConfigClient
	openedEpoch         platform.Identifier
	journalRecovered    bool
	restoreControlReady bool
	businessReady       bool
	state               atomic.Int32
	serveStarted        atomic.Bool
	shutdownOnce        sync.Once
	shutdownErr         error
	httpServer          *http.Server
}

// NewApplication 创建尚未监听的容器。businessReady 只有全部处理函数、
// journal 与后台循环都接入后才能为 true。
func NewApplication(config platform.ServiceConfig, runtime platform.SiteConfigClient, openedEpoch platform.Identifier, journalRecovered, restoreControlReady, businessReady bool) *Application {
	application := &Application{
		config:              config,
		runtime:             runtime,
		openedEpoch:         openedEpoch,
		journalRecovered:    journalRecovered,
		restoreControlReady: restoreControlReady,
		businessReady:       businessReady,
	}
	application.httpServer = &http.Server{
		Addr:              config.Listen,
		Handler:           http.NewServeMux(),
		ReadHeaderTimeout: 5 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}
	return application
}

// Serve 与 Shutdown 实现 platform.Application。
func (a *Application) Serve(ctx context.Context) error    { return Serve(ctx, a) }
func (a *Application) Shutdown(ctx context.Context) error { return Shutdown(ctx, a) }

// Serve 启动单个 HTTP 监听。运行状态轮询与退出码 75 由平台 RunService 负责。
func Serve(ctx context.Context, app *Application) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(app == nil || app.httpServer == nil, platform.CodeInternal, false, "公开站点应用未装配")
	try.RejectIf(!app.serveStarted.CompareAndSwap(false, true), platform.CodeConflict, false, "同Application重复启动Serve")
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = Shutdown(shutdownCtx, app)
	}()
	err := privatehttp.ListenAndServe(app.httpServer)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	try.RejectIf(err != nil, platform.CodeInternal, false, "HTTP服务不可恢复错误")
	return nil
}

// Shutdown 拒绝新入口并等待在途 HTTP 响应。重复调用返回同一次结果。
func Shutdown(ctx context.Context, app *Application) error {
	if app == nil || app.httpServer == nil {
		return platform.NewError(platform.CodeInternal, false, "公开站点应用未装配")
	}
	app.shutdownOnce.Do(func() {
		app.state.CompareAndSwap(stateReady, stateDraining)
		if err := app.httpServer.Shutdown(ctx); err != nil {
			if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
				app.shutdownErr = platform.NewError(platform.CodeDeadlineExceeded, true, "关闭期限内未能安全停止在途操作")
				return
			}
			app.shutdownErr = platform.NewError(platform.CodeInternal, false, "关闭HTTP服务失败")
			return
		}
		app.state.Store(stateClosed)
	})
	return app.shutdownErr
}

// Health 只读本进程生命周期，不查询远程依赖、模型或数据库。
func Health(ctx context.Context, app *Application) (httpservice.HealthStatus, error) {
	if app == nil || app.httpServer == nil || app.state.Load() == stateClosed {
		return httpservice.HealthStatus{}, platform.NewError(platform.CodeDependencyUnavailable, true, "进程已关闭或服务循环不可用")
	}
	return httpservice.Healthy(moduleName, http.StatusOK), nil
}

// Ready 在 journal、业务路由或数据代次未对齐时失败关闭。
func Ready(ctx context.Context, app *Application) (_ httpservice.ServiceReadiness, caught error) {
	defer try.Return(&caught)
	try.RejectIf(app == nil || app.httpServer == nil || app.state.Load() == stateClosed, platform.CodeDependencyUnavailable, true, "进程已关闭或服务循环不可用")
	try.RejectIf(!app.journalRecovered || !app.restoreControlReady || !app.businessReady, platform.CodeDependencyUnavailable, true, "公开站点journal或业务路由尚未就绪")
	health := try.Value(Health(ctx, app))
	readCtx, cancel := context.WithTimeout(ctx, readyBudget)
	defer cancel()
	view := try.Value(lifecycle.ReadRuntime(readCtx, app.runtime))
	if app.openedEpoch != "" && view.DataEpoch != app.openedEpoch {
		try.RejectIf(!(view.Maintenance && view.TargetDataEpoch == app.openedEpoch), platform.CodeDependencyUnavailable, true, "数据代次已变化，等待重启换入")
	}
	return health.Readiness(view, httpservice.ActiveEpoch(app.openedEpoch), app.openedEpoch != ""), nil
}

func healthHandler(app *Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		status, err := Health(r.Context(), app)
		if err != nil {
			writeProblem(w, err)
			return
		}
		apivalidate.WriteJSON(w, http.StatusOK, status)
	})
}

func readyHandler(app *Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		readiness, err := Ready(r.Context(), app)
		if err != nil {
			writeProblem(w, err)
			return
		}
		apivalidate.WriteJSON(w, http.StatusOK, readiness)
	})
}

func publishedLinkHandler(directory publicsite.LinkDirectory) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		op, _ := platform.OperationContextFrom(r.Context())
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		var input gen.ResolvePublishedLinkInput
		if err := decoder.Decode(&input); err != nil || decoder.More() {
			writeProblem(w, platform.NewError(platform.CodeValidation, false, "请求不符合接口规格"))
			return
		}
		result, err := publicsite.ResolvePublishedLink(publicsite.WithLinkDirectory(r.Context(), directory), op, input)
		if err != nil {
			writeProblem(w, err)
			return
		}
		raw, err := result.MarshalJSON()
		if err != nil {
			writeProblem(w, platform.NewError(platform.CodeInternal, false, "公开链接结果无法编码"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(raw)
	})
}

func writeProblem(w http.ResponseWriter, err error) {
	requestID := platform.NewIdentifier()
	_ = problem.WriteProblem(w, problem.FromError(err, requestID))
}

// writePageProblem 浏览器请求页面失败时给一页说人话的 HTML（状态码不变）；程序请求仍返回 problem+json。
func writePageProblem(w http.ResponseWriter, r *http.Request, err error) {
	if !strings.Contains(r.Header.Get("Accept"), "text/html") {
		writeProblem(w, err)
		return
	}
	status := problem.FromError(err, platform.NewIdentifier()).Status
	title, hint := "页面暂时无法访问", "请稍后刷新重试。"
	switch {
	case status == http.StatusNotFound || status == http.StatusBadRequest:
		status, title, hint = http.StatusNotFound, "页面不存在", "地址可能有误，或这篇文档还没有发布。"
	case status == http.StatusGone:
		title, hint = "页面已删除", "这篇文档已经被删除。"
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	locale, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	if locale == "v1" {
		locale = "zh-Hans" // 草稿预览等从后台打开的页面，用后台的界面语言
	}
	_, _ = w.Write([]byte(publicsite.RenderStatusPage(locale, status, title, hint)))
}

// BindRoutes 把已实现的公开页面、导航、robots、sitemap 与 llms 入口挂到 mux；
// 尚未实现的操作（预览、屏障、快照、.md、分片 sitemap）从规格里剔除，请求落到 404。
func BindRoutes(app *Application, anchors platform.TrustAnchors, directory publicsite.LinkDirectory) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(app == nil || app.runtime == nil || directory.SiteConfig == nil || directory.Content == nil || directory.Localization == nil, platform.CodeDependencyUnavailable, true, "公开站点权威依赖未装配")
	text := func(contentType string, run func(ctx context.Context, op platform.OperationContext, r *http.Request) (int, string, error)) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			op, _ := platform.OperationContextFrom(r.Context())
			status, body, err := run(publicsite.WithLinkDirectory(r.Context(), directory), op, r)
			if err != nil {
				writeProblem(w, err)
				return
			}
			w.Header().Set("Content-Type", contentType)
			w.Header().Set("Cache-Control", "no-cache")
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		})
	}
	htmlType := "text/html; charset=utf-8"
	handlers := map[string]http.Handler{
		"health":               healthHandler(app),
		"ready":                readyHandler(app),
		"resolvePublishedLink": publishedLinkHandler(directory),
		"handleRootRedirect": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			op, _ := platform.OperationContextFrom(r.Context())
			// 入口不转发 Cookie，访客的 lang cookie 由入口校验后放在专用头里。
			in := publicsite.HandleRootRedirectInput{LanguageCookie: r.Header.Get(platform.HeaderLanguagePreference), AcceptLanguage: r.Header.Get("Accept-Language"), DataEpoch: string(op.DataEpoch)}
			result, err := publicsite.HandleRootRedirect(publicsite.WithLinkDirectory(r.Context(), directory), op, in)
			if err != nil {
				writeProblem(w, err)
				return
			}
			for _, header := range result.Headers {
				w.Header().Set(header.Name, header.Value)
			}
			http.Redirect(w, r, result.Location, result.Status)
		}),
		"handleHome": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			op, _ := platform.OperationContextFrom(r.Context())
			result, err := publicsite.HandleHome(publicsite.WithLinkDirectory(r.Context(), directory), op, publicsite.HandleHomeInput{Locale: r.PathValue("locale"), DataEpoch: string(op.DataEpoch)})
			if err != nil {
				writePageProblem(w, r, err)
				return
			}
			if result.Location != "" {
				w.Header().Set("Cache-Control", "no-cache")
				http.Redirect(w, r, result.Location, result.Status)
				return
			}
			w.Header().Set("Content-Type", htmlType)
			w.Header().Set("Cache-Control", "no-cache")
			_, _ = w.Write([]byte(result.HTML))
		}),
		"handleThemeFile": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			publicsite.ServeThemeFile(publicsite.WithLinkDirectory(r.Context(), directory), w, r.PathValue("digest"), r.PathValue("file"))
		}),
		"handleThemeAsset": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			publicsite.ServeThemeFile(publicsite.WithLinkDirectory(r.Context(), directory), w, r.PathValue("digest"), "assets/"+r.PathValue("file"))
		}),
		"handleAskShell": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			op, _ := platform.OperationContextFrom(r.Context())
			result, err := publicsite.HandleAskShell(publicsite.WithLinkDirectory(r.Context(), directory), op, publicsite.HandleAskShellInput{Locale: r.PathValue("locale"), DataEpoch: string(op.DataEpoch)})
			if err != nil {
				writePageProblem(w, r, err)
				return
			}
			w.Header().Set("Cache-Control", "no-cache")
			if result.Location != "" {
				http.Redirect(w, r, result.Location, result.Status)
				return
			}
			w.Header().Set("Content-Type", htmlType)
			_, _ = w.Write([]byte(result.HTML))
		}),
		"handlePage": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			op, _ := platform.OperationContextFrom(r.Context())
			// 分片 sitemap 的路径 /sitemap/<语言>/<序号>.xml 带段内后缀，OpenAPI 路径模板挂不上，在这里按页面通配路由认出来。
			if r.PathValue("locale") == "sitemap" {
				if language, file, ok := strings.Cut(r.PathValue("slug"), "/"); ok && strings.HasSuffix(file, ".xml") {
					if shard, convErr := strconv.Atoi(strings.TrimSuffix(file, ".xml")); convErr == nil {
						result, sitemapErr := publicsite.HandleSitemapShard(publicsite.WithLinkDirectory(r.Context(), directory), op, publicsite.HandleSitemapShardInput{Locale: language, Shard: shard, DataEpoch: string(op.DataEpoch)})
						if sitemapErr != nil {
							writeProblem(w, sitemapErr)
							return
						}
						w.Header().Set("Content-Type", "application/xml")
						w.WriteHeader(result.Status)
						_, _ = w.Write([]byte(result.Xml))
						return
					}
				}
			}
			result, err := publicsite.HandlePage(publicsite.WithLinkDirectory(r.Context(), directory), op, publicsite.HandlePageInput{Locale: r.PathValue("locale"), Slug: r.PathValue("slug"), DataEpoch: string(op.DataEpoch)})
			if err != nil {
				writePageProblem(w, r, err)
				return
			}
			w.Header().Set("Content-Type", htmlType)
			if result.ContentType != "" {
				w.Header().Set("Content-Type", result.ContentType)
			}
			w.Header().Set("Cache-Control", "no-cache")
			if result.Status == http.StatusMovedPermanently {
				http.Redirect(w, r, result.Location, result.Status)
				return
			}
			if result.Status == http.StatusGone {
				w.WriteHeader(result.Status)
				_, _ = w.Write([]byte(result.HTML))
				return
			}
			w.Header().Set("ETag", result.ETag)
			if r.Header.Get("If-None-Match") == result.ETag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			_, _ = w.Write([]byte(result.HTML))
		}),
		"issuePreviewToken": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			op, _ := platform.OperationContextFrom(r.Context())
			var input publicsite.IssuePreviewTokenInput
			if json.NewDecoder(r.Body).Decode(&input) != nil {
				writeProblem(w, platform.NewError(platform.CodeValidation, false, "预览请求无法转换"))
				return
			}
			result, err := publicsite.IssuePreviewToken(publicsite.WithLinkDirectory(r.Context(), directory), op, input)
			if err != nil {
				writeProblem(w, err)
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			apivalidate.WriteJSON(w, http.StatusOK, result)
		}),
		"handlePreview": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			op, _ := platform.OperationContextFrom(r.Context())
			result, err := publicsite.HandlePreview(publicsite.WithLinkDirectory(r.Context(), directory), op, publicsite.HandlePreviewInput{PreviewID: r.URL.Query().Get("previewId"), Token: r.PathValue("token")})
			if err != nil {
				writePageProblem(w, r, err)
				return
			}
			for _, header := range result.Headers {
				w.Header().Set(header.Name, header.Value)
			}
			w.Header().Set("Content-Type", htmlType)
			w.WriteHeader(result.Status)
			_, _ = w.Write([]byte(result.HTML))
		}),
		"handleNavigation": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			op, _ := platform.OperationContextFrom(r.Context())
			result, err := publicsite.HandleNavigation(publicsite.WithLinkDirectory(r.Context(), directory), op, publicsite.HandleNavigationInput{Locale: r.PathValue("locale"), DataEpoch: string(op.DataEpoch)})
			if err != nil {
				writeProblem(w, err)
				return
			}
			w.Header().Set("ETag", result.ETag)
			w.Header().Set("Cache-Control", "no-cache")
			apivalidate.WriteJSON(w, http.StatusOK, result.Tree)
		}),
		"handleRobots": text("text/plain; charset=utf-8", func(ctx context.Context, op platform.OperationContext, r *http.Request) (int, string, error) {
			result, err := publicsite.HandleRobots(ctx, op, publicsite.HandleRobotsInput{DataEpoch: string(op.DataEpoch)})
			return result.Status, result.Text, err
		}),
		"handleLLMsRoot": text("text/plain; charset=utf-8", func(ctx context.Context, op platform.OperationContext, r *http.Request) (int, string, error) {
			result, err := publicsite.HandleLLMsRoot(ctx, op, publicsite.HandleLLMsRootInput{DataEpoch: string(op.DataEpoch)})
			return result.Status, result.Text, err
		}),
		"handleLLMsIndex": text("text/plain; charset=utf-8", func(ctx context.Context, op platform.OperationContext, r *http.Request) (int, string, error) {
			result, err := publicsite.HandleLLMsIndex(ctx, op, publicsite.HandleLLMsIndexInput{Locale: r.PathValue("locale"), DataEpoch: string(op.DataEpoch)})
			return result.Status, result.Text, err
		}),
		"handleLLMsFull": text("text/plain; charset=utf-8", func(ctx context.Context, op platform.OperationContext, r *http.Request) (int, string, error) {
			result, err := publicsite.HandleLLMsFull(publicsite.WithLinkDirectory(ctx, directory), op, publicsite.HandleLLMsFullInput{Locale: r.PathValue("locale"), DataEpoch: string(op.DataEpoch)})
			return result.Status, result.Text, err
		}),
		"handleSitemapIndex": text("application/xml", func(ctx context.Context, op platform.OperationContext, r *http.Request) (int, string, error) {
			result, err := publicsite.HandleSitemapIndex(ctx, op, publicsite.HandleSitemapIndexInput{DataEpoch: string(op.DataEpoch)})
			return result.Status, result.Xml, err
		}),
		"handleSitemapShard": text("application/xml", func(ctx context.Context, op platform.OperationContext, r *http.Request) (int, string, error) {
			shard, _ := strconv.Atoi(r.PathValue("shard"))
			result, err := publicsite.HandleSitemapShard(ctx, op, publicsite.HandleSitemapShardInput{Locale: r.PathValue("locale"), Shard: shard, DataEpoch: string(op.DataEpoch)})
			return result.Status, result.Xml, err
		}),
		"handleLanguageSitemap": text("application/xml", func(ctx context.Context, op platform.OperationContext, r *http.Request) (int, string, error) {
			result, err := publicsite.HandleLanguageSitemap(ctx, op, publicsite.HandleLanguageSitemapInput{Locale: r.PathValue("locale"), DataEpoch: string(op.DataEpoch)})
			return result.Status, result.Xml, err
		}),
	}
	spec, err := gen.GetSwagger()
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "公开站点接口规格不可读")
	// 嵌套文档的公开路径含多段，{slug*} 让路由匹配剩余整段路径。
	if item := spec.Paths.Value("/{locale}/{slug}"); item != nil {
		spec.Paths.Delete("/{locale}/{slug}")
		spec.Paths.Set("/{locale}/{slug*}", item)
	}
	type route struct{ method, path string }
	var mounted []route
	for path, item := range spec.Paths.Map() {
		if path == "/sitemap/{locale}/{shard}.xml" || path == "/{locale}/{slug}.md" {
			spec.Paths.Delete(path)
			continue
		}
		for method, operation := range item.Operations() {
			if handlers[strings.ToLower(operation.OperationID[:1])+operation.OperationID[1:]] == nil {
				item.SetOperation(method, nil)
				continue
			}
			mounted = append(mounted, route{method, path})
		}
		if len(item.Operations()) == 0 {
			spec.Paths.Delete(path)
		}
	}
	// 访客页面都经 portal 代理进来；只有已发布链接解析给 site-config 与 qa 用。
	callers := map[string][]string{}
	for id := range handlers {
		callers[id] = []string{"portal"}
	}
	callers["resolvePublishedLink"] = []string{"site-config", "qa"}
	callers["issuePreviewToken"] = []string{"portal"}
	callers["handlePreview"] = []string{"portal"}
	handler, err := apivalidate.NewServiceHandler(spec, platform.ServiceBoundaryConfig{
		Self:                moduleName,
		Anchors:             anchors,
		Runtime:             app.runtime.ReadRuntimeState,
		OpenedDataEpoch:     app.openedEpoch,
		Authorize:           apivalidate.NewIdentityAuthorizer(directory.Identity),
		AllowedCallers:      callers,
		ServiceActorCallers: map[string][]string{"resolvePublishedLink": {"site-config", "qa"}},
	}, handlers)
	try.Check(err)
	router := apivalidate.NewPathRouter(app.httpServer.Handler)
	for _, r := range mounted {
		router.Handle(r.method, r.path, handler)
	}
	app.httpServer.Handler = router
	return nil
}
