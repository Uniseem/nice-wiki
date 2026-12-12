// Package app 装配 public-site 的启动依赖。
package app

import (
	"context"
	"net/url"
	"path/filepath"
	"strings"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/serviceclient"
	publicsite "nice-wiki/modules/public-site/internal"
	"nice-wiki/modules/public-site/internal/gen"
	"nice-wiki/modules/public-site/internal/transport"
)

// ModuleSlug 是本域固定的服务身份。
const ModuleSlug = "public-site"

// BuildApplication 校验 public-site 启动配置，装配服务依赖与业务入口。
func BuildApplication(ctx context.Context, config platform.ServiceConfig) (*transport.Application, error) {
	if err := validateConfig(config); err != nil {
		return nil, err
	}
	if err := lifecycle.EnsurePrivateDataLayout(config.DataRoot); err != nil {
		return nil, err
	}
	anchors, key, err := lifecycle.LoadServiceReferences(config)
	if err != nil {
		return nil, err
	}
	if err = requireEndpoints(config); err != nil {
		return nil, err
	}
	runtimeClient, view, err := lifecycle.OpenRuntime(ctx, config, key)
	if err != nil {
		return nil, err
	}
	clients := assembleClients(config, key)
	if err = clients.ready(); err != nil {
		return nil, err
	}
	application := transport.NewApplication(config, runtimeClient, view.DataEpoch, true, true, true)
	if err = transport.BindRoutes(application, anchors, clients.directory()); err != nil {
		return nil, err
	}
	return application, nil
}

type domainClients struct {
	content      *gen.ContentClient
	siteConfig   *gen.SiteConfigClient
	localization *gen.LocalizationClient
	identity     *gen.IdentityClient
	media        *gen.MediaClient
	jobs         *gen.JobsClient
	analytics    *gen.AnalyticsClient
	qaBase       string
	qaKey        platform.SigningKey
}

func assembleClients(config platform.ServiceConfig, key platform.SigningKey) domainClients {
	clients := domainClients{
		content:      serviceclient.NewContentClient(config.Dependencies["content"], ModuleSlug, key),
		siteConfig:   serviceclient.NewSiteConfigClient(config.Dependencies["site-config"], ModuleSlug, key),
		localization: serviceclient.NewLocalizationClient(config.Dependencies["localization"], ModuleSlug, key),
		identity:     serviceclient.NewIdentityClient(config.Dependencies["identity"], ModuleSlug, key),
		media:        serviceclient.NewMediaClient(config.Dependencies["media"], ModuleSlug, key),
		jobs:         serviceclient.NewJobsClient(config.Dependencies["jobs"], ModuleSlug, key),
		qaBase:       config.Dependencies["qa"],
		qaKey:        key,
	}
	if config.Dependencies["analytics"] != "" {
		clients.analytics = serviceclient.NewAnalyticsClient(config.Dependencies["analytics"], ModuleSlug, key)
	}
	return clients
}

func (c domainClients) ready() error {
	if c.content == nil || c.siteConfig == nil || c.localization == nil || c.identity == nil || c.media == nil || c.jobs == nil {
		return platform.NewError(platform.CodeDependencyUnavailable, true, "权威依赖客户端未装配")
	}
	// analytics 是可选依赖，允许保持 nil；读取只为保留装配结果。
	_ = c.analytics
	return nil
}

func (c domainClients) directory() publicsite.LinkDirectory {
	return publicsite.LinkDirectory{
		SiteConfig:   c.siteConfig,
		Content:      c.content,
		Localization: c.localization,
		Media:        c.media,
		Identity:     c.identity,
		QA:           publicsite.NewQAProbe(c.qaBase, ModuleSlug, c.qaKey),
	}
}

func validateConfig(config platform.ServiceConfig) error {
	if config.Module != ModuleSlug {
		return platform.NewError(platform.CodeValidation, false, "配置module与本域服务身份不符")
	}
	if config.Listen == "" || config.DataRoot == "" || !filepath.IsAbs(config.DataRoot) {
		return platform.NewError(platform.CodeValidation, false, "本域监听或数据目录配置不合法")
	}
	if config.TrustAnchorRef == "" || config.SigningKeyRef == "" {
		return platform.NewError(platform.CodeValidation, false, "本域服务身份引用不完整")
	}
	if config.Dependencies == nil {
		return platform.NewError(platform.CodeDependencyUnavailable, true, "公开站点权威依赖不可用")
	}
	return nil
}

func requireEndpoints(config platform.ServiceConfig) error {
	required := []string{"content", "site-config", "localization", "identity", "media", "jobs"}
	for _, name := range required {
		if err := requireEndpoint(config.Dependencies[name]); err != nil {
			return platform.NewError(platform.CodeDependencyUnavailable, true, "缺少%s依赖地址", name)
		}
	}
	if raw := config.Dependencies["analytics"]; raw != "" {
		if err := requireEndpoint(raw); err != nil {
			return platform.NewError(platform.CodeDependencyUnavailable, true, "analytics依赖地址不合法")
		}
	}
	return nil
}

func requireEndpoint(raw string) error {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Host == "" || parsed.User != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return platform.NewError(platform.CodeDependencyUnavailable, true, "权威依赖地址不可用")
	}
	return nil
}
