// Package app 装配 media 域的数据目录、服务身份与运行权威客户端。
package app

import (
	"context"
	"strings"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/apivalidate"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/serviceclient"
	mediaDomain "nice-wiki/modules/media/internal"
	"nice-wiki/modules/media/internal/transport"
)

// ModuleSlug 是本域服务身份；配置指向其他域时拒绝装配。
const ModuleSlug = "media"

var requiredDependencies = [...]string{"identity", "site-config", "content", "jobs"}

// BuildApplication 校验 media 启动配置，装配服务依赖与业务入口。
func BuildApplication(ctx context.Context, config platform.ServiceConfig) (*transport.Application, error) {
	if ctx == nil {
		return nil, platform.NewError(platform.CodeValidation, false, "启动上下文缺失")
	}
	if config.Module != ModuleSlug {
		return nil, platform.NewError(platform.CodeValidation, false, "配置module与本域服务身份不符")
	}
	if err := lifecycle.EnsureDataLayout(config.DataRoot); err != nil {
		return nil, err
	}
	anchors, key, err := lifecycle.LoadServiceReferences(config)
	if err != nil {
		return nil, err
	}
	if err := validateDependencyEndpoints(config); err != nil {
		return nil, err
	}
	runtimeClient, view, err := lifecycle.OpenRuntime(ctx, config, key)
	if err != nil {
		return nil, err
	}

	siteConfig := serviceclient.NewSiteConfigClient(strings.TrimSpace(config.Dependencies["site-config"]), ModuleSlug, key)
	if err := mediaDomain.InstallSiteConfigReader(siteConfig); err != nil {
		return nil, err
	}
	if err := mediaDomain.InstallLocalBlobStore(config.DataRoot, view.DataEpoch); err != nil {
		return nil, err
	}

	complete := false
	defer func() {
		if !complete {
			_ = mediaDomain.CloseLocalBlobStore()
		}
	}()
	if err := mediaDomain.InstallReferenceDecisionClients(serviceclient.NewContentClient(config.Dependencies["content"], ModuleSlug, key), siteConfig); err != nil {
		return nil, err
	}
	jobs := serviceclient.NewJobsClient(config.Dependencies["jobs"], ModuleSlug, key)
	if err := mediaDomain.InstallCleanupJobsClient(jobs); err != nil {
		return nil, err
	}
	if err := mediaDomain.InstallAssetListingKey(key); err != nil {
		return nil, err
	}
	if err := mediaDomain.ConfigureWriteWindow(lifecycle.NewAdmission(ModuleSlug, runtimeClient.ReadRuntimeState, view.DataEpoch).Runtime); err != nil {
		return nil, err
	}
	id := platform.NewIdentifier()
	startup := platform.OperationContext{RequestID: id, OperationID: id, RootOperationID: id, CallerService: ModuleSlug, DataEpoch: view.DataEpoch,
		Actor: platform.AuthContext{Kind: "service", SubjectID: ModuleSlug, SiteID: "system"}}
	if _, err := mediaDomain.RecoverBlobJournal(ctx, startup, mediaDomain.RecoverBlobJournalInput{}); err != nil {
		return nil, err
	}
	if err := mediaDomain.RecoverUploadChunks(ctx, startup); err != nil {
		return nil, err
	}
	identity := serviceclient.NewIdentityClient(config.Dependencies["identity"], ModuleSlug, key)
	application, err := transport.NewApplication(config, anchors, runtimeClient, view.DataEpoch, apivalidate.NewIdentityAuthorizer(identity))
	if err != nil {
		return nil, err
	}
	background, err := mediaDomain.NewMediaBackgroundTasks(startup, jobs)
	if err != nil {
		return nil, err
	}
	application.InstallBackgroundTasks(background)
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
