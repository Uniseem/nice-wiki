// Package app 装配 identity 域的数据目录布局、服务身份信任锚、运行
// 权威客户端与 HTTP 容器；不承载账号、会话等业务规则。
package app

import (
	"context"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/outbox"
	"nice-wiki/libs/platform/serviceclient"
	"nice-wiki/libs/platform/try"
	identity "nice-wiki/modules/identity/internal"
	"nice-wiki/modules/identity/internal/transport"
)

// ModuleSlug 本域服务身份；配置指向其他域时拒绝装配。
const ModuleSlug = "identity"

// BuildApplication 校验 identity 启动配置，装配服务依赖与业务入口。
func BuildApplication(ctx context.Context, config platform.ServiceConfig) (_ *transport.Application, caught error) {
	defer try.Return(&caught)
	try.RejectIf(config.Module != ModuleSlug, platform.CodeValidation, false, "配置module与本域服务身份不符")
	try.Check(lifecycle.EnsurePrivateDataLayout(config.DataRoot))
	anchors, key := try.Pair(lifecycle.LoadServiceReferences(config))
	runtimeAuthority, view := try.Pair(lifecycle.OpenRuntime(ctx, config, key))
	store := try.Value(identity.OpenDatabase(config.DataRoot))
	if err := store.RunMigrations(); err != nil {
		store.Close()
		return nil, err
	}
	if err := store.EnsureOutbox(ctx); err != nil {
		store.Close()
		return nil, err
	}
	if err := store.RecoverJournal(); err != nil {
		store.Close()
		return nil, err
	}
	openedEpoch := view.DataEpoch
	origin, err := lifecycle.CanonicalPublicOrigin(config.PublicBaseURL)
	if err != nil {
		store.Close()
		return nil, err
	}
	application, err := transport.NewApplication(config, anchors, runtimeAuthority, store, openedEpoch, identity.SessionRuntime{Key: key, Anchors: anchors, PublicOrigin: origin})
	if err != nil {
		store.Close()
		return nil, err
	}
	if config.Dependencies["jobs"] == "" {
		store.Close()
		return nil, platform.NewError(platform.CodeDependencyUnavailable, false, "缺少jobs依赖地址")
	}
	publisher := outbox.NewEventPublisher(serviceclient.NewJobsClient(config.Dependencies["jobs"], ModuleSlug, key))
	if err := application.InstallBackgroundTasks(runtimeAuthority, publisher); err != nil {
		store.Close()
		return nil, err
	}
	return application, nil
}

// NewRuntimeClient 用于本机账号查询，读取站点的当前运行状态。
func NewRuntimeClient(config platform.ServiceConfig) (_ platform.SiteConfigClient, caught error) {
	defer try.Return(&caught)
	try.RejectIf(config.Module != ModuleSlug, platform.CodeValidation, false, "配置module与本域服务身份不符")
	base := config.Dependencies["site-config"]
	try.RejectIf(base == "", platform.CodeDependencyUnavailable, true, "缺少site-config依赖地址")
	key := try.Value(lifecycle.LoadSigningReference(config.SigningKeyRef))
	return lifecycle.NewSiteConfigClient(config, key)
}
