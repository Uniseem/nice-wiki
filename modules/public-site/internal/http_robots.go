package publicsite

import (
	"context"
	"encoding/json"
	"net/url"
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"sort"
	"strings"
)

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
