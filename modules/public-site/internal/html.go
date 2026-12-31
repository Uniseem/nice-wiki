package publicsite

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"html/template"
	"net/url"
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	chromahtml "github.com/alecthomas/chroma/v2/formatters/html"
	"github.com/alecthomas/chroma/v2/styles"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
)

// 页面模板（templates/pages.html）：输出完整内容和链接，界面控件由前端 Fluent 组件接管；版式用 Tailwind 工具类，样式表由前端构建产出到 /_site/site.css。
//
//go:embed templates/*.html
var templateFS embed.FS

var pageTemplates = template.Must(template.New("").Funcs(template.FuncMap{"asset": assetURL}).ParseFS(templateFS, "templates/*.html"))

// assetVersion 区分每次发版的前端产物：/_site/ 下的 site.css、site.js 文件名固定，CDN 和浏览器会按 URL 缓存几个小时，
// 地址里带上版本段（/_site/v/<版本>/site.js，portal 去掉版本段再找文件）后升级立刻生效。版本放在路径里而不是查询参数：
// 懒加载块按相对路径引用 site.js，查询参数会让同一个模块按两个地址各加载一次。取二进制里嵌入的提交号（发版时每个服务都重新编译），没有时用启动时间。
var assetVersion = func() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			if setting.Key == "vcs.revision" && len(setting.Value) >= 12 {
				return setting.Value[:12]
			}
		}
	}
	return strconv.FormatInt(time.Now().Unix(), 36)
}()

func assetURL(name string) string { return "/_site/v/" + assetVersion + "/" + name }

type ComposeHTMLInput struct {
	SafeHTML, Title  string
	TOC              []TOCItem
	Navigation       []NavigationNode
	Metadata, Locale string
	DocumentID       string
	Breadcrumbs      []Breadcrumb
	Previous, Next   []Breadcrumb
	Announcement     string
	Languages        []LanguageLink
	SiteName         string // 站名，非空时页头品牌显示站名（和站标）
	HomeIsDocument   bool   // 首页直接跳到第一篇文档时为 true：不再显示指回首页的链接
	HeaderLinks      []headerLink
	LogoURL          string
	ThemeColor       string // #RRGGBB，站标颜色
	Theme            siteTheme
	Footer           string // 站长写的页脚（版权、链接、ICP），已转义的 HTML
	SourceCodeURL    string // 页脚“源代码”链接，空则用默认
	Untranslated     bool
	UIStrings        map[string]string // 界面字典译文（key 为中文原文），可为空
	AIEnabled        bool
	IndexingDisabled bool
	AskURL           string
	MarkdownURL      string
	UpdatedAt        time.Time // 最后发布时间，页尾显示“最后更新”
}
type LanguageLink struct {
	Tag, Href string
	// Prompt 是语言建议弹窗在这种语言下的写法（key 为中文原文）；当前语言不带。
	Prompt map[string]string
}
type ComposeHTMLResult struct{ HTML string }

type languageItem struct {
	Tag     string            `json:"tag"`
	Href    string            `json:"href"`
	Label   string            `json:"label"`
	Current bool              `json:"current"`
	Prompt  map[string]string `json:"prompt,omitempty"`
}

// shell 是所有公开页共用的外壳数据；T 把中文界面文字换成当前语言。
type shell struct {
	Locale, Dir, Kind, DocumentID                 string
	Head, ExtraHead, Announcement, Footer         template.HTML
	Accent                                        template.CSS
	Theme                                         siteTheme
	Mark                                          template.URL
	MarkLetter                                    string
	SiteName, LogoURL, HomeURL, AskURL, SourceURL string
	AIEnabled, HasNav, HasFooter, HomeIsDocument  bool
	HeaderLinks                                   []headerLink
	Languages                                     []languageItem
	Config                                        string
	catalog                                       map[string]string
}

func (s shell) T(key string) string { return uiText(s.Locale, s.catalog, key) }

type treeNode struct {
	Title    string     `json:"title"`
	URL      string     `json:"url"`
	Current  bool       `json:"current,omitempty"`
	Open     bool       `json:"open,omitempty"`
	Children []treeNode `json:"children,omitempty"`
}

// tocLink 是本页目录的一项。Collapsed 的项在右侧目录里先收起：只常显最高一级标题，
// 下级标题只展开第一个一级小节的（页面刚打开时正在读它），之后由脚本按阅读位置展开当前小节。
type tocLink struct {
	Label     string `json:"label"`
	Anchor    string `json:"anchor"`
	Indent    string `json:"-"`
	Level     int    `json:"level"`
	Collapsed bool   `json:"-"`
}
type crumb struct {
	Label   string `json:"label"`
	URL     string `json:"url"`
	Current bool   `json:"current,omitempty"`
}

type docPage struct {
	shell
	Tree           []treeNode
	Title          string
	Body           template.HTML
	TOC            []tocLink
	Breadcrumbs    []crumb
	Previous, Next *Breadcrumb
	Untranslated   bool
	MarkdownURL    string
	// 最后更新日期：Updated 给人看（YYYY-MM-DD，各语言通用），UpdatedISO 给 <time datetime>。
	Updated, UpdatedISO string
}

var hexColor = regexp.MustCompile(`^#[0-9A-Fa-f]{6}$`)

var languageNames = map[string]string{
	"zh-Hans": "简体中文", "zh-Hant": "繁體中文", "zh": "中文", "en": "English", "ja": "日本語", "ko": "한국어", "fr": "Français", "de": "Deutsch",
	"es": "Español", "ru": "Русский", "pt": "Português", "it": "Italiano", "ar": "العربية", "he": "עברית", "fa": "فارسی", "vi": "Tiếng Việt", "th": "ไทย", "id": "Bahasa Indonesia",
}

// 岛（React）用到的界面文字：在服务端按页面语言取好，随页面下发。
var islandStrings = []string{"文档", "上一篇", "下一篇", "Markdown 版本", "最后更新", "面包屑", "相邻文档", "打开文档树", "首页", "查看详情",
	"上报滥用信号", "进入文档", "篇文档", "从一个问题开始", "介绍一下《{0}》", "直接告诉我你想了解什么，我会查阅文档、整理答案并附上来源。",
	"准备回答", "压缩早期对话", "阅读全站指南", "阅读分区指南", "阅读文档", "查找文档", "浏览目录", "继续阅读", "分析资料", "整理引用", "未命中缓存", "思考与工具", "工具调用", "进行中", "已完成", "已跳过", "失败", "已停止", "阅读进度", "字", "正在重新连接…",
	"进入 wiki", "链接", "你可以这样问", "这个站点有哪些内容？", "我应该从哪里开始？", "帮我梳理主要概念",
	"AI 问答", "新对话", "发送", "关闭", "停止", "问问这个站点的文档…", "来源：", "这次没有回答成功（", "），请稍后再试。", "回答连接失败（", "请求失败（", "服务正在更新，请稍后再试。",
	"人机验证没有完成", "人机验证无法在此浏览器运行", "思考中…", "思考过程", "理解问题", "阅读当前页面", "查找已有回答", "命中缓存", "放大", "还原", "回到最新", "检索相关文档", "整理回答", "当前页面", "有帮助", "没帮助", "感谢反馈", "回答由 AI 生成，可能有误，请以文档原文为准。",
	"亮 / 暗", "浅色", "深色", "跟随系统", "语言", "文档树", "本页目录", "复制代码", "已复制", "复制失败，请打开 Markdown 版本", "复制为 Markdown", "视频播放器",
	"要切换到这种语言阅读吗？", "切换", "保持当前语言", "搜索", "搜索文档", "搜索文档…", "没有找到相关文档",
	"检索全文", "正在检索全文…", "全文检索", "标题匹配", "全文中没有找到相关内容", "全文检索暂时不可用，请稍后再试。", "正文匹配", "正在搜索正文…", "编辑此页", "回到顶部", "复制回答", "复制链接",
	"展开代码", "收起代码", "提问太频繁，请稍后再试。", "提问人数较多，请稍后再试。", "当前有正在回答的问题，请等它结束或先点停止。", "回答超时了，请缩短问题或稍后再试。", "问题内容不符合要求，请调整后再试。",
	"有什么想问的？", "回答只依据本站已发布的文档，并附上引用。", "每天 03:00 由 AI 根据文档更新", "参考文献", "查阅文档", "大家常问", "来自", "组织回答",
	"选一种你习惯的方式开始。", "坚守传统", "按目录读文档，自己找答案", "搜索文档标题和正文", "还没有已发布文档。", "浏览全部文档",
	"拥抱 AI", "直接提问，回答附上文档出处", "问点什么，比如：怎么部署？", "提问", "每天 03:00 更新", "进入 AI 问答", "回答由 AI 生成，请以原文为准", "站长还没有开启 AI 问答。",
}

// languagePromptKeys 是语言建议弹窗的文字：弹窗同时用当前语言和建议语言各写一遍。
var languagePromptKeys = []string{"要切换到这种语言阅读吗？", "切换", "保持当前语言"}

func newShell(in ComposeHTMLInput, kind string) shell {
	s := shell{
		Locale: in.Locale, Dir: textDirection(in.Locale), Kind: kind, DocumentID: in.DocumentID,
		Head: template.HTML(in.Metadata), Announcement: template.HTML(in.Announcement), Footer: template.HTML(in.Footer),
		SiteName: in.SiteName, LogoURL: in.LogoURL, HomeURL: "/" + in.Locale + "/", AskURL: in.AskURL, SourceURL: in.SourceCodeURL,
		AIEnabled: in.AIEnabled, HomeIsDocument: in.HomeIsDocument, catalog: in.UIStrings, Theme: in.Theme, HeaderLinks: in.HeaderLinks,
	}
	if s.SiteName == "" {
		s.SiteName = s.T("文档")
	}
	s.Mark = template.URL(siteMark(in.ThemeColor))
	// 没上传标志时，站标是品牌色方块里写站名的第一个字。
	for _, r := range strings.TrimSpace(s.SiteName) {
		s.MarkLetter = strings.ToUpper(string(r))
		break
	}
	if s.SourceURL == "" {
		s.SourceURL = defaultSourceCodeURL
	}
	if hexColor.MatchString(in.ThemeColor) {
		s.Accent = template.CSS(in.ThemeColor)
	}
	for _, link := range in.Languages {
		label := languageNames[link.Tag]
		if label == "" {
			label = link.Tag
		}
		s.Languages = append(s.Languages, languageItem{Tag: link.Tag, Href: link.Href, Label: label, Current: link.Tag == in.Locale, Prompt: link.Prompt})
	}
	ui := make(map[string]string, len(islandStrings))
	for _, key := range islandStrings {
		ui[key] = s.T(key)
	}
	config, _ := json.Marshal(map[string]any{
		"kind": kind, "locale": in.Locale, "documentId": in.DocumentID, "aiEnabled": in.AIEnabled, "indexingEnabled": !in.IndexingDisabled, "askUrl": in.AskURL,
		"languages": s.Languages, "ui": ui, "colorScheme": in.Theme.ColorScheme, "forcedScheme": in.Theme.Forced,
		"site": map[string]any{"name": s.SiteName, "homeUrl": s.HomeURL, "logoUrl": s.LogoURL, "markLetter": s.MarkLetter, "links": in.HeaderLinks, "homeIsDocument": in.HomeIsDocument},
	})
	s.Config = string(config)
	return s
}

// buildTree 按导航顺序组装文档树；当前文档的祖先默认展开。
func buildTree(nodes []NavigationNode, current string) (_ []treeNode, caught error) {
	defer try.Return(&caught)
	ordered := try.Value(navigationOrder(nodes))
	children := map[string][]NavigationNode{}
	byID := map[string]NavigationNode{}
	for _, node := range ordered {
		parent := ""
		if node.ParentID != nil {
			parent = *node.ParentID
		}
		children[parent] = append(children[parent], node)
		byID[node.DocumentID] = node
	}
	open := map[string]bool{}
	for id := current; id != ""; {
		node, ok := byID[id]
		if !ok || node.ParentID == nil {
			break
		}
		id = *node.ParentID
		open[id] = true
	}
	var build func(string) []treeNode
	build = func(parent string) []treeNode {
		out := make([]treeNode, 0, len(children[parent]))
		for _, node := range children[parent] {
			out = append(out, treeNode{Title: node.Title, URL: node.CanonicalPath, Current: node.DocumentID == current, Open: open[node.DocumentID] || node.DocumentID == current, Children: build(node.DocumentID)})
		}
		return out
	}
	return build(""), nil
}

// 代码高亮的配色：浅色 github、深色 github-dark，放进 components 层，正文排版里的背景与边框优先。
var codeHighlightCSS = func() string {
	var light, dark strings.Builder
	formatter := chromahtml.New(chromahtml.WithClasses(true))
	_ = formatter.WriteCSS(&light, styles.Get("github"))
	_ = formatter.WriteCSS(&dark, styles.Get("github-dark"))
	keep := func(css string) string {
		var out []string
		for _, line := range strings.Split(css, "\n") {
			if strings.Contains(line, "/* Background */") || strings.Contains(line, "/* PreWrapper */") {
				continue
			}
			out = append(out, line)
		}
		return strings.Join(out, "\n")
	}
	return "<style>@layer components{" + keep(light.String()) + strings.ReplaceAll(keep(dark.String()), ".chroma", ".dark .chroma") + "}</style>"
}()

// 已校验的绝对外链直接输出新标签页属性，禁用脚本时同样生效。
func externalLinkAttributes(href string) string {
	if strings.HasPrefix(href, "https://") || strings.HasPrefix(href, "http://") || strings.HasPrefix(href, "//") || strings.HasPrefix(href, "mailto:") {
		return ` target="_blank" rel="noopener noreferrer"`
	}
	return ""
}

func render(name string, data any) (string, error) {
	var out bytes.Buffer
	if err := pageTemplates.ExecuteTemplate(&out, name, data); err != nil {
		return "", platform.NewError(platform.CodeInternal, false, "PAGE_TEMPLATE_FAILED")
	}
	return out.String(), nil
}

// ComposeHTML 正文、导航及目录由 Go 完整输出，脚本只增强交互。
func ComposeHTML(ctx context.Context, op platform.OperationContext, in ComposeHTMLInput) (_ ComposeHTMLResult, caught error) {
	defer try.Return(&caught)
	tree := try.Value(buildTree(in.Navigation, in.DocumentID))
	page := docPage{shell: newShell(in, "doc"), Tree: tree, Title: in.Title, Body: template.HTML(in.SafeHTML), Untranslated: in.Untranslated}
	page.HasNav = len(tree) > 0
	if strings.Contains(in.SafeHTML, "class=\"code-block\"") {
		page.ExtraHead += template.HTML(codeHighlightCSS)
	}
	top, groups := 0, 0
	for _, item := range in.TOC {
		if top == 0 || item.Level < top {
			top = item.Level
		}
	}
	for _, item := range in.TOC {
		indent := ""
		switch item.Level {
		case 3:
			indent = "ms-3"
		case 4:
			indent = "ms-6"
		}
		if item.Level == top {
			groups++
		}
		page.TOC = append(page.TOC, tocLink{Label: item.Label, Anchor: item.Anchor, Indent: indent, Level: item.Level, Collapsed: item.Level > top && groups > 1})
	}
	for i, item := range in.Breadcrumbs {
		label := item.Label
		if i == 0 {
			label = page.T(label) // 第一项是固定的“首页”，其余是站长写的标题
		}
		page.Breadcrumbs = append(page.Breadcrumbs, crumb{Label: label, URL: item.URL, Current: i == len(in.Breadcrumbs)-1})
	}
	if len(page.Breadcrumbs) < 2 {
		page.Breadcrumbs = nil
	}
	if len(in.Previous) > 0 {
		page.Previous = &in.Previous[0]
	}
	if len(in.Next) > 0 {
		page.Next = &in.Next[0]
	}
	if safeLink(in.MarkdownURL) {
		page.MarkdownURL = in.MarkdownURL
	}
	if !in.UpdatedAt.IsZero() {
		page.Updated, page.UpdatedISO = in.UpdatedAt.UTC().Format("2006-01-02"), in.UpdatedAt.UTC().Format(time.RFC3339)
	}
	page.Config = withConfig(page.Config, "doc", map[string]any{
		"tree": page.Tree, "breadcrumbs": page.Breadcrumbs, "toc": page.TOC, "previous": page.Previous, "next": page.Next,
		"markdownUrl": page.MarkdownURL, "updated": page.Updated, "updatedIso": page.UpdatedISO, "title": page.Title, "untranslated": page.Untranslated,
	})
	html, err := render("doc", page)
	return ComposeHTMLResult{html}, err
}

// withConfig 把页面的结构化数据并进岛配置：文档树、面包屑、目录、上下篇和首页卡片由岛用 Fluent 组件渲染，
// 服务端输出的同一份链接留作无脚本时的内容和搜索引擎可读的导航。
func withConfig(raw, key string, value any) string {
	config := map[string]any{}
	if json.Unmarshal([]byte(raw), &config) != nil {
		return raw
	}
	config[key] = value
	out, err := json.Marshal(config)
	if err != nil {
		return raw
	}
	return string(out)
}

type statusPage struct {
	Locale, Dir, SiteName, Title, Hint, Home, Back string
	Code                                           int
}

// textDirection 是语言的书写方向：阿拉伯文等从右到左的语言返回 rtl，其余 ltr。
func textDirection(locale string) string {
	switch strings.SplitN(locale, "-", 2)[0] {
	case "ar", "he", "fa", "ur":
		return "rtl"
	}
	return "ltr"
}

// RenderStatusPage 404/410/暂时不可用等说明页，沿用公开站样式；路径语言已启用时回到该语言首页，否则回到根入口自动选语言。
func RenderStatusPage(ctx context.Context, locale string, code int, title, hint string) string {
	home := "/"
	siteName := ""
	if ctx != nil {
		siteName = loadSiteMeta(ctx).Name
		if directory, err := directoryFrom(ctx); err == nil && directory.Localization != nil {
			if snapshot, snapErr := readLanguageSnapshot(ctx, directory.Localization); snapErr == nil {
				for tag := range snapshot.versions {
					if strings.EqualFold(tag, locale) {
						locale = tag
						home = "/" + url.PathEscape(tag) + "/"
						break
					}
				}
			}
		}
	}
	if locale == "" || languageNames[locale] == "" {
		locale = "zh-Hans"
	}
	var catalog map[string]string
	if ctx != nil && home != "/" {
		catalog = loadUIStrings(ctx, locale)
	}
	page := statusPage{Locale: locale, Dir: textDirection(locale), SiteName: siteName, Code: code, Title: uiText(locale, catalog, title), Hint: uiText(locale, catalog, hint), Home: home, Back: uiText(locale, catalog, "回到首页")}
	html, err := render("status", page)
	if err != nil {
		return "<!doctype html><title>" + template.HTMLEscapeString(page.Title) + "</title><h1>" + template.HTMLEscapeString(page.Title) + "</h1>"
	}
	return html
}

// safeLink 只接受明确协议和单斜杠同源路径；不输出未知资源地址。
func safeLink(raw string) bool {
	if raw == "" || strings.TrimSpace(raw) != raw || strings.ContainsAny(raw, "\\\x00\r\n\t") {
		return false
	}
	if strings.HasPrefix(raw, "/") {
		return !strings.HasPrefix(raw, "//")
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.User != nil {
		return false
	}
	switch parsed.Scheme {
	case "https", "http":
		return parsed.Host != ""
	case "mailto":
		return parsed.Opaque != ""
	}
	return false
}

// siteMark 按站点主题色生成默认标志的 data URI；主题色无效时用近黑色。
func siteMark(themeColor string) string {
	if !hexColor.MatchString(themeColor) {
		themeColor = "#171717"
	}
	svg := platform.DefaultSiteMarkSVG(themeColor)
	return "data:image/svg+xml," + strings.NewReplacer("#", "%23", "<", "%3C", ">", "%3E").Replace(svg)
}

type AlternateLocale struct {
	Locale string `json:"locale"`
	URL    string `json:"url"`
}
