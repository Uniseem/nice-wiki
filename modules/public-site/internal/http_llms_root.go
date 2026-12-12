package publicsite

import (
	"context"
	"net/url"
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"sort"
	"strings"
)

type HandleLLMsRootInput struct{ DataEpoch string }
type HandleLLMsRootResult struct {
	Status int
	Text   string
}

// HandleLLMsRoot 只列启用语言的索引入口，不混合正文。
func HandleLLMsRoot(ctx context.Context, op platform.OperationContext, in HandleLLMsRootInput) (_ HandleLLMsRootResult, caught error) {
	defer try.Return(&caught)
	// 站点关闭“允许搜索引擎收录”时不提供这份面向爬虫的文件。
	if enabled, policyErr := readIndexingPolicy(ctx); policyErr != nil {
		return HandleLLMsRootResult{}, policyErr
	} else if !enabled {
		return HandleLLMsRootResult{Status: 404}, nil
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
	base, err := parsePublicBase(site.publicBaseURL)
	try.Check(err)
	var output strings.Builder
	output.WriteString("# 文档语言索引\n\n")
	for _, tag := range tags {
		prefix := strings.TrimRight(base.String(), "/") + "/" + url.PathEscape(tag)
		output.WriteString("- [" + tag + "](" + prefix + "/llms.txt) · [完整正文](" + prefix + "/llms-full.txt)\n")
	}
	err = confirmWatermarks(ctx, directory, site, languages)
	try.Check(err)
	return HandleLLMsRootResult{Status: 200, Text: output.String()}, nil
}
