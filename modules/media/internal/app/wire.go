// Package app 装配 media 域的数据目录、服务身份与运行权威客户端。
package app

import (
	"context"
	"strings"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/apivalidate"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/serviceclient"
	"nice-wiki/libs/platform/try"
	mediaDomain "nice-wiki/modules/media/internal"
	"nice-wiki/modules/media/internal/transport"
)

// ModuleSlug 是本域服务身份；配置指向其他域时拒绝装配。
const ModuleSlug = "media"

var requiredDependencies = [...]string{"identity", "site-config", "content", "jobs"}

// BuildApplication 校验 media 启动配置，装配服务依赖与业务入口。
func BuildApplication(ctx context.Context, config platform.ServiceConfig) (_ *transport.Application, caught error) {
	defer try.Return(&caught)
	try.RejectIf(ctx == nil, platform.CodeValidation, false, "启动上下文缺失")
	try.RejectIf(config.Module != ModuleSlug, platform.CodeValidation, false, "配置module与本域服务身份不符")
	try.Check(lifecycle.EnsureDataLayout(config.DataRoot))
	anchors, key := try.Pair(lifecycle.LoadServiceReferences(config))
	try.Check(validateDependencyEndpoints(config))
	runtimeClient, view := try.Pair(lifecycle.OpenRuntime(ctx, config, key))

	siteConfig := serviceclient.NewSiteConfigClient(strings.TrimSpace(config.Dependencies["site-config"]), ModuleSlug, key)
	try.Check(mediaDomain.InstallSiteConfigReader(siteConfig))
	try.Check(mediaDomain.InstallLocalBlobStore(config.DataRoot, view.DataEpoch))

	complete := false
	defer func() {
		if !complete {
			_ = mediaDomain.CloseLocalBlobStore()
		}
	}()
	try.Check(mediaDomain.InstallReferenceDecisionClients(serviceclient.NewContentClient(config.Dependencies["content"], ModuleSlug, key), siteConfig))
	try.Check(mediaDomain.ConfigureWriteWindow(lifecycle.NewAdmission(ModuleSlug, runtimeClient.ReadRuntimeState, view.DataEpoch).Runtime))
	id := platform.NewIdentifier()
	startup := platform.OperationContext{RequestID: id, OperationID: id, RootOperationID: id, CallerService: ModuleSlug, DataEpoch: view.DataEpoch,
		Actor: platform.AuthContext{Kind: "service", SubjectID: ModuleSlug, SiteID: "system"}}
	try.Check(mediaDomain.RecoverCleanup(ctx, startup))
	try.Value(mediaDomain.RecoverBlobJournal(ctx, startup, mediaDomain.RecoverBlobJournalInput{}))
	try.Check(mediaDomain.RecoverUploadChunks(ctx, startup))
	identity := serviceclient.NewIdentityClient(config.Dependencies["identity"], ModuleSlug, key)
	application := try.Value(transport.NewApplication(config, anchors, runtimeClient, view.DataEpoch, apivalidate.NewIdentityAuthorizer(identity)))
	jobs := serviceclient.NewJobsClient(config.Dependencies["jobs"], ModuleSlug, key)
	try.Check(mediaDomain.InstallJobsClient(jobs))
	try.Check(mediaDomain.InstallAssetListingKey(key))
	application.SetBackgroundTasks(try.Value(mediaDomain.NewMediaBackgroundTasks(startup, jobs)))
	application.OnShutdown(func(context.Context) error { return mediaDomain.CloseLocalBlobStore() })
	complete = true
	return application, nil
}

func validateDependencyEndpoints(config platform.ServiceConfig) error {
	for _, module := range requiredDependencies {
		if strings.TrimSpace(config.Dependencies[module]) == "" {
			return platform.NewError(platform.CodeDependencyUnavailable, true, "缺少本域启动依赖")
		}
	}
	return nil
}
