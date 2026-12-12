// Package app 装配 media 域的数据目录、服务身份与运行权威客户端。
// 产品业务处理器和私有存储在后续工作包中接入，本文件不提供伪处理器。
package app

import (
	"context"
	"strings"
	"time"

	"nice-wiki/libs/platform/apivalidate"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/lifecycle"
	mediaDomain "nice-wiki/modules/media/internal"
	"nice-wiki/modules/media/internal/gen"
	"nice-wiki/modules/media/internal/transport"
)

// ModuleSlug 是本域服务身份；配置指向其他域时拒绝装配。
const ModuleSlug = "media"

var requiredDependencies = [...]string{"identity", "site-config", "content", "jobs"}

// BuildApplication 验证启动边界、建立本域目录并接入恢复/运行权威。
//
// 本工作包尚未实现 media 私有存储、OpenAPI 业务处理器、事件订阅和任务
// 执行器。按启动合同，缺少这些约束级依赖时返回
// DEPENDENCY_UNAVAILABLE，不创建空路由或伪造就绪结果。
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
	runtimeClient, err := lifecycle.NewSiteConfigClient(config, key)
	if err != nil {
		return nil, err
	}
	siteConfig := gen.NewSiteConfigClient(strings.TrimSpace(config.Dependencies["site-config"]), ModuleSlug, key)
	if err := mediaDomain.InstallSiteConfigReader(siteConfig); err != nil {
		return nil, err
	}
	view, err := lifecycle.ReadRuntime(ctx, runtimeClient)
	if err != nil {
		return nil, err
	}
	swap, err := lifecycle.ApplyRestoreSwap(config.DataRoot, view)
	if err != nil {
		return nil, err
	}
	if swap.Action != platform.SwapNone {
		return nil, platform.NewError(platform.CodeDependencyUnavailable, true, "恢复换目录回执依赖后续屏障工作包")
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
	if err := mediaDomain.InstallReferenceDecisionClients(gen.NewContentClient(config.Dependencies["content"], ModuleSlug, key), siteConfig); err != nil {
		return nil, err
	}
	jobs := gen.NewJobsClient(config.Dependencies["jobs"], ModuleSlug, key)
	if err := mediaDomain.InstallCleanupJobsClient(jobs); err != nil {
		return nil, err
	}
	if err := mediaDomain.InstallAssetListingKey(key); err != nil {
		return nil, err
	}
	if err := mediaDomain.ConfigureWriteWindow(platform.WriteWindowConfig{Runtime: runtimeClient.ReadRuntimeState, WriteWindow: func(work context.Context) (time.Time, error) {
		current, err := runtimeClient.ReadRuntimeState(work)
		if err != nil {
			return time.Time{}, err
		}
		if current.DataEpoch == "" {
			return time.Time{}, platform.NewError(platform.CodeDependencyUnavailable, true, "媒体写窗口当前代次未知")
		}
		if current.DataEpoch != view.DataEpoch {
			return time.Time{}, platform.NewError(platform.CodeVersionMismatch, false, "媒体写窗口已切换数据代次")
		}
		if current.Maintenance || current.Phase != platform.PhaseRunning {
			return time.Time{}, platform.NewError(platform.CodeLocked, true, "媒体维护写窗口已关闭")
		}
		return time.Time{}, nil
	}}); err != nil {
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
	identity := gen.NewIdentityClient(config.Dependencies["identity"], ModuleSlug, key)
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

// NewRuntimeClient 构造 site-config 运行权威客户端，供平台进程模板读取
// dataEpoch、维护状态和恢复阶段；不共享 site-config 的内部存储。
func NewRuntimeClient(config platform.ServiceConfig) (platform.SiteConfigClient, error) {
	if config.Module != ModuleSlug {
		return nil, platform.NewError(platform.CodeValidation, false, "配置module与本域服务身份不符")
	}
	key, err := lifecycle.LoadSigningReference(config.SigningKeyRef)
	if err != nil {
		return nil, err
	}
	return lifecycle.NewSiteConfigClient(config, key)
}

func validateDependencyEndpoints(config platform.ServiceConfig) error {
	for _, module := range requiredDependencies {
		if strings.TrimSpace(config.Dependencies[module]) == "" {
			return platform.NewError(platform.CodeDependencyUnavailable, true, "缺少本域启动依赖")
		}
	}
	return nil
}
