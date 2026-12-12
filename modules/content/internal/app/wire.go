// Package app 装配 content 域的启动依赖与运行权威客户端。
// 已实现的路由全部挂载，未实现的接口暂不注册。
package app

import (
	"context"
	"path/filepath"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/serviceclient"
	content "nice-wiki/modules/content/internal"
	"nice-wiki/modules/content/internal/gen"
	"nice-wiki/modules/content/internal/transport"
)

// ModuleSlug 是本域固定的服务身份。
const ModuleSlug = "content"

// BuildApplication 校验 content 启动配置，装配服务依赖与业务入口。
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
	runtimeClient, runtimeView, err := lifecycle.OpenRuntime(ctx, config, key)
	if err != nil {
		return nil, err
	}

	store, err := content.OpenDatabase(ctx, config.DataRoot, runtimeView.DataEpoch)
	if err != nil {
		return nil, err
	}
	editLocks, err := content.NewEditLockManager(store)
	if err != nil {
		return nil, err
	}
	retain := false
	defer func() {
		if !retain {
			_ = editLocks.CloseEditLocks()
			_ = store.CloseDatabase()
		}
	}()
	if err := store.RecoverDatabaseJournal(ctx); err != nil {
		return nil, err
	}

	var identity *gen.IdentityClient
	if endpoint := config.Dependencies["identity"]; endpoint != "" {
		identity = serviceclient.NewIdentityClient(endpoint, ModuleSlug, key)
	}
	referenceRuntime, err := content.NewReferenceRuntime(store, identity, key)
	if err != nil {
		return nil, err
	}
	window := lifecycle.CachedRuntime(runtimeClient)
	application := transport.NewApplication(config, runtimeClient, runtimeView.DataEpoch, true, true, true)
	if err = transport.RegisterReferenceRoutes(application, referenceRuntime, anchors); err != nil {
		return nil, err
	}
	treeRuntime, err := content.NewTreeRuntime(referenceRuntime, window)
	if err != nil {
		return nil, err
	}
	if endpoint := config.Dependencies["media"]; endpoint != "" {
		treeRuntime.Media = serviceclient.NewMediaClient(endpoint, ModuleSlug, key)
	}
	if endpoint := config.Dependencies["model-gateway"]; endpoint != "" {
		if treeRuntime.Models, err = content.NewModelRuntime(serviceclient.NewModelGatewayClient(endpoint, ModuleSlug, key), store); err != nil {
			return nil, err
		}
	}
	if err = transport.RegisterTreeRoutes(application, treeRuntime, anchors); err != nil {
		return nil, err
	}
	if err = transport.RegisterPublicationRoutes(application, treeRuntime, anchors); err != nil {
		return nil, err
	}
	if identity != nil {
		drafts := content.DraftRuntime{Store: store, Manager: editLocks, Identity: identity, SiteConfig: serviceclient.NewSiteConfigClient(config.Dependencies["site-config"], ModuleSlug, key), Media: treeRuntime.Media, WriteWindow: window}
		locks := content.EditLockRuntime{Manager: editLocks, Identity: identity, WriteWindow: window}
		if err = transport.RegisterDraftRoutes(application, drafts, locks, treeRuntime, anchors); err != nil {
			return nil, err
		}
	}

	jobsClient := serviceclient.NewJobsClient(config.Dependencies["jobs"], ModuleSlug, key)
	relay := content.RelayRuntime{Store: store, Jobs: jobsClient, WriteWindow: window}
	epoch := runtimeView.DataEpoch
	application.SetBackground([]platform.BackgroundTask{
		{Name: "content.relay-outbox", Run: func(ctx context.Context) error {
			return lifecycle.RunRecoveryLoop(ctx, platform.RecoveryLoopConfig{PollMillis: 1000, Runtime: window, Recover: func(batch context.Context) error {
				site, bound := store.SiteID(batch)
				if !bound {
					return nil
				}
				_, err := content.RelayOutbox(content.WithRelayRuntime(batch, relay), content.ServiceOperation(site, epoch), content.RelayOutboxInput{BatchLimit: 100})
				return err
			}})
		}},
		{Name: "content.expire-idle-locks", Run: func(ctx context.Context) error {
			return lifecycle.RunRecoveryLoop(ctx, platform.RecoveryLoopConfig{PollMillis: 5000, Runtime: window, Recover: func(batch context.Context) error {
				site, bound := store.SiteID(batch)
				if !bound {
					return nil
				}
				_, err := content.ExpireIdleLocks(content.WithEditLockRuntime(batch, content.EditLockRuntime{Manager: editLocks, Identity: identity, WriteWindow: window}), content.ServiceOperation(site, epoch), content.ExpireIdleLocksInput{Now: time.Now().UTC()})
				return err
			}})
		}},
	})
	retain = true
	application.OnShutdown(store.CloseDatabase)
	application.OnShutdown(editLocks.CloseEditLocks)
	return application, nil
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
	if config.Dependencies == nil || config.Dependencies["site-config"] == "" {
		return platform.NewError(platform.CodeDependencyUnavailable, true, "content运行权威不可用")
	}
	return nil
}
