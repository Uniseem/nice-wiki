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
	"nice-wiki/libs/platform/try"
	content "nice-wiki/modules/content/internal"
	"nice-wiki/modules/content/internal/gen"
	"nice-wiki/modules/content/internal/transport"
)

// ModuleSlug 是本域固定的服务身份。
const ModuleSlug = "content"

// BuildApplication 校验 content 启动配置，装配服务依赖与业务入口。
func BuildApplication(ctx context.Context, config platform.ServiceConfig) (_ *transport.Application, caught error) {
	defer try.Return(&caught)
	try.Check(validateConfig(config))
	try.Check(lifecycle.EnsurePrivateDataLayout(config.DataRoot))
	anchors, key := try.Pair(lifecycle.LoadServiceReferences(config))
	runtimeClient, runtimeView := try.Pair(lifecycle.OpenRuntime(ctx, config, key))

	store := try.Value(content.OpenDatabase(ctx, config.DataRoot, runtimeView.DataEpoch))
	editLocks := try.Value(content.NewEditLockManager(store))
	retain := false
	defer func() {
		if !retain {
			_ = editLocks.CloseEditLocks()
			_ = store.CloseDatabase()
		}
	}()
	try.Check(store.RecoverDatabaseJournal(ctx))

	var identity *serviceclient.IdentityClient
	if endpoint := config.Dependencies["identity"]; endpoint != "" {
		identity = serviceclient.NewIdentityClient(endpoint, ModuleSlug, key)
	}
	spec, err := gen.GetSwagger()
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "内容服务 HTTP 规格不可读")
	window := lifecycle.CachedRuntime(runtimeClient)
	application := transport.NewApplication(config, runtimeClient, runtimeView.DataEpoch, true, true)
	treeRuntime := try.Value(content.NewTreeRuntime(spec, store, identity, key, window))
	if endpoint := config.Dependencies["media"]; endpoint != "" {
		treeRuntime.Media = serviceclient.NewMediaClient(endpoint, ModuleSlug, key)
	}
	if endpoint := config.Dependencies["model-gateway"]; endpoint != "" {
		treeRuntime.Models, err = content.NewModelRuntime(serviceclient.NewModelGatewayClient(endpoint, ModuleSlug, key), store)
		try.Check(err)
	}
	var drafts content.DraftRuntime
	if identity != nil {
		drafts = content.DraftRuntime{Store: store, Manager: editLocks, Identity: identity, SiteConfig: serviceclient.NewSiteConfigClient(config.Dependencies["site-config"], ModuleSlug, key), Media: treeRuntime.Media, WriteWindow: window}
	}
	try.Check(transport.RegisterRoutes(application, spec, treeRuntime, drafts, anchors))

	jobsClient := serviceclient.NewJobsClient(config.Dependencies["jobs"], ModuleSlug, key)
	relay := content.RelayRuntime{Store: store, Jobs: jobsClient, WriteWindow: window}
	epoch := runtimeView.DataEpoch
	application.SetBackgroundTasks([]platform.BackgroundTask{
		{Name: "content.relay-outbox", Run: func(ctx context.Context) error {
			return lifecycle.RunRecoveryLoop(ctx, platform.RecoveryLoopConfig{PollMillis: 1000, Runtime: window, Recover: func(batch context.Context) error {
				site, bound := store.SiteID(batch)
				if !bound {
					return nil
				}
				_, err := content.RelayOutbox(content.WithRelayRuntime(batch, relay), platform.BackgroundOperation(ModuleSlug, site, epoch, time.Now().Add(30*time.Second)), content.RelayOutboxInput{BatchLimit: 100})
				return err
			}})
		}},
		{Name: "content.expire-idle-locks", Run: func(ctx context.Context) error {
			return lifecycle.RunRecoveryLoop(ctx, platform.RecoveryLoopConfig{PollMillis: 5000, Runtime: window, Recover: func(batch context.Context) error {
				site, bound := store.SiteID(batch)
				if !bound {
					return nil
				}
				_, err := content.ExpireIdleLocks(content.WithEditLockRuntime(batch, content.EditLockRuntime{Manager: editLocks, Identity: identity, WriteWindow: window}), platform.BackgroundOperation(ModuleSlug, site, epoch, time.Now().Add(30*time.Second)), content.ExpireIdleLocksInput{Now: time.Now().UTC()})
				return err
			}})
		}},
	})
	retain = true
	application.OnClose(store.CloseDatabase)
	application.OnClose(editLocks.CloseEditLocks)
	return application, nil
}

func validateConfig(config platform.ServiceConfig) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(config.Module != ModuleSlug, platform.CodeValidation, false, "配置module与本域服务身份不符")
	try.RejectIf(config.Listen == "" || config.DataRoot == "" || !filepath.IsAbs(config.DataRoot), platform.CodeValidation, false, "本域监听或数据目录配置不合法")
	try.RejectIf(config.TrustAnchorRef == "" || config.SigningKeyRef == "", platform.CodeValidation, false, "本域服务身份引用不完整")
	try.RejectIf(config.Dependencies == nil || config.Dependencies["site-config"] == "", platform.CodeDependencyUnavailable, true, "content运行权威不可用")
	return nil
}
