package publicsite

import (
	"context"
	"encoding/json"
	"html"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/theme"
	"nice-wiki/libs/platform/try"
)

// 站点外观（docs/theme-standard.md）：site-config 告诉我们用哪个外观包（摘要），包按摘要取一次后常驻内存（内容不可变）。
// 页面上：<html> 挂版式开关，<head> 内联配色/字体样式，有 theme.css 时以 /_theme/<摘要>/theme.css 引入。

// siteTheme 是渲染一页需要的外观信息。
type siteTheme struct {
	Look        theme.Look
	Home        *theme.Home
	AssetBase   string
	CSS         template.CSS // 由 theme.json 生成的内联样式
	Stylesheet  string       // 补充样式表地址，没有为空
	ColorScheme string       // 访客默认明暗：system | light | dark
	Forced      string       // 外观只支持一种配色时为那一种，服务端直接写到 <html> 上
}

var (
	appearanceCache struct {
		sync.Mutex
		digest, scheme string
		expires        time.Time
	}
	// packageCache 按摘要缓存外观包；包内容由摘要决定，不会过期，超过上限时整体清空。
	packageCache = struct {
		sync.Mutex
		entries map[string]*theme.Package
	}{entries: map[string]*theme.Package{}}
)

const maxCachedPackages = 64

// readAppearanceCached 读站点当前外观的摘要与默认明暗，短缓存；改外观后几秒内生效。
func readAppearanceCached(ctx context.Context) (string, string, bool) {
	appearanceCache.Lock()
	if time.Now().Before(appearanceCache.expires) {
		digest, scheme := appearanceCache.digest, appearanceCache.scheme
		appearanceCache.Unlock()
		return digest, scheme, true
	}
	appearanceCache.Unlock()
	directory, err := directoryFrom(ctx)
	if err != nil || directory.SiteConfig == nil {
		return "", "", false
	}
	raw, err := directory.SiteConfig.ReadPublicAppearance(ctx)
	if err != nil {
		return "", "", false
	}
	var result struct {
		ThemeDigest string `json:"themeDigest"`
		ColorScheme string `json:"colorScheme"`
	}
	if json.Unmarshal(raw, &result) != nil {
		return "", "", false
	}
	appearanceCache.Lock()
	appearanceCache.digest, appearanceCache.scheme, appearanceCache.expires = result.ThemeDigest, result.ColorScheme, time.Now().Add(5*time.Second)
	appearanceCache.Unlock()
	return result.ThemeDigest, result.ColorScheme, true
}

// themePackage 按摘要取外观包：内置外观直接用，其余向 site-config 取一次后缓存。取不到返回 nil。
func themePackage(ctx context.Context, digest string) *theme.Package {
	if pkg := theme.Builtin(digest); pkg != nil {
		return pkg
	}
	if !theme.ValidDigest(digest) {
		return nil
	}
	key := digest
	packageCache.Lock()
	pkg := packageCache.entries[key]
	packageCache.Unlock()
	if pkg != nil {
		return pkg
	}
	directory, err := directoryFrom(ctx)
	if err != nil || directory.SiteConfig == nil {
		return nil
	}
	response, err := directory.SiteConfig.ReadThemePackage(ctx, digest)
	if err != nil {
		return nil
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, theme.MaxPackageBytes+1))
	if err != nil {
		return nil
	}
	pkg, err = theme.Parse(raw)
	if err != nil || pkg.Digest != digest {
		return nil
	}
	packageCache.Lock()
	if len(packageCache.entries) >= maxCachedPackages {
		packageCache.entries = map[string]*theme.Package{}
	}
	packageCache.entries[key] = pkg
	packageCache.Unlock()
	return pkg
}

// loadSiteTheme 取站点外观；读不到时用默认外观，页面照常渲染。
func loadSiteTheme(ctx context.Context) siteTheme {
	pkg, scheme := theme.Default(), "system"
	if digest, colorScheme, ok := readAppearanceCached(ctx); ok {
		if found := themePackage(ctx, digest); found != nil {
			pkg = found
		}
		scheme = colorScheme
	}
	base := "/_theme/" + pkg.Digest + "/"
	view := siteTheme{Look: pkg.Look(), Home: pkg.Manifest.Home, AssetBase: base, CSS: template.CSS(pkg.HeadCSS(base)), ColorScheme: scheme}
	if pkg.Manifest.Stylesheet != "" {
		view.Stylesheet = base + pkg.Manifest.Stylesheet
	}
	if schemes := pkg.Manifest.ColorSchemes; len(schemes) == 1 {
		view.Forced = schemes[0]
	}
	return view
}

// ServeThemeFile 处理 /_theme/<摘要>/<文件>：只提供本站当前可用的外观包里允许对外的文件，按不可变资源缓存。
func ServeThemeFile(ctx context.Context, w http.ResponseWriter, digest, name string) {
	pkg := themePackage(ctx, digest)
	if pkg == nil || !theme.Servable(name) || pkg.Files[name] == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", theme.ContentType(name))
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(pkg.Files[name])
}

type RenderAnnouncementInput struct {
	AnnouncementID, Text, Link string
	StartAt, EndAt             string
	Now                        time.Time
}
type RenderAnnouncementResult struct {
	HTML    string
	Visible bool
}

// RenderAnnouncement 使用左闭右开的时间窗，关闭状态只存浏览器本机。
func RenderAnnouncement(ctx context.Context, op platform.OperationContext, in RenderAnnouncementInput) (_ RenderAnnouncementResult, caught error) {
	defer try.Return(&caught)
	start, err := time.Parse(time.RFC3339Nano, in.StartAt)
	try.RejectIf(err != nil, platform.CodeValidation, false, "INVALID_WINDOW")
	end, err := time.Parse(time.RFC3339Nano, in.EndAt)
	try.RejectIf(err != nil || !end.After(start), platform.CodeValidation, false, "INVALID_WINDOW")
	if in.Now.Before(start) || !in.Now.Before(end) {
		return RenderAnnouncementResult{}, nil
	}
	text := `<span>` + html.EscapeString(in.Text) + `</span>`
	if in.Link != "" {
		try.RejectIf(!safeLink(in.Link), platform.CodeValidation, false, "INVALID_LINK")
		text += `<a class="nw-announcement-link" href="` + html.EscapeString(in.Link) + `"` + externalLinkAttributes(in.Link) + `>查看详情</a>`
	}
	// 关闭状态只存浏览器本机；紧跟一段内联脚本，在页面脚本加载前就把已关闭的横幅藏起来，避免闪一下。
	megaphone := `<svg class="nw-announcement-icon" viewBox="0 0 16 16" fill="currentColor" aria-hidden="true"><path d="M13.5 2.06a.5.5 0 0 1 .5.5v10.88a.5.5 0 0 1-.66.47L9.6 12.65a2.5 2.5 0 0 1-4.85-.93v-.62l-2.38-.82A.5.5 0 0 1 2 9.8V6.2a.5.5 0 0 1 .37-.48l10.97-3.64a.5.5 0 0 1 .16-.02M5.75 11.45v.27a1.5 1.5 0 0 0 2.9.6zM13 3.25 3 6.57v2.86l10 3.32z"/></svg>`
	markup := `<aside data-announcement="` + html.EscapeString(in.AnnouncementID) + `" class="nw-announcement">` + megaphone + text +
		`<button type="button" data-dismiss-announcement class="nw-announcement-close" aria-label="关闭公告">` +
		`<svg class="size-4" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round"><path d="m4 4 8 8M12 4l-8 8"/></svg></button></aside>` +
		`<script>(function(s){var a=s.previousElementSibling;try{if(localStorage.getItem('announcement:'+a.dataset.announcement)==='closed')a.hidden=true}catch(e){}})(document.currentScript)</script>`
	return RenderAnnouncementResult{markup, true}, nil
}

// loadAnnouncement 读取站点配置里的公告横幅；没有、未启用、不在时间窗内或读取失败都返回空串，不影响页面。
func loadAnnouncement(ctx context.Context, op platform.OperationContext, locale string, catalog map[string]string) string {
	directory, err := directoryFrom(ctx)
	if err != nil || directory.SiteConfig == nil {
		return ""
	}
	raw, ok := readSiteConfigCached(ctx)
	if !ok {
		return ""
	}
	var config struct {
		Config struct {
			Banner *struct {
				AnnouncementID string  `json:"announcementId"`
				RevisionID     string  `json:"revisionId"`
				BodyHash       string  `json:"bodyHash"`
				Enabled        bool    `json:"enabled"`
				StartsAt       *string `json:"startsAt"`
				EndsAt         *string `json:"endsAt"`
			} `json:"banner"`
		} `json:"config"`
	}
	if json.Unmarshal(raw, &config) != nil || config.Config.Banner == nil || !config.Config.Banner.Enabled {
		return ""
	}
	banner := config.Config.Banner
	response, err := directory.SiteConfig.ReadConfigObject(ctx, banner.RevisionID, url.Values{"version": []string{"1"}, "expectedHash": []string{banner.BodyHash}})
	if err != nil {
		return ""
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 16<<10))
	if err != nil {
		return ""
	}
	var content struct {
		Text   string `json:"text"`
		Target *struct {
			Kind string `json:"kind"`
			URL  string `json:"url"`
		} `json:"target"`
	}
	if json.Unmarshal(body, &content) != nil || content.Text == "" {
		return ""
	}
	input := RenderAnnouncementInput{AnnouncementID: banner.AnnouncementID, Text: content.Text, StartAt: "1970-01-01T00:00:00Z", EndAt: "9999-12-31T00:00:00Z", Now: time.Now().UTC()}
	if banner.StartsAt != nil {
		input.StartAt = *banner.StartsAt
	}
	if banner.EndsAt != nil {
		input.EndAt = *banner.EndsAt
	}
	if content.Target != nil && content.Target.Kind == "external" {
		input.Link = content.Target.URL
	}
	rendered, err := RenderAnnouncement(ctx, op, input)
	if err != nil || !rendered.Visible {
		return ""
	}
	markup := strings.Replace(rendered.HTML, `aria-label="关闭公告"`, `aria-label="`+html.EscapeString(uiText(locale, catalog, "关闭"))+`"`, 1)
	return strings.Replace(markup, `>查看详情</a>`, `>`+html.EscapeString(uiText(locale, catalog, "查看详情"))+`</a>`, 1)
}

// qaAvailable 公开问答是否对访客开放（qa 已启用且模型任务可用）。
func qaAvailable(ctx context.Context, op platform.OperationContext) bool {
	directory, err := directoryFrom(ctx)
	return err == nil && directory.QA.Available(ctx, op)
}

// loadSuggestions 读取今天的推荐问题，给默认首页的「拥抱 AI」卡片用（最多三条）。
func loadSuggestions(ctx context.Context, op platform.OperationContext, _ string) []homeSuggestion {
	directory, err := directoryFrom(ctx)
	if err != nil {
		return nil
	}
	var out []homeSuggestion
	for _, item := range directory.QA.Suggestions(ctx, op) {
		if len(out) >= 3 {
			break
		}
		out = append(out, homeSuggestion{ID: item.SuggestionID, Question: item.Question, Source: item.SourceTitle})
	}
	return out
}

// languageLinks 列出已启用语言各自对应的本页地址（把路径开头的语言段换掉）；少于两种语言时返回空。
func languageLinks(ctx context.Context, canonicalPath, current string) []LanguageLink {
	directory, err := directoryFrom(ctx)
	if err != nil || directory.Localization == nil || !strings.HasPrefix(canonicalPath, "/"+current+"/") {
		return nil
	}
	snapshot, err := readLanguageSnapshot(ctx, directory.Localization)
	if err != nil || len(snapshot.versions) < 2 {
		return nil
	}
	tags := make([]string, 0, len(snapshot.versions))
	for tag := range snapshot.versions {
		tags = append(tags, tag)
	}
	sort.Strings(tags)
	rest := strings.TrimPrefix(canonicalPath, "/"+current)
	links := make([]LanguageLink, 0, len(tags))
	for _, tag := range tags {
		link := LanguageLink{Tag: tag, Href: "/" + tag + rest}
		if tag != current {
			catalog := loadUIStrings(ctx, tag)
			link.Prompt = make(map[string]string, len(languagePromptKeys))
			for _, key := range languagePromptKeys {
				link.Prompt[key] = uiText(tag, catalog, key)
			}
		}
		links = append(links, link)
	}
	return links
}

// siteForSEO 站点公开地址（去掉末尾斜杠），读取失败时不输出规范链接。
func siteForSEO(ctx context.Context) (_ string, caught error) {
	defer try.Return(&caught)
	directory := try.Value(directoryFrom(ctx))
	snapshot := try.Value(readSiteSnapshot(ctx, directory.SiteConfig))
	return strings.TrimRight(snapshot.publicBaseURL, "/"), nil
}

const defaultSourceCodeURL = "https://github.com/Uniseem/nice-wiki"

// loadFooter 读取站点配置里的页脚：返回站长写的部分（版权、自定义外链、ICP 备案）的 HTML 和源码链接地址。
// 读取失败或没配置时返回空串和默认源码链接，不影响页面。
func loadFooter(ctx context.Context, op platform.OperationContext) (string, string) {
	raw, ok := readSiteConfigCached(ctx)
	if !ok {
		return "", defaultSourceCodeURL
	}
	var config struct {
		Config struct {
			Footer *struct {
				Copyright string `json:"copyright"`
				Links     []struct {
					Text   string `json:"text"`
					Target struct {
						Kind string `json:"kind"`
						URL  string `json:"url"`
						Href string `json:"href"`
					} `json:"target"`
				} `json:"links"`
				ICPNumber     *string `json:"icpNumber"`
				ICPLink       *string `json:"icpLink"`
				SourceCodeURL string  `json:"sourceCodeURL"`
			} `json:"footer"`
		} `json:"config"`
	}
	if json.Unmarshal(raw, &config) != nil || config.Config.Footer == nil {
		return "", defaultSourceCodeURL
	}
	footer := config.Config.Footer
	var parts []string
	if text := strings.TrimSpace(footer.Copyright); text != "" {
		parts = append(parts, html.EscapeString(text))
	}
	for _, link := range footer.Links {
		target := link.Target.URL
		if target == "" {
			target = link.Target.Href
		}
		if link.Target.Kind == "external" && strings.HasPrefix(target, "https://") && safeLink(target) {
			parts = append(parts, "<a href=\""+html.EscapeString(target)+"\" target=\"_blank\" rel=\"noopener noreferrer\">"+html.EscapeString(link.Text)+"</a>")
		}
	}
	if footer.ICPNumber != nil && strings.TrimSpace(*footer.ICPNumber) != "" {
		label := html.EscapeString(*footer.ICPNumber)
		if footer.ICPLink != nil && strings.HasPrefix(*footer.ICPLink, "https://") && safeLink(*footer.ICPLink) {
			label = "<a href=\"" + html.EscapeString(*footer.ICPLink) + "\" target=\"_blank\" rel=\"noopener noreferrer\">" + label + "</a>"
		}
		parts = append(parts, label)
	}
	source := defaultSourceCodeURL
	if footer.SourceCodeURL != "" && (strings.HasPrefix(footer.SourceCodeURL, "https://") || strings.HasPrefix(footer.SourceCodeURL, "http://")) && safeLink(footer.SourceCodeURL) {
		source = footer.SourceCodeURL
	}
	return strings.Join(parts, " · "), source
}

type landingPage struct {
	homePage
	Layout, Image, ImageAlt string
	Sections                []landingSection
	Actions                 []landingLink
}

type landingSection struct {
	Kind, Title, Text string
	Links             []landingLink
}

type landingLink struct {
	Title, Text, Href string
	Secondary         bool
}

func buildLanding(ctx context.Context, page homePage, meta siteMeta, nodes []NavigationNode) landingPage {
	home := meta.Theme.Home
	if home == nil {
		home = &theme.Home{Layout: "centered", Sections: []theme.HomeSection{{Kind: "hero"}, {Kind: "documents"}}}
	}
	out := landingPage{homePage: page, Layout: home.Layout, Actions: landingActions(ctx, page, len(meta.Home.Buttons) > 0)}
	out.HasFooter = true
	if meta.Home.PageLayout != "" {
		out.Layout = meta.Home.PageLayout
	}
	if home.Image != "" {
		out.Image, out.ImageAlt = meta.Theme.AssetBase+home.Image, home.ImageAlt.In(page.Locale)
	}
	for _, block := range home.Sections {
		section := landingSection{Kind: block.Kind, Title: block.Title.In(page.Locale), Text: block.Text.In(page.Locale)}
		switch block.Kind {
		case "documents":
			if section.Title == "" {
				section.Title = page.T("文档")
			}
			limit := block.Limit
			if limit == 0 {
				limit = 6
			}
			// 优先展示顶层章节，让首次进站的访客看清全站目录骨架；顶层不足时再按顺序补子文档，并附上已有的文档摘要。
			picked := make([]NavigationNode, 0, min(limit, len(nodes)))
			for _, node := range nodes {
				if len(picked) >= limit {
					break
				}
				if node.ParentID == nil {
					picked = append(picked, node)
				}
			}
			for _, node := range nodes {
				if len(picked) >= limit {
					break
				}
				if node.ParentID != nil {
					picked = append(picked, node)
				}
			}
			for _, node := range picked {
				section.Links = append(section.Links, landingLink{Title: node.Title, Text: node.SEODescription, Href: node.CanonicalPath})
			}
			if len(section.Links) == 0 {
				continue
			}
		case "links":
			for _, link := range block.Links {
				href := link.Href
				switch href {
				case "$docs":
					href = page.WikiURL
				case "$ask":
					href = page.AskURL
				}
				if href != "" {
					section.Links = append(section.Links, landingLink{Title: link.Title.In(page.Locale), Text: link.Text.In(page.Locale), Href: href})
				}
			}
			if len(section.Links) == 0 {
				continue
			}
		}
		out.Sections = append(out.Sections, section)
	}
	return out
}

func landingActions(ctx context.Context, page homePage, hasCustomActions bool) []landingLink {
	var actions []landingLink
	if hasCustomActions {
		if directory, err := directoryFrom(ctx); err == nil && directory.SiteConfig != nil {
			raw, err := directory.SiteConfig.ReadPublicHome(ctx, url.Values{"language": {page.Locale}})
			var snapshot struct {
				Home struct {
					Buttons []struct {
						Text, Style string
						Disabled    bool
						Href        string
					}
				}
			}
			if err == nil && json.Unmarshal(raw, &snapshot) == nil {
				for _, button := range snapshot.Home.Buttons {
					if !button.Disabled && button.Href != "" {
						actions = append(actions, landingLink{Title: button.Text, Href: button.Href, Secondary: button.Style == "secondary"})
					}
				}
			}
		}
	}
	if len(actions) == 0 {
		if page.WikiURL != "" {
			actions = append(actions, landingLink{Title: page.T("进入文档"), Href: page.WikiURL})
		}
		if page.AskURL != "" {
			actions = append(actions, landingLink{Title: page.T("AI 问答"), Href: page.AskURL, Secondary: page.WikiURL != ""})
		}
	}
	return actions
}
