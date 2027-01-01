// Package publicsite 实现公开链接的规范地址组合。
package publicsite

import (
	"context"
	"encoding/json"
	"html"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/text/language"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
)

// BuildCanonicalInput 是规范地址的已声明输入。baseURL 为已读取的 publicBaseURL。
type BuildCanonicalInput struct {
	BaseURL, CanonicalPath string
}

// BuildCanonicalResult 是不含 query 与 fragment 的原始绝对规范 URL。
type BuildCanonicalResult struct {
	CanonicalURL string
}

// BuildCanonical 把 publicBaseURL 的 basePath 与调用方语言规范路径恰好拼接一次。
// 输入没有配置对象 ID，因此不另调 readConfigObject，只信任传入的基址。
func BuildCanonical(ctx context.Context, op platform.OperationContext, in BuildCanonicalInput) (_ BuildCanonicalResult, caught error) {
	defer try.Return(&caught)
	_ = ctx
	_ = op
	base := try.Value(parsePublicBase(in.BaseURL))
	try.RejectIf(!validEncodedPath(in.CanonicalPath), platform.CodeValidation, false, "规范路径不合法")
	joined := try.Value(joinBaseOnce(base.EscapedPath(), in.CanonicalPath))
	absolute := *base
	absolute.RawQuery = ""
	absolute.Fragment = ""
	absolute.ForceQuery = false
	try.RejectIf(setEncodedPath(&absolute, joined) != nil, platform.CodeValidation, false, "规范路径不合法")
	try.RejectIf(absolute.RawQuery != "" || absolute.Fragment != "" || absolute.User != nil, platform.CodeValidation, false, "规范地址含查询或来源信息")
	return BuildCanonicalResult{CanonicalURL: absolute.String()}, nil
}

func parsePublicBase(raw string) (_ *url.URL, caught error) {
	defer try.Return(&caught)
	parsed, err := url.Parse(raw)
	try.RejectIf(err != nil || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "", platform.CodeValidation, false, "公开基址不合法")
	try.RejectIf(parsed.Scheme != "https" && parsed.Scheme != "http", platform.CodeValidation, false, "公开基址不合法")
	basePath := strings.TrimRight(parsed.EscapedPath(), "/")
	if basePath == "" {
		basePath = "/"
	}
	try.RejectIf(basePath != "/" && !validEncodedPath(basePath), platform.CodeValidation, false, "公开基址不合法")
	try.RejectIf(setEncodedPath(parsed, basePath) != nil, platform.CodeValidation, false, "公开基址不合法")
	return parsed, nil
}

func pathOrRoot(path string) string {
	if path == "" {
		return "/"
	}
	return path
}

func joinBaseOnce(basePath, canonicalPath string) (string, error) {
	basePath = pathOrRoot(basePath)
	if basePath == "/" {
		return canonicalPath, nil
	}
	basePath = strings.TrimRight(basePath, "/")
	if canonicalPath == basePath || strings.HasPrefix(canonicalPath, basePath+"/") {
		return "", platform.NewError(platform.CodeValidation, false, "规范路径已含基址")
	}
	return basePath + canonicalPath, nil
}

func setEncodedPath(target *url.URL, encoded string) error {
	decoded, err := url.PathUnescape(encoded)
	if err != nil || decoded == "" {
		if err == nil {
			return errPathMismatch
		}
		return err
	}
	target.Path = decoded
	target.RawPath = encoded
	if target.EscapedPath() != encoded {
		return errPathMismatch
	}
	return nil
}

var errPathMismatch = platform.NewError(platform.CodeValidation, false, "规范路径编码不稳定")

func validEncodedPath(encoded string) bool {
	if !strings.HasPrefix(encoded, "/") || strings.ContainsAny(encoded, "?#\\\x00") {
		return false
	}
	for _, segment := range strings.Split(encoded, "/")[1:] {
		if segment == "" || segment == "." || segment == ".." {
			return false
		}
		decoded, err := url.PathUnescape(segment)
		if err != nil || decoded == "" || decoded == "." || decoded == ".." || strings.ContainsAny(decoded, "/\\?#") {
			return false
		}
		for _, r := range decoded {
			if r <= 0x20 || r == 0x7f {
				return false
			}
		}
	}
	return true
}

var siteConfigCache = struct {
	sync.Mutex
	raw     json.RawMessage
	expires time.Time
}{}

// readSiteConfigCached 页面渲染里站点配置被好几处读取（公告、页脚、站点元信息），短缓存避免每页多次远程调用；改配置后几秒内生效。
func readSiteConfigCached(ctx context.Context) (json.RawMessage, bool) {
	siteConfigCache.Lock()
	if siteConfigCache.raw != nil && time.Now().Before(siteConfigCache.expires) {
		raw := siteConfigCache.raw
		siteConfigCache.Unlock()
		return raw, true
	}
	siteConfigCache.Unlock()
	directory, err := directoryFrom(ctx)
	if err != nil || directory.SiteConfig == nil {
		return nil, false
	}
	raw, err := directory.SiteConfig.ReadSiteConfig(ctx)
	if err != nil {
		return nil, false
	}
	siteConfigCache.Lock()
	siteConfigCache.raw, siteConfigCache.expires = raw, time.Now().Add(5*time.Second)
	siteConfigCache.Unlock()
	return raw, true
}

func (a *AssetVersionRef) url() string {
	if a == nil || a.AssetID == "" || a.SHA256 == "" {
		return ""
	}
	return "/v1/assets/" + a.AssetID + "/bytes?sha=" + a.SHA256
}

// siteMeta 站点级的展示信息：站名、标题模板、主题色、描述、站标/图标/分享图。
type siteMeta struct {
	Name, Description string
	TitleTemplate     string
	ThemeColor        string
	Logo, Favicon     *AssetVersionRef
	ShareImage        *AssetVersionRef
	Theme             siteTheme
	Home              homeSettings
}

type homeSettings struct {
	PageMode                string            `json:"pageMode"`
	PageLayout              string            `json:"pageLayout"`
	Buttons                 []json.RawMessage `json:"buttons"`
	HeaderLinks             []headerLink      `json:"headerLinks"`
	MainTitle               string            `json:"mainTitle"`
	Subtitle                string            `json:"subtitle"`
	BackgroundText          string            `json:"backgroundText"`
	TranslateBackgroundText bool              `json:"translateBackgroundText"`
	TextColor               string            `json:"textColor"`
	OverlayPercent          int               `json:"overlayPercent"`
	Background              struct {
		Kind  string `json:"kind"`
		Color string `json:"color"`
	} `json:"background"`
}

type headerLink struct {
	Text   string `json:"text"`
	URL    string `json:"url"`
	Icon   string `json:"icon"`
	NewTab *bool  `json:"newTab"`
}

func loadSiteMeta(ctx context.Context) siteMeta {
	raw, ok := readSiteConfigCached(ctx)
	if !ok {
		return siteMeta{Theme: loadSiteTheme(ctx)}
	}
	var envelope struct {
		Config struct {
			Name              string           `json:"name"`
			Description       string           `json:"description"`
			TitleTemplate     string           `json:"titleTemplate"`
			ThemeColor        string           `json:"themeColor"`
			Logo              *AssetVersionRef `json:"logo"`
			Favicon           *AssetVersionRef `json:"favicon"`
			DefaultShareImage *AssetVersionRef `json:"defaultShareImage"`
			Home              homeSettings     `json:"home"`
		} `json:"config"`
	}
	if json.Unmarshal(raw, &envelope) != nil {
		return siteMeta{Theme: loadSiteTheme(ctx)}
	}
	c := envelope.Config
	return siteMeta{Name: c.Name, Description: c.Description, TitleTemplate: c.TitleTemplate, ThemeColor: c.ThemeColor,
		Logo: c.Logo, Favicon: c.Favicon, ShareImage: c.DefaultShareImage, Theme: loadSiteTheme(ctx), Home: c.Home}
}

// pageTitle 按标题模板拼 <title>：{title} 换成文档标题，{site} 换成站名；没有站名或模板时只用文档标题。
func (m siteMeta) pageTitle(title string) string {
	if m.Name == "" || m.TitleTemplate == "" {
		return title
	}
	return strings.NewReplacer("{title}", title, "{site}", m.Name).Replace(m.TitleTemplate)
}

// headTags 输出主题色、图标、Open Graph 与 Twitter 卡片标签（值都已转义）。
func (m siteMeta) headTags(pageTitle, description, canonicalURL, baseURL string, documentImage ...*AssetVersionRef) string {
	var out strings.Builder
	if len(m.ThemeColor) == 7 && strings.HasPrefix(m.ThemeColor, "#") {
		out.WriteString("<meta name=\"theme-color\" content=\"" + html.EscapeString(m.ThemeColor) + "\">")
	}
	if icon := m.Favicon.url(); icon != "" {
		out.WriteString("<link rel=\"icon\" href=\"" + html.EscapeString(icon) + "\">")
	} else {
		out.WriteString("<link rel=\"icon\" type=\"image/svg+xml\" href=\"" + html.EscapeString(siteMark(m.ThemeColor)) + "\">")
	}
	out.WriteString("<meta property=\"og:type\" content=\"article\"><meta property=\"og:title\" content=\"" + html.EscapeString(pageTitle) + "\">")
	if description != "" {
		out.WriteString("<meta property=\"og:description\" content=\"" + html.EscapeString(description) + "\">")
	}
	if m.Name != "" {
		out.WriteString("<meta property=\"og:site_name\" content=\"" + html.EscapeString(m.Name) + "\">")
	}
	if canonicalURL != "" {
		out.WriteString("<meta property=\"og:url\" content=\"" + html.EscapeString(canonicalURL) + "\">")
	}
	shareImage := m.ShareImage
	if len(documentImage) > 0 && documentImage[0] != nil {
		shareImage = documentImage[0]
	}
	if image := shareImage.url(); image != "" {
		if strings.HasPrefix(image, "/") {
			image = strings.TrimRight(baseURL, "/") + image // Open Graph 要绝对地址
		}
		out.WriteString("<meta property=\"og:image\" content=\"" + html.EscapeString(image) + "\"><meta name=\"twitter:card\" content=\"summary_large_image\">")
	} else {
		out.WriteString("<meta name=\"twitter:card\" content=\"summary\">")
	}
	return out.String()
}

type SelectLocaleInput struct {
	Requested                string
	Available                []string
	Fallback, LanguageCookie string
	AcceptLanguage           string
}
type SelectLocaleResult struct {
	Selected         string
	RequiresRedirect bool
}

// SelectLocale 仅在根路径选择偏好；显式语言只接受启用项。
func SelectLocale(ctx context.Context, op platform.OperationContext, in SelectLocaleInput) (SelectLocaleResult, error) {
	available := make(map[string]string, len(in.Available))
	for _, tag := range in.Available {
		available[strings.ToLower(tag)] = tag
	}
	if in.Requested != "" {
		tag, ok := available[strings.ToLower(in.Requested)]
		if !ok {
			return SelectLocaleResult{}, platform.NewError(platform.CodeValidation, false, "LOCALE_UNSUPPORTED")
		}
		return SelectLocaleResult{Selected: tag}, nil
	}
	if tag, ok := available[strings.ToLower(in.LanguageCookie)]; ok {
		return SelectLocaleResult{Selected: tag, RequiresRedirect: true}, nil
	}
	// Accept-Language 交给标准语言匹配：按权重顺序，zh-CN/zh-Hans-CN/zh→简体、zh-TW/zh-Hant-TW→繁体（站点没有繁体时退到简体）、en-GB→en。
	tags := make([]language.Tag, 0, len(in.Available))
	originals := make([]string, 0, len(in.Available))
	for _, tag := range in.Available {
		if parsed, err := language.Parse(tag); err == nil {
			tags = append(tags, parsed)
			originals = append(originals, tag)
		}
	}
	if wanted, _, err := language.ParseAcceptLanguage(in.AcceptLanguage); err == nil && len(wanted) > 0 && len(tags) > 0 {
		// 按浏览器的优先级逐项匹配，避免低优先级的精确标签抢在地区变体前面。
		matcher := language.NewMatcher(tags)
		for _, preferred := range wanted {
			if preferred == language.Und {
				continue
			}
			base, _ := preferred.Base()
			_, index, confidence := matcher.Match(preferred)
			selectedBase, _ := tags[index].Base()
			if confidence != language.No && base == selectedBase {
				return SelectLocaleResult{originals[index], true}, nil
			}
		}
	}
	if selected, ok := available[strings.ToLower(in.Fallback)]; ok {
		return SelectLocaleResult{selected, true}, nil
	}
	return SelectLocaleResult{}, platform.NewError(platform.CodeValidation, false, "LOCALE_UNSUPPORTED")
}
