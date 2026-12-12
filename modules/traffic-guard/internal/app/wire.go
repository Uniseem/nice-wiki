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
	trafficguard "nice-wiki/modules/traffic-guard/internal"
	"nice-wiki/modules/traffic-guard/internal/gen"
	"nice-wiki/modules/traffic-guard/internal/transport"
)

// ModuleSlug 是本域固定的服务身份，配置不能指向其他服务。
const ModuleSlug = "traffic-guard"

// BuildApplication 校验 traffic-guard 启动配置，装配服务依赖与业务入口。
func BuildApplication(ctx context.Context, config platform.ServiceConfig) (*transport.Application, error) {
	if config.Module != ModuleSlug {
		return nil, platform.NewError(platform.CodeValidation, false, "配置module与本域服务身份不符")
	}
	if err := validateConfig(config); err != nil {
		return nil, err
	}
	if err := lifecycle.EnsureDataLayout(config.DataRoot); err != nil {
		return nil, err
	}
	anchors, key, err := lifecycle.LoadServiceReferences(config)
	if err != nil {
		return nil, err
	}
	runtimeAuthority, view, err := lifecycle.OpenRuntime(ctx, config, key)
	if err != nil {
		return nil, err
	}
	store, err := trafficguard.OpenPolicyStore(config.DataRoot, view.DataEpoch)
	if err != nil {
		return nil, err
	}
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
	if err != nil {
		return nil, platform.NewError(platform.CodeIntegrityError, false, "本域内嵌接口规格不可读")
	}
	identityClient := serviceclient.NewIdentityClient(config.Dependencies["identity"], ModuleSlug, key)
	validateIdentityEvent, err := apivalidate.NewPayloadValidator([]byte(gen.PayloadValidationSpec), "IdentityChanged")
	if err != nil {
		return nil, err
	}
	runtimeReader := lifecycle.CachedRuntime(runtimeAuthority)
	admission := lifecycle.NewAdmission(ModuleSlug, runtimeReader, view.DataEpoch)
	budgetKey, err := lifecycle.LoadBudgetKey(config)
	if err != nil {
		return nil, err
	}
	guardRuntime := trafficguard.GuardRuntime{
		BudgetKey:   budgetKey,
		Store:       store,
		Identity:    identityClient,
		Runtime:     runtimeReader,
		WriteWindow: admission.WriteRuntime,

		SigningKey:            key,
		Anchors:               anchors,
		Jobs:                  serviceclient.NewJobsClient(config.Dependencies["jobs"], ModuleSlug, key),
		ValidateIdentityEvent: validateIdentityEvent,
	}
	handler, err := apivalidate.NewServiceHandler(spec, platform.ServiceBoundaryConfig{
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
	}, trafficguard.NewGuardHandlers(guardRuntime))
	if err != nil {
		return nil, err
	}
	paths := map[string][]string{}
	for path, item := range spec.Paths.Map() {
		for method := range item.Operations() {
			paths[path] = append(paths[path], method)
		}
	}
	application := transport.NewApplication(config, anchors, runtimeAuthority, view.DataEpoch)
	retain = true
	application.Mount(handler, paths, func() { _ = store.Close() })
	return application, nil
}

func validateConfig(config platform.ServiceConfig) error {
	if config.Listen == "" {
		return platform.NewError(platform.CodeValidation, false, "监听地址不能为空")
	}
	if !filepath.IsAbs(config.DataRoot) {
		return platform.NewError(platform.CodeValidation, false, "数据根必须为绝对路径")
	}
	if config.TrustAnchorRef == "" || config.SigningKeyRef == "" {
		return platform.NewError(platform.CodeValidation, false, "缺少公钥表或私钥引用")
	}
	return nil
}
