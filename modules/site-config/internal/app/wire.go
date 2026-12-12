// Package app 装配 site-config 域的数据目录布局、服务身份信任锚、
// 本域运行权威读取器与 HTTP 容器；不承载站点配置、初始化等业务规则。
package app

import (
	"context"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/apivalidate"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/outbox"
	"nice-wiki/libs/platform/serviceclient"
	"nice-wiki/libs/platform/try"
	siteconfig "nice-wiki/modules/site-config/internal"
	"nice-wiki/modules/site-config/internal/gen"
	"nice-wiki/modules/site-config/internal/transport"
)

// ModuleSlug 本域服务身份；配置指向其他域时拒绝装配。
const ModuleSlug = "site-config"

// BuildApplication 校验 site-config 启动配置，装配服务依赖与业务入口。
func BuildApplication(ctx context.Context, config platform.ServiceConfig) (_ *transport.Application, caught error) {
	defer try.Return(&caught)
	try.RejectIf(config.Module != ModuleSlug, platform.CodeValidation, false, "配置module与本域服务身份不符")
	try.Check(lifecycle.EnsureDataLayout(config.DataRoot))
	anchors, key := try.Pair(lifecycle.LoadServiceReferences(config))
	store := try.Value(siteconfig.OpenRuntimeStore(ctx, config.DataRoot))
	runtimeAuthority := &localRuntime{store}
	attached := false
	defer func() {
		if !attached {
			_ = store.Close()
		}
	}()
	view := try.Value(lifecycle.ReadRuntime(ctx, runtimeAuthority))
	try.Check(lifecycle.CheckDataRoot(config, view))
	openedEpoch := view.DataEpoch
	activeStore := try.Value(siteconfig.OpenActiveStore(ctx, config.DataRoot, openedEpoch))
	defer func() {
		if !attached {
			_ = activeStore.Close()
		}
	}()
	activeStore.ConfigureInitialization(config.PublicBaseURL, config.AllowLocalHTTP)
	homeRuntime := siteconfig.HomeRuntime{}
	if base := config.Dependencies["media"]; base != "" {
		homeRuntime.Media = serviceclient.NewMediaClient(base, ModuleSlug, key)
	}
	if base := config.Dependencies["public-site"]; base != "" {
		homeRuntime.PublicLinks = serviceclient.NewPublicSiteClient(base, ModuleSlug, key)
	}
	if base := config.Dependencies["qa"]; base != "" {
		homeRuntime.QA = serviceclient.NewQaClient(base, ModuleSlug, key)
	}
	activeStore.ConfigureCursorKey(key)
	jobsBase := config.Dependencies["jobs"]
	try.RejectIf(jobsBase == "", platform.CodeDependencyUnavailable, false, "事件依赖地址未配置")
	jobsClient := serviceclient.NewJobsClient(jobsBase, ModuleSlug, key)
	admission := lifecycle.NewAdmission(ModuleSlug, runtimeAuthority.ReadRuntimeState, openedEpoch)
	homeRuntime.Runtime = admission.WriteRuntime
	activeStore.ConfigureHome(homeRuntime)
	relayRuntime := siteconfig.RelayRuntime{
		Store:          activeStore.OutboxStore(),
		Publisher:      outbox.NewEventPublisher(jobsClient),
		Runtime:        admission.WriteRuntime,
		AdmitBatch:     admission.AdmitBusiness,
		BindEventScope: admission.BindOutboxEventScope,
	}
	startupOperation := platform.OperationContext{
		RequestID:       "site-config-startup",
		OperationID:     "site-config-startup-journal",
		RootOperationID: "site-config-startup-journal",
		CallerService:   ModuleSlug,
		Deadline:        platform.Timestamp(time.Now().Add(30 * time.Second).UTC().Format(time.RFC3339Nano)),
		DataEpoch:       openedEpoch,
		Actor:           platform.AuthContext{Kind: "service", SubjectID: ModuleSlug},
	}
	if _, err := siteconfig.RecoverAnnouncementJournal(ctx, startupOperation, siteconfig.RecoverAnnouncementJournalInput{}); err != nil {
		return nil, err
	}
	if _, err := siteconfig.RecoverConfigJournal(ctx, startupOperation, siteconfig.RecoverConfigJournalInput{}); err != nil {
		return nil, err
	}
	initialization := try.Value(siteconfig.ReadInitializationStatus(ctx, startupOperation, siteconfig.ReadInitializationStatusInput{}))
	if !view.Maintenance && initialization.Coordination != nil && initialization.Coordination.Decision == gen.Commit && initialization.Coordination.Phase != gen.InitializationStatePhaseCompleted {
		if _, err := siteconfig.ResumeInitialization(ctx, startupOperation, gen.ResumeInitializationInput{OperationId: *initialization.Coordination.OperationId}); err != nil {
			return nil, err
		}
	}
	try.Check(activeStore.RecoverHomeReferenceState(ctx, startupOperation))
	identityBase := config.Dependencies["identity"]
	try.RejectIf(identityBase == "", platform.CodeDependencyUnavailable, false, "身份权威地址未配置")
	identity := serviceclient.NewIdentityClient(identityBase, ModuleSlug, key)
	application := try.Value(transport.NewApplication(config, anchors, runtimeAuthority, activeStore, admission, relayRuntime, openedEpoch, !view.Maintenance, apivalidate.NewIdentityAuthorizer(identity)))
	attached = true
	return application, nil
}

// localRuntime 直接从本站控制库读取运行状态。
type localRuntime struct{ *siteconfig.RuntimeStore }

func (l *localRuntime) ReadRuntimeState(ctx context.Context) (platform.RuntimeView, error) {
	return l.ReadRuntimeView(ctx)
}

func (l *localRuntime) ReadRuntimeStateDetails(ctx context.Context) (gen.RuntimeState, error) {
	return l.RuntimeStore.ReadRuntimeState(ctx)
}
