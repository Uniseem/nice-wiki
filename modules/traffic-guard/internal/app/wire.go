// Package app 负责 traffic-guard 的基础启动装配，不承载准入、挑战、
// 频率、并发或封禁规则。
package app

import (
	"context"
	"path/filepath"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/apivalidate"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/serviceclient"
	"nice-wiki/libs/platform/try"
	trafficguard "nice-wiki/modules/traffic-guard/internal"
	"nice-wiki/modules/traffic-guard/internal/gen"
	"nice-wiki/modules/traffic-guard/internal/transport"
)

// ModuleSlug 是本域固定的服务身份，配置不能指向其他服务。
const ModuleSlug = "traffic-guard"

// BuildApplication 校验 traffic-guard 启动配置，装配服务依赖与业务入口。
func BuildApplication(ctx context.Context, config platform.ServiceConfig) (_ *transport.Application, caught error) {
	defer try.Return(&caught)
	try.RejectIf(config.Module != ModuleSlug, platform.CodeValidation, false, "配置module与本域服务身份不符")
	try.Check(validateConfig(config))
	try.Check(lifecycle.EnsureDataLayout(config.DataRoot))
	anchors, key := try.Pair(lifecycle.LoadServiceReferences(config))
	runtimeAuthority, view := try.Pair(lifecycle.OpenRuntime(ctx, config, key))
	store := try.Value(trafficguard.OpenPolicyStore(config.DataRoot, view.DataEpoch))
	if err := store.RunMigrations(); err != nil {
		_ = store.Close()
		return nil, err
	}
	if err := store.RecoverJournal(); err != nil {
		_ = store.Close()
		return nil, err
	}
	retain := false
	defer func() {
		if !retain {
			_ = store.Close()
		}
	}()
	// 已实现登录操作交公共完整入口工厂核验；其余handler缺失时由工厂
	// 真实拒绝启动，不能把这两项映射裸挂成半成品服务。
	spec, err := gen.GetSwagger()
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "本域内嵌接口规格不可读")
	identityClient := serviceclient.NewIdentityClient(config.Dependencies["identity"], ModuleSlug, key)
	runtimeReader := lifecycle.CachedRuntime(runtimeAuthority)
	admission := lifecycle.NewAdmission(ModuleSlug, runtimeReader, view.DataEpoch)
	budgetKey := try.Value(lifecycle.LoadBudgetKey(config))
	guardRuntime := trafficguard.GuardRuntime{
		BudgetKey:            budgetKey,
		Store:                store,
		Identity:             identityClient,
		Runtime:              runtimeReader,
		WriteWindow:          admission.WriteRuntime,
		AdmitBusiness:        admission.AdmitBusiness,
		BindOutboxEventScope: admission.BindOutboxEventScope,

		SigningKey: key,
		Anchors:    anchors,
	}
	handler := try.Value(apivalidate.NewServiceHandler(spec, platform.ServiceBoundaryConfig{
		Self:            ModuleSlug,
		Anchors:         anchors,
		Runtime:         runtimeReader,
		OpenedDataEpoch: view.DataEpoch,
		AdmitBusiness:   admission.AdmitBusiness,
		AllowedCallers: map[string][]string{
			"beginLoginAttempt":     {"identity"},
			"finishLoginAttempt":    {"identity"},
			"getPolicy":             {"portal", "traffic-guard"},
			"updatePolicy":          {"portal"},
			"createBan":             {"portal"},
			"revokeBan":             {"portal"},
			"listBans":              {"portal"},
			"listRiskEvents":        {"portal"},
			"reportModelRisk":       {"qa"},
			"queueSessionAdmission": {"qa"},
			"createAdmission":       {"portal"},
			"renewAdmission":        {"qa", "localization"},
			"releaseAdmission":      {"qa", "localization"},
			"consumeAdmission":      {"qa"},
			"verifyAdmission":       {"qa"},
			"issueChallenge":        {"portal"},
			"verifyChallenge":       {"portal"},
		},
		ServiceActorCallers: map[string][]string{"getPolicy": {"traffic-guard"}},

		Authorize: apivalidate.NewIdentityAuthorizer(identityClient),
	}, trafficguard.NewGuardHandlers(guardRuntime)))
	paths := map[string][]string{}
	for path, item := range spec.Paths.Map() {
		for method := range item.Operations() {
			paths[path] = append(paths[path], method)
		}
	}
	application := transport.NewApplication(config, anchors, runtimeAuthority, view.DataEpoch)
	if config.Dependencies["jobs"] != "" && config.Dependencies["site-config"] != "" {
		siteClient := serviceclient.NewSiteConfigClient(config.Dependencies["site-config"], ModuleSlug, key)
		jobsClient := serviceclient.NewJobsClient(config.Dependencies["jobs"], ModuleSlug, key)
		application.SetBackgroundTasks(trafficguard.NewBackgroundTasks(guardRuntime, siteClient, jobsClient, view.DataEpoch))
	}
	retain = true
	application.Mount(handler, paths, func() { _ = store.Close() })
	return application, nil
}

func validateConfig(config platform.ServiceConfig) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(config.Listen == "", platform.CodeValidation, false, "监听地址不能为空")
	try.RejectIf(!filepath.IsAbs(config.DataRoot), platform.CodeValidation, false, "数据根必须为绝对路径")
	try.RejectIf(config.TrustAnchorRef == "" || config.SigningKeyRef == "", platform.CodeValidation, false, "缺少公钥表或私钥引用")
	return nil
}
