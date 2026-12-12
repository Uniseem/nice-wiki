package siteconfig

import (
	"encoding/json"
	"net/url"
	"strings"
	"unicode"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/site-config/internal/gen"
)

type NormalizeBaseURLInput struct {
	URL            gen.SafeURL `json:"url"`
	AllowLocalHTTP bool        `json:"allowLocalHTTP"`
}
type NormalizeBaseURLResult struct {
	Normalized gen.SafeURL `json:"normalized"`
}

type ValidateSiteConfigInput struct {
	Config         gen.SiteConfig `json:"config"`
	AllowLocalHTTP bool           `json:"allowLocalHTTP"`
}
type ValidateSiteConfigResult struct {
	Valid bool `json:"valid"`
}

// NormalizeBaseURL 将受信能力传给平台统一URL/IDNA边界，不手造URL解析机制。
func NormalizeBaseURL(input NormalizeBaseURLInput) (NormalizeBaseURLResult, error) {
	normalized, err := lifecycle.NormalizePublicURL(input.URL, input.AllowLocalHTTP)
	if err != nil {
		return NormalizeBaseURLResult{}, err
	}
	return NormalizeBaseURLResult{Normalized: normalized}, nil
}

// ValidateSiteConfig 信任入口或持久IO已经校验的结构，仅检查聚合语义。
func ValidateSiteConfig(input ValidateSiteConfigInput) (_ ValidateSiteConfigResult, caught error) {
	defer try.Return(&caught)
	config := input.Config
	if _, err := NormalizeBaseURL(NormalizeBaseURLInput{URL: config.PublicBaseURL, AllowLocalHTTP: input.AllowLocalHTTP}); err != nil {
		return ValidateSiteConfigResult{}, err
	}
	language := try.Value(ValidateLanguageTag(ValidateLanguageTagInput{Language: config.BaseLanguage}))
	try.RejectIf(language.Canonical != config.BaseLanguage, platform.CodeValidation, false, "配置基准语言必须使用规范tag")
	template := strings.NewReplacer("{title}", "", "{site}", "").Replace(config.TitleTemplate)
	try.RejectIf(strings.ContainsAny(template, "{}"), platform.CodeValidation, false, "标题模板只允许title/site占位符")
	if _, _, err := validateHomeStructure(config.Home); err != nil {
		return ValidateSiteConfigResult{}, err
	}
	ids := map[string]bool{}
	for _, link := range config.Footer.Links {
		try.RejectIf(ids[link.LinkId], platform.CodeValidation, false, "页脚链接ID重复")
		ids[link.LinkId] = true
		try.Check(validateConfigLink(link.Target))
	}
	try.Check(validateConfigWebLink(config.Footer.SourceCodeURL, false))
	if config.Footer.IcpLink != nil {
		try.Check(validateConfigWebLink(*config.Footer.IcpLink, false))
	}
	if config.Banner != nil {
		try.RejectIf(config.Banner.SiteId != config.SiteId, platform.CodeValidation, false, "公告不属于当前站点")
		try.RejectIf(config.Banner.StartsAt != nil && config.Banner.EndsAt != nil && config.Banner.EndsAt.Before(*config.Banner.StartsAt), platform.CodeValidation, false, "公告结束时间早于开始时间")
	}
	return ValidateSiteConfigResult{Valid: true}, nil
}

func validateConfigLink(target gen.LinkTarget) (caught error) {
	defer try.Return(&caught)
	raw, err := target.MarshalJSON()
	try.RejectIf(err != nil, platform.CodeValidation, false, "配置链接无法序列化")
	var link struct {
		Kind string `json:"kind"`
		URL  string `json:"url"`
	}
	try.RejectIf(json.Unmarshal(raw, &link) != nil, platform.CodeValidation, false, "配置链接不合法")
	if link.Kind == "external" {
		return validateConfigWebLink(link.URL, true)
	}
	return nil
}

func validateConfigWebLink(raw string, allowMail bool) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(strings.IndexFunc(raw, unicode.IsControl) >= 0, platform.CodeValidation, false, "配置链接含控制字符")
	parsed, err := url.Parse(raw)
	try.RejectIf(err != nil || parsed.User != nil, platform.CodeValidation, false, "配置链接不合法")
	if parsed.Scheme == "mailto" && allowMail && parsed.Opaque != "" {
		return nil
	}
	try.RejectIf((parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Hostname() == "" || parsed.Opaque != "", platform.CodeValidation, false, "配置链接协议不受支持")
	return nil
}
