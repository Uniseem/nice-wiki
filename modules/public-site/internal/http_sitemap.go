package publicsite

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"net/url"
	"reflect"
	"sort"
	"strings"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
)

type HandleSitemapIndexInput struct{ DataEpoch string }
type HandleSitemapIndexResult struct {
	Status int
	Xml    string
}
type HandleSitemapShardInput struct {
	Locale    string
	Shard     int
	DataEpoch string
}
type HandleSitemapShardResult struct {
	Status int
	Xml    string
}

// HandleSitemapIndex 按当前权威公开集合生成每语言固定分片地址。
func HandleSitemapIndex(ctx context.Context, op platform.OperationContext, in HandleSitemapIndexInput) (_ HandleSitemapIndexResult, caught error) {
	defer try.Return(&caught)
	// 站点关闭“允许搜索引擎收录”时不提供这份面向爬虫的文件。
	if enabled, policyErr := readIndexingPolicy(ctx); policyErr != nil {
		return HandleSitemapIndexResult{}, policyErr
	} else if !enabled {
		return HandleSitemapIndexResult{Status: 404}, nil
	}
	directory, err := directoryFrom(ctx)
	try.Check(err)
	site, err := readSiteSnapshot(ctx, directory.SiteConfig)
	try.Check(err)
	languages, err := readLanguageSnapshot(ctx, directory.Localization)
	try.Check(err)
	tags := make([]string, 0, len(languages.versions))
	for tag := range languages.versions {
		tags = append(tags, tag)
	}
	sort.Strings(tags)
	locations := make([]string, 0)
	for _, tag := range tags {
		entries := try.Value(BuildSitemapEntries(ctx, op, BuildSitemapEntriesInput{tag, string(in.DataEpoch)}))
		for shard := 0; shard*10000 < len(entries.Entries); shard++ {
			locations = append(locations, strings.TrimRight(site.publicBaseURL, "/")+"/sitemap/"+url.PathEscape(tag)+fmt.Sprintf("/%d.xml", shard))
		}
	}
	err = confirmWatermarks(ctx, directory, site, languages)
	try.Check(err)
	return HandleSitemapIndexResult{Status: 200, Xml: sitemapIndexXML(locations)}, nil
}

// HandleSitemapShard 越界不回退其他分片，所有条目在 BuildSitemapEntries 中最终重验。
func HandleSitemapShard(ctx context.Context, op platform.OperationContext, in HandleSitemapShardInput) (_ HandleSitemapShardResult, caught error) {
	defer try.Return(&caught)
	// 站点关闭“允许搜索引擎收录”时不提供这份面向爬虫的文件。
	if enabled, policyErr := readIndexingPolicy(ctx); policyErr != nil {
		return HandleSitemapShardResult{}, policyErr
	} else if !enabled {
		return HandleSitemapShardResult{Status: 404}, nil
	}
	try.RejectIf(in.Shard < 0, platform.CodeValidation, false, "INVALID_SHARD")
	entries := try.Value(BuildSitemapEntries(ctx, op, BuildSitemapEntriesInput{in.Locale, string(in.DataEpoch)}))
	if in.Shard >= len(entries.Entries)/10000+1 || in.Shard*10000 >= len(entries.Entries) {
		return HandleSitemapShardResult{Status: 404, Xml: ""}, nil
	}
	start := in.Shard * 10000
	end := start + 10000
	if end > len(entries.Entries) {
		end = len(entries.Entries)
	}
	return HandleSitemapShardResult{Status: 200, Xml: sitemapURLSetXML(entries.Entries[start:end])}, nil
}

func xmlText(value string) string {
	var output strings.Builder
	_ = xml.EscapeText(&output, []byte(value))
	return output.String()
}
func sitemapIndexXML(locations []string) string {
	var output strings.Builder
	output.WriteString(xml.Header + "<sitemapindex xmlns=\"http://www.sitemaps.org/schemas/sitemap/0.9\">")
	for _, location := range locations {
		output.WriteString("<sitemap><loc>" + xmlText(location) + "</loc></sitemap>")
	}
	output.WriteString("</sitemapindex>")
	return output.String()
}
func sitemapURLSetXML(entries []SitemapEntry) string {
	var output strings.Builder
	output.WriteString(xml.Header + "<urlset xmlns=\"http://www.sitemaps.org/schemas/sitemap/0.9\">")
	for _, entry := range entries {
		output.WriteString("<url><loc>" + xmlText(entry.Loc) + "</loc><lastmod>" + entry.Lastmod.UTC().Format(time.RFC3339Nano) + "</lastmod></url>")
	}
	output.WriteString("</urlset>")
	return output.String()
}

type HandleRobotsInput struct{ DataEpoch string }
type HandleRobotsResult struct {
	Status int
	Text   string
}

// readIndexingPolicy 读取站点唯一 indexingEnabled，不从派生缓存猜配置。
func readIndexingPolicy(ctx context.Context) (bool, error) {
	raw, ok := readSiteConfigCached(ctx)
	if !ok {
		return false, dependency("站点配置权威不可读")
	}
	var result struct {
		Config *struct {
			Enabled *bool `json:"indexingEnabled"`
		} `json:"config"`
	}
	if json.Unmarshal(raw, &result) != nil || result.Config == nil || result.Config.Enabled == nil {
		return false, dependency("索引策略权威不完整")
	}
	return *result.Config.Enabled, nil
}

// HandleRobots 显式列出 AI 爬虫；禁索引时所有主体均 Disallow，不输出私有服务地址。
func HandleRobots(ctx context.Context, op platform.OperationContext, in HandleRobotsInput) (_ HandleRobotsResult, caught error) {
	defer try.Return(&caught)
	directory, err := directoryFrom(ctx)
	try.Check(err)
	site, err := readSiteSnapshot(ctx, directory.SiteConfig)
	try.Check(err)
	languages, err := readLanguageSnapshot(ctx, directory.Localization)
	try.Check(err)
	enabled, err := readIndexingPolicy(ctx)
	try.Check(err)
	tags := make([]string, 0, len(languages.versions))
	for tag := range languages.versions {
		tags = append(tags, tag)
	}
	sort.Strings(tags)
	base, err := parsePublicBase(site.publicBaseURL)
	try.Check(err)
	prefix := strings.TrimRight(base.EscapedPath(), "/")
	var output strings.Builder
	for _, agent := range []string{"*", "GPTBot", "ChatGPT-User", "ClaudeBot", "PerplexityBot"} {
		output.WriteString("User-agent: " + agent + "\n")
		if enabled {
			output.WriteString("Allow: " + prefix + "/\nDisallow: " + prefix + "/admin/\nDisallow: " + prefix + "/v1/\n")
		} else {
			output.WriteString("Disallow: " + prefix + "/\n")
		}
		output.WriteString("\n")
	}
	if enabled {
		output.WriteString("Sitemap: " + strings.TrimRight(site.publicBaseURL, "/") + "/sitemap.xml\n")
		for _, tag := range tags {
			output.WriteString("Sitemap: " + strings.TrimRight(site.publicBaseURL, "/") + "/" + url.PathEscape(tag) + "/sitemap.xml\n")
		}
	}
	err = confirmWatermarks(ctx, directory, site, languages)
	try.Check(err)
	return HandleRobotsResult{Status: 200, Text: output.String()}, nil
}

type HandleLanguageSitemapInput struct {
	Locale    string
	DataEpoch string
}
type HandleLanguageSitemapResult struct {
	Status int
	Xml    string
}

// HandleLanguageSitemap 每语言不超过一万项时直接返回 urlset，超过时只列该语言分片。
func HandleLanguageSitemap(ctx context.Context, op platform.OperationContext, in HandleLanguageSitemapInput) (_ HandleLanguageSitemapResult, caught error) {
	defer try.Return(&caught)
	// 站点关闭“允许搜索引擎收录”时不提供这份面向爬虫的文件。
	if enabled, policyErr := readIndexingPolicy(ctx); policyErr != nil {
		return HandleLanguageSitemapResult{}, policyErr
	} else if !enabled {
		return HandleLanguageSitemapResult{Status: 404}, nil
	}
	entries := try.Value(BuildSitemapEntries(ctx, op, BuildSitemapEntriesInput{in.Locale, string(in.DataEpoch)}))
	if len(entries.Entries) <= 10000 {
		return HandleLanguageSitemapResult{Status: 200, Xml: sitemapURLSetXML(entries.Entries)}, nil
	}
	directory := try.Value(directoryFrom(ctx))
	site := try.Value(readSiteSnapshot(ctx, directory.SiteConfig))
	locations := make([]string, 0)
	for shard := 0; shard*10000 < len(entries.Entries); shard++ {
		locations = append(locations, strings.TrimRight(site.publicBaseURL, "/")+"/sitemap/"+url.PathEscape(in.Locale)+fmt.Sprintf("/%d.xml", shard))
	}
	return HandleLanguageSitemapResult{Status: 200, Xml: sitemapIndexXML(locations)}, nil
}

type SitemapEntry struct {
	Loc        string            `json:"loc"`
	Lastmod    time.Time         `json:"lastmod"`
	Alternates []AlternateLocale `json:"alternates"`
}
type BuildSitemapEntriesInput struct {
	Locale    string
	DataEpoch string
}
type BuildSitemapEntriesResult struct {
	Entries  []SitemapEntry
	Revision int
}

// BuildSitemapEntries 的 lastmod 只取精确发布正文的公开元数据，不用缓存时间。
func BuildSitemapEntries(ctx context.Context, op platform.OperationContext, in BuildSitemapEntriesInput) (_ BuildSitemapEntriesResult, caught error) {
	defer try.Return(&caught)
	nav := try.Value(BuildNavigation(ctx, op, BuildNavigationInput{in.Locale, in.DataEpoch, 10000}))
	directory := try.Value(directoryFrom(ctx))
	site := try.Value(readSiteSnapshot(ctx, directory.SiteConfig))
	base := try.Value(parsePublicBase(site.publicBaseURL))
	// lastmod 取公开树同一快照里的发布时间；逐篇读正文会让几百篇的站点 sitemap 超时。
	entries := make([]SitemapEntry, 0, len(nav.Tree))
	for _, node := range nav.Tree {
		relative := try.Value(url.Parse(node.CanonicalPath))
		entries = append(entries, SitemapEntry{base.ResolveReference(relative).String(), node.LastPublishedAt, []AlternateLocale{}})
	}
	again := try.Value(BuildNavigation(ctx, op, BuildNavigationInput{in.Locale, in.DataEpoch, 10000}))
	if again.Revision != nav.Revision || !reflect.DeepEqual(again.Tree, nav.Tree) {
		return BuildSitemapEntriesResult{}, stale()
	}
	if current, err := readSiteSnapshot(ctx, directory.SiteConfig); err != nil {
		return BuildSitemapEntriesResult{}, err
	} else if current != site {
		return BuildSitemapEntriesResult{}, stale()
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Loc < entries[j].Loc })
	return BuildSitemapEntriesResult{entries, nav.Revision}, nil
}
