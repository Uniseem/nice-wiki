package publicsite

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"html/template"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/public-site/internal/gen"
)

type HandlePageInput struct {
	Locale, Slug, DataEpoch string
}
type HandlePageResult struct {
	Status               int
	HTML, ETag, Location string
	ContentType          string // 空表示 HTML
}

// HandlePage 每次请求都读权威：导航树确认已发布，再取精确发布正文渲染成完整 HTML。
func HandlePage(ctx context.Context, op platform.OperationContext, in HandlePageInput) (_ HandlePageResult, caught error) {
	// /语言/docs 是给自定义首页按钮用的固定入口：打开第一篇已发布文档（站内没有叫 docs 的文档时）。
	if in.Slug == "docs" {
		if location, ok := firstDocument(ctx, op, in.Locale, in.DataEpoch); ok {
			return HandlePageResult{Status: http.StatusFound, Location: location}, nil
		}
	}
	// /语言/路径.md 是同一篇文档的 Markdown 版本。
	markdown := strings.HasSuffix(in.Slug, ".md")
	if markdown {
		in.Slug = strings.TrimSuffix(in.Slug, ".md")
	}
	page, err := renderPage(ctx, op, in.Locale, in.DataEpoch, markdown, func(nodes []NavigationNode) (NavigationNode, bool) {
		segments := strings.Split(in.Slug, "/")
		for i := range segments {
			segments[i] = url.PathEscape(segments[i])
		}
		suffix := "/" + in.Locale + "/" + strings.Join(segments, "/")
		for _, node := range nodes {
			if strings.HasSuffix(node.CanonicalPath, suffix) {
				return node, true
			}
		}
		return NavigationNode{}, false
	})
	if err != nil {
		var failure *platform.Error
		if errors.As(err, &failure) && failure.Code == platform.CodeNotFound {
			if moved, resolveErr := resolveMoved(ctx, in); resolveErr == nil && moved.Status != 0 {
				return moved, nil
			}
		}
		return HandlePageResult{}, err
	}
	result := HandlePageResult{Status: 200, HTML: page, ETag: "\"" + string(platform.HashBytes([]byte(page))) + "\""}
	if markdown {
		result.ContentType = "text/markdown; charset=utf-8"
	}
	return result, nil
}

// resolveMoved 页面不在公开树里时，向 content 查旧路径：改名/移动得到 301，删除得到 410。
func resolveMoved(ctx context.Context, in HandlePageInput) (_ HandlePageResult, caught error) {
	defer try.Return(&caught)
	directory := try.Value(directoryFrom(ctx))
	raw := try.Value(directory.Content.ResolvePublicPath(ctx, url.Values{"path": []string{"/" + in.Slug}}))
	var result struct {
		State         string  `json:"state"`
		CanonicalPath *string `json:"canonicalPath"`
	}
	if json.Unmarshal(raw, &result) != nil {
		return HandlePageResult{}, dependency("旧路径决定不可读")
	}
	switch result.State {
	case "redirect", "found":
		if result.CanonicalPath != nil {
			site := try.Value(readSiteSnapshot(ctx, directory.SiteConfig))
			href := try.Value(relativeLink(ctx, platform.OperationContext{}, site.publicBaseURL, in.Locale, *result.CanonicalPath, ""))
			return HandlePageResult{Status: 301, Location: href}, nil
		}
	case "gone":
		return HandlePageResult{Status: 410, HTML: RenderStatusPage(ctx, in.Locale, 410, "页面已删除", "这篇文档已经被删除。")}, nil
	}
	return HandlePageResult{}, nil
}

type HandleHomeInput struct {
	Locale, DataEpoch string
}
type HandleHomeResult struct {
	Status         int
	HTML, Location string
}

type homePage struct {
	shell
	WikiURL, WelcomeTitle string
	WelcomeSubtitle       string
	WelcomeOutline        string
	WelcomeStyle          template.CSS
	// 默认首页两块入口：「坚守传统」列出顶层文档，「拥抱 AI」列出今天的推荐问题。
	Sections     []homeSection
	DocCount     int
	DocCountText string
	Suggestions  []homeSuggestion
}

type homeSection struct{ Title, Text, Href string }

// homeSuggestion 是问答服务每天 03:00 生成的推荐问题；点开后问答页直接展示缓存的回答。
type homeSuggestion struct{ ID, Question, Source string }

// homeIsDocument 首页是否直接跳到第一篇文档：只有站长明确选了文档入口时才跳；
// 默认首页总是「坚守传统 / 拥抱 AI」两块，没开问答时 AI 那块提示未开启。
// 跳转时文档页不再显示指回首页的链接，免得点了又回到同一篇。
func homeIsDocument(meta siteMeta, _ bool) bool {
	return meta.Home.PageMode == "document"
}

// HandleHome 按站点入口偏好与主题版式呈现首页或首篇文档。
func HandleHome(ctx context.Context, op platform.OperationContext, in HandleHomeInput) (_ HandleHomeResult, caught error) {
	defer try.Return(&caught)
	navigation := try.Value(BuildNavigation(ctx, op, BuildNavigationInput{in.Locale, in.DataEpoch, 10000}))
	nodes := try.Value(navigationOrder(navigation.Tree))
	if _, ok := readSiteConfigCached(ctx); !ok {
		return HandleHomeResult{}, dependency("站点首页配置不可读")
	}
	meta := loadSiteMeta(ctx)
	aiEnabled := qaAvailable(ctx, op)
	// 站长上传了自定义首页时整页换成它；按钮跳到哪里由站长自己写（/语言/docs、/语言/ask）。
	if custom, ok := readCustomHome(ctx); ok {
		return HandleHomeResult{Status: http.StatusOK, HTML: customHomePage(meta.Name, in.Locale, custom)}, nil
	}
	landing := meta.Home.PageMode == "landing" || meta.Home.PageLayout != "" || meta.Theme.Home != nil
	if len(nodes) > 0 && homeIsDocument(meta, aiEnabled) {
		return HandleHomeResult{Status: http.StatusFound, Location: nodes[0].CanonicalPath}, nil
	}
	homeBase, _ := siteForSEO(ctx)
	head := "<title>" + html.EscapeString(meta.Name) + "</title>"
	indexingDisabled := false
	if indexing, policyErr := readIndexingPolicy(ctx); policyErr == nil && !indexing {
		indexingDisabled = true
		head += "<meta name=\"robots\" content=\"noindex,nofollow\">"
	}
	if meta.Description != "" {
		head += "<meta name=\"description\" content=\"" + html.EscapeString(meta.Description) + "\">"
	}
	head += strings.Replace(meta.headTags(meta.Name, meta.Description, "", homeBase), "og:type\" content=\"article\"", "og:type\" content=\"website\"", 1)
	footerHTML, sourceURL := loadFooter(ctx, op)
	uiStrings := loadUIStrings(ctx, in.Locale)
	input := ComposeHTMLInput{
		Metadata: head, Locale: in.Locale, Announcement: loadAnnouncement(ctx, op, in.Locale, uiStrings), Languages: languageLinks(ctx, "/"+in.Locale+"/", in.Locale),
		SiteName: meta.Name, HeaderLinks: meta.Home.HeaderLinks, LogoURL: meta.Logo.url(), ThemeColor: meta.ThemeColor, Theme: meta.Theme, Footer: footerHTML, SourceCodeURL: sourceURL,
		UIStrings: uiStrings, AIEnabled: aiEnabled, IndexingDisabled: indexingDisabled,
	}
	if aiEnabled {
		input.AskURL = "/" + in.Locale + "/ask"
	}
	if meta.Home.PageMode == "document" {
		input.Title = uiText(in.Locale, input.UIStrings, "文档")
		input.SafeHTML = "<p>" + html.EscapeString(uiText(in.Locale, input.UIStrings, "还没有已发布文档。")) + "</p>"
		page, err := ComposeHTML(ctx, op, input)
		return HandleHomeResult{Status: http.StatusOK, HTML: page.HTML}, err
	}
	page := homePage{shell: newShell(input, "home")}
	page.WelcomeTitle = strings.TrimSpace(meta.Home.MainTitle)
	if page.WelcomeTitle == "" {
		page.WelcomeTitle = page.SiteName
	}
	page.WelcomeSubtitle = meta.Home.Subtitle
	page.WelcomeOutline = meta.Home.BackgroundText
	if meta.Home.TranslateBackgroundText && strings.EqualFold(page.WelcomeOutline, "Welcome To") {
		page.WelcomeOutline = page.T("欢迎来到")
	}
	if meta.Home.Background.Kind == "color" && hexColor.MatchString(meta.Home.Background.Color) {
		color := "#171717"
		if meta.Home.TextColor == "light" {
			color = "#fcfcfc"
		}
		page.WelcomeStyle = template.CSS(fmt.Sprintf("background:color-mix(in srgb,%s,black %d%%);--nw-welcome-foreground:%s",
			meta.Home.Background.Color, meta.Home.OverlayPercent, color))
	}
	if len(nodes) > 0 {
		page.WikiURL = nodes[0].CanonicalPath
	}
	for _, node := range nodes {
		if node.ParentID == nil && len(page.Sections) < 4 {
			page.Sections = append(page.Sections, homeSection{Title: node.Title, Text: node.SEODescription, Href: node.CanonicalPath})
		}
	}
	page.DocCount = len(nodes)
	page.DocCountText = strings.ReplaceAll(page.T("共 {n} 篇"), "{n}", strconv.Itoa(len(nodes)))
	if aiEnabled {
		page.Suggestions = loadSuggestions(ctx, op, in.Locale)
	}
	if landing {
		rendered, err := render("landing", buildLanding(ctx, page, meta, nodes))
		return HandleHomeResult{Status: http.StatusOK, HTML: rendered}, err
	}
	sections := []map[string]string{}
	for _, section := range page.Sections {
		sections = append(sections, map[string]string{"title": section.Title, "text": section.Text, "href": section.Href})
	}
	suggestions := []map[string]string{}
	for _, item := range page.Suggestions {
		suggestions = append(suggestions, map[string]string{"id": item.ID, "question": item.Question, "source": item.Source})
	}
	page.Config = withConfig(page.Config, "home", map[string]any{
		"title": page.WelcomeTitle, "subtitle": page.WelcomeSubtitle, "wikiUrl": page.WikiURL, "askUrl": page.AskURL,
		"docCountText": page.DocCountText, "sections": sections, "suggestions": suggestions,
	})
	rendered := try.Value(render("home", page))
	return HandleHomeResult{Status: 200, HTML: rendered}, nil
}

type customHome struct {
	HTML   string `json:"html"`
	SHA256 string `json:"sha256"`
}

// readCustomHome 向 site-config 读取站长上传的首页；读不到或没有上传时用默认首页。
func readCustomHome(ctx context.Context) (customHome, bool) {
	directory, err := directoryFrom(ctx)
	if err != nil || directory.SiteConfig == nil {
		return customHome{}, false
	}
	raw, err := directory.SiteConfig.ReadPublicCustomHome(ctx)
	if err != nil {
		return customHome{}, false
	}
	var result struct {
		CustomHome *customHome `json:"customHome"`
	}
	if json.Unmarshal(raw, &result) != nil || result.CustomHome == nil || result.CustomHome.HTML == "" {
		return customHome{}, false
	}
	return *result.CustomHome, true
}

// customHomePage 把站长的 HTML 放进隔离框：sandbox 不给同源权限，页面读不到本站 Cookie 和后台；
// 页里的链接点开后在整页打开（allow-top-navigation-by-user-activation），相对地址按本站语言根目录解析。
func customHomePage(siteName, locale string, custom customHome) string {
	base := "<base href=\"/" + url.PathEscape(locale) + "/\" target=\"_top\">"
	doc := custom.HTML
	if index := strings.Index(strings.ToLower(doc), "<head>"); index >= 0 {
		doc = doc[:index+6] + base + doc[index+6:]
	} else {
		doc = base + doc
	}
	return "<!doctype html><html lang=\"" + html.EscapeString(locale) + "\"><head><meta charset=\"utf-8\"><meta name=\"viewport\" content=\"width=device-width,initial-scale=1\"><title>" + html.EscapeString(siteName) + "</title>" +
		"<style>html,body{margin:0;height:100%}iframe{display:block;width:100%;height:100%;border:0}</style></head><body>" +
		"<iframe title=\"" + html.EscapeString(siteName) + "\" sandbox=\"allow-scripts allow-popups allow-forms allow-top-navigation-by-user-activation\" srcdoc=\"" + html.EscapeString(doc) + "\"></iframe></body></html>"
}

// firstDocument 是本语言公开目录里的第一篇文档；没有叫 docs 的文档时 /语言/docs 跳到这里。
func firstDocument(ctx context.Context, op platform.OperationContext, locale, epoch string) (string, bool) {
	navigation, err := BuildNavigation(ctx, op, BuildNavigationInput{locale, epoch, 10000})
	if err != nil {
		return "", false
	}
	nodes, err := navigationOrder(navigation.Tree)
	if err != nil || len(nodes) == 0 {
		return "", false
	}
	for _, node := range nodes {
		if strings.HasSuffix(node.CanonicalPath, "/"+locale+"/docs") {
			return "", false
		}
	}
	return nodes[0].CanonicalPath, true
}

func renderPage(ctx context.Context, op platform.OperationContext, locale, epoch string, markdown bool, pick func([]NavigationNode) (NavigationNode, bool)) (_ string, caught error) {
	defer try.Return(&caught)
	navigation := try.Value(BuildNavigation(ctx, op, BuildNavigationInput{locale, epoch, 10000}))
	node, found := pick(navigation.Tree)
	try.RejectIf(!found, platform.CodeNotFound, false, "NOT_PUBLISHED")
	return renderNode(ctx, op, locale, markdown, navigation, node)
}

// renderNode 用调用方已经建好的公开导航渲染一篇文档；批量渲染（llms-full）时导航只建一次。
func renderNode(ctx context.Context, op platform.OperationContext, locale string, markdown bool, navigation BuildNavigationResult, node NavigationNode) (string, error) {
	page, err := renderNodeDetail(ctx, op, locale, markdown, navigation, node)
	return page.text, err
}

// renderedNode 除了渲染结果，还记下这篇是否含站内链接、是否用了译文，供 llms-full 判断缓存何时失效。
type renderedNode struct {
	text               string
	linked, translated bool
}

func renderNodeDetail(ctx context.Context, op platform.OperationContext, locale string, markdown bool, navigation BuildNavigationResult, node NavigationNode) (_ renderedNode, caught error) {
	defer try.Return(&caught)
	bundle := try.Value(LoadPublishedBundle(ctx, op, LoadPublishedBundleInput{Publication: node.Publication, Locale: locale}))
	media := try.Value(ResolvePublicMedia(ctx, op, ResolvePublicMediaInput{MediaRefs: bundle.MediaRefs, Publication: node.Publication}))
	// 站内链接按当前语言的公开路径改写；目标未发布、已撤回或锚点不在时由渲染器显示为“暂不可用”。
	links := map[string]string{}
	targets := collectInternalLinks(bundle.Document)
	if len(targets) > 0 {
		resolved := try.Value(resolveInternalLinks(ctx, navigation, targets))
		links = resolved.Rewritten
	}
	if markdown {
		text := try.Value(RenderTiptapMarkdown(ctx, op, RenderTiptapMarkdownInput{Document: bundle.Document, Locale: locale, Assets: markdownAssets(media.Assets), Links: links}))
		recordCrawlerAccess(ctx, op, try.Value(directoryFrom(ctx)), node.DocumentID, locale)
		return renderedNode{"# " + bundle.Title + "\n\n" + text.Markdown, len(targets) > 0, locale != bundle.SourceLanguage}, nil
	}
	body := try.Value(RenderTiptapHTML(ctx, op, RenderTiptapHTMLInput{Document: bundle.Document, Locale: locale, Assets: media.Assets, Links: links}))
	var headings []Heading
	var walk func([]TiptapNode)
	walk = func(nodes []TiptapNode) {
		for _, n := range nodes {
			if n.Type == "heading" {
				level, _ := n.Attrs["level"].(float64)
				if id := attrString(n.Attrs, "blockId"); id != "" && level >= 1 && level <= 4 {
					headings = append(headings, Heading{Level: int(level), Text: plainText(n), Anchor: id, BlockID: id})
				}
			}
			walk(n.Content)
		}
	}
	walk(bundle.Document.Content)
	toc := try.Value(BuildTOC(ctx, op, BuildTOCInput{Headings: headings, MaxDepth: 4}))
	meta := loadSiteMeta(ctx)
	fullTitle := meta.pageTitle(bundle.Title)
	description := bundle.Description
	if description == "" {
		description = meta.Description // 文档没有摘要时用站点描述
	}
	metadata := "<title>" + html.EscapeString(fullTitle) + "</title>"
	indexingDisabled := false
	if indexing, policyErr := readIndexingPolicy(ctx); policyErr == nil && !indexing {
		indexingDisabled = true
		metadata += "<meta name=\"robots\" content=\"noindex,nofollow\">" // 站点关闭收录：页面本身也声明不要索引
	}
	if description != "" {
		metadata += "<meta name=\"description\" content=\"" + html.EscapeString(description) + "\">"
	}
	languages := languageLinks(ctx, node.CanonicalPath, locale)
	if site, siteErr := siteForSEO(ctx); siteErr == nil {
		// 规范地址、Markdown 原文与各语言互链，帮搜索引擎和外部阅读器发现结构化版本。
		metadata += "<link rel=\"canonical\" href=\"" + html.EscapeString(site+node.CanonicalPath) + "\">"
		metadata += "<link rel=\"alternate\" type=\"text/markdown\" href=\"" + html.EscapeString(site+node.CanonicalPath+".md") + "\">"
		metadata += meta.headTags(fullTitle, description, site+node.CanonicalPath, site, bundle.ShareImage)
		for _, link := range languages {
			metadata += "<link rel=\"alternate\" hreflang=\"" + html.EscapeString(link.Tag) + "\" href=\"" + html.EscapeString(site+link.Href) + "\">"
		}
	}
	aiEnabled := qaAvailable(ctx, op)
	homeDocument := homeIsDocument(meta, aiEnabled)
	crumbs := []Breadcrumb{}
	if built, crumbErr := BuildBreadcrumbs(ctx, op, BuildBreadcrumbsInput{DocumentID: node.DocumentID, Tree: navigation.Tree, HomeURL: "/" + locale + "/"}); crumbErr == nil {
		crumbs = built.Items
		if homeDocument && len(crumbs) > 0 {
			crumbs = crumbs[1:]
		}
	}
	// 上一篇/下一篇按导航树顺序取相邻文档。
	previous, next := []Breadcrumb{}, []Breadcrumb{}
	for i, item := range navigation.Tree {
		if item.DocumentID != node.DocumentID {
			continue
		}
		if i > 0 {
			previous = append(previous, Breadcrumb{navigation.Tree[i-1].Title, navigation.Tree[i-1].CanonicalPath})
		}
		if i+1 < len(navigation.Tree) {
			next = append(next, Breadcrumb{navigation.Tree[i+1].Title, navigation.Tree[i+1].CanonicalPath})
		}
	}
	footerHTML, sourceURL := loadFooter(ctx, op)
	uiStrings := loadUIStrings(ctx, locale)
	composed := try.Value(ComposeHTML(ctx, op, ComposeHTMLInput{
		SafeHTML:         body.SafeHTML,
		Title:            bundle.Title,
		TOC:              toc.Items,
		Navigation:       navigation.Tree,
		Metadata:         metadata,
		Locale:           locale,
		DocumentID:       node.DocumentID,
		MarkdownURL:      node.CanonicalPath + ".md",
		UpdatedAt:        node.LastPublishedAt,
		Announcement:     loadAnnouncement(ctx, op, locale, uiStrings),
		Breadcrumbs:      crumbs,
		Previous:         previous,
		Next:             next,
		Languages:        languages,
		Untranslated:     len(bundle.UntranslatedBlockIDs) > 0,
		AIEnabled:        aiEnabled,
		IndexingDisabled: indexingDisabled,
		HomeIsDocument:   homeDocument,
		AskURL:           "/" + locale + "/ask",
		UIStrings:        uiStrings,
		Footer:           footerHTML,
		SiteName:         meta.Name,
		HeaderLinks:      meta.Home.HeaderLinks,
		LogoURL:          meta.Logo.url(),
		ThemeColor:       meta.ThemeColor,
		Theme:            meta.Theme,
		SourceCodeURL:    sourceURL,
	}))
	return renderedNode{text: composed.HTML}, nil
}

func plainText(node TiptapNode) string {
	var out strings.Builder
	out.WriteString(node.Text)
	for _, child := range node.Content {
		out.WriteString(plainText(child))
	}
	return out.String()
}

func markdownAssets(assets []PublicAsset) []PublicAsset { return assets }

type Header struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}
type HandleRootRedirectInput struct {
	LanguageCookie            string
	AcceptLanguage, DataEpoch string
}
type HandleRootRedirectResult struct {
	Status   int
	Location string
	Headers  []Header
}

// HandleRootRedirect 只由根路由调用；显式前缀页不会进入偏好选择。
func HandleRootRedirect(ctx context.Context, op platform.OperationContext, in HandleRootRedirectInput) (_ HandleRootRedirectResult, caught error) {
	defer try.Return(&caught)
	directory := try.Value(directoryFrom(ctx))
	site := try.Value(readSiteSnapshot(ctx, directory.SiteConfig))
	languages := try.Value(readLanguageSnapshot(ctx, directory.Localization))
	tags := make([]string, 0, len(languages.versions))
	for tag := range languages.versions {
		tags = append(tags, tag)
	}
	sort.Strings(tags)
	selected := try.Value(SelectLocale(ctx, op, SelectLocaleInput{Available: tags, Fallback: site.baseLanguage, LanguageCookie: in.LanguageCookie, AcceptLanguage: in.AcceptLanguage}))
	base := try.Value(parsePublicBase(site.publicBaseURL))
	location := strings.TrimRight(base.EscapedPath(), "/") + "/" + url.PathEscape(selected.Selected) + "/"
	try.Check(confirmWatermarks(ctx, directory, site, languages))
	return HandleRootRedirectResult{302, location, []Header{{"Vary", "Accept-Language, Cookie"}, {"Cache-Control", "no-store"}}}, nil
}

type CheckPublicationInput struct {
	DocumentID, Locale string
	ExpectedRevision   *int
	DataEpoch          string
}
type CheckPublicationResult struct {
	Published          bool
	Publication        gen.PublishedRevisionRef
	CanonicalPath      string
	VisibilityRevision int
}

// CheckPublication 每次请求都询问content，不把缓存或自建token视为公开许可。
func CheckPublication(ctx context.Context, op platform.OperationContext, in CheckPublicationInput) (_ CheckPublicationResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(in.DataEpoch != string(op.DataEpoch), platform.CodeVersionMismatch, false, "EPOCH_MISMATCH")
	directory, err := directoryFrom(ctx)
	try.Check(err)
	tree := try.Value(readTree(ctx, directory.Content))
	node, found := try.Pair(findDocument(tree, in.DocumentID))
	try.RejectIf(!found, platform.CodeNotFound, false, "NOT_PUBLISHED")
	try.RejectIf(string(node.reference.DataEpoch) != in.DataEpoch, platform.CodeVersionMismatch, false, "EPOCH_MISMATCH")
	if in.ExpectedRevision != nil && node.reference.Revision != *in.ExpectedRevision {
		return CheckPublicationResult{}, stale()
	}
	raw := try.Value(directory.Content.ValidatePublications(ctx, map[string]any{"refs": []gen.PublishedRevisionRef{node.reference}}))
	if err = confirmValidation(raw, node, op); err == errWithdrawn {
		return CheckPublicationResult{}, platform.NewError(platform.CodeNotFound, false, "NOT_PUBLISHED")
	} else if err != nil {
		return CheckPublicationResult{}, err
	}
	return CheckPublicationResult{true, node.reference, node.canonicalPath, node.visibilityRevision}, nil
}
