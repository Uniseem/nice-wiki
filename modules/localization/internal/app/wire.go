// Package app 装配 localization 域的数据目录、服务身份信任锚、
// 运行权威客户端与 HTTP 容器；不承载翻译、术语或模型业务规则。
package app

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/apivalidate"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/modelclient"
	"nice-wiki/libs/platform/outbox"
	"nice-wiki/libs/platform/serviceauth"
	"nice-wiki/modules/localization/internal/gen"
	"nice-wiki/modules/localization/internal/glossary"
	interfacecatalog "nice-wiki/modules/localization/internal/interface"
	"nice-wiki/modules/localization/internal/language"
	localizationruntime "nice-wiki/modules/localization/internal/runtime"
	"nice-wiki/modules/localization/internal/suggestion"
	"nice-wiki/modules/localization/internal/translation"
	"nice-wiki/modules/localization/internal/transport"
)

// ModuleSlug 是本域服务身份；配置指向其他域时拒绝装配。
const ModuleSlug = "localization"

// BuildApplication 验证本域配置，建立 active/control/restore 目录布局，
// 加载服务身份材料，读取运行权威并执行恢复换目录，然后装配 HTTP 容器。
//
// 已实现的处理函数全部挂载；事件订阅、outbox 转发和任务循环留待后续。
func BuildApplication(ctx context.Context, config platform.ServiceConfig) (*transport.Application, error) {
	if config.Module != ModuleSlug {
		return nil, platform.NewError(platform.CodeValidation, false, "配置module与本域服务身份不符")
	}
	if err := lifecycle.EnsureDataLayout(config.DataRoot); err != nil {
		return nil, err
	}
	if config.TrustAnchorRef == "" {
		return nil, platform.NewError(platform.CodeDependencyUnavailable, true, "服务身份信任锚不可用")
	}
	anchors, err := lifecycle.LoadTrustAnchors(config.TrustAnchorRef)
	if err != nil {
		return nil, err
	}
	if config.SigningKeyRef == "" {
		return nil, platform.NewError(platform.CodeDependencyUnavailable, true, "服务签名密钥引用不可用")
	}
	key, err := lifecycle.LoadSigningReference(config.SigningKeyRef)
	if err != nil {
		return nil, err
	}
	runtimeAuthority, err := lifecycle.NewSiteConfigClient(config, key)
	if err != nil {
		return nil, err
	}
	view, err := lifecycle.ReadRuntime(ctx, runtimeAuthority)
	if err != nil {
		return nil, err
	}
	swap, err := lifecycle.ApplyRestoreSwap(config.DataRoot, view)
	if err != nil {
		return nil, err
	}
	if swap.Action != platform.SwapNone {
		return nil, platform.NewError(platform.CodeDependencyUnavailable, true, "恢复换目录回执依赖本域屏障与持久化函数，尚未实现")
	}
	store, err := localizationruntime.OpenStore(config.DataRoot)
	if err != nil {
		return nil, err
	}
	loadInput := localizationruntime.NewLoadRuntimeInput(ModuleSlug, config.DataRoot, store)
	startupOperation := platform.OperationContext{
		RequestID:       platform.NewIdentifier(),
		OperationID:     platform.NewIdentifier(),
		RootOperationID: platform.NewIdentifier(),
		CallerService:   ModuleSlug,
		Deadline:        time.Now().UTC().Add(30 * time.Second).Format(time.RFC3339Nano),
		DataEpoch:       view.DataEpoch,
		CostClass:       platform.CostClassBackground,
	}
	if _, err := localizationruntime.LoadRuntime(ctx, startupOperation, loadInput); err != nil {
		_ = store.Close()
		return nil, err
	}
	if err := store.SetDataEpoch(ctx, view.DataEpoch); err != nil {
		_ = store.Close()
		return nil, err
	}
	localizationruntime.InstallLanguageGateway(store, runtimeAuthority)
	retain := false
	defer func() {
		if !retain {
			localizationruntime.ClearLanguageGateway()
			_ = store.Close()
		}
	}()
	validators, err := apivalidate.NewPayloadValidators([]byte(gen.PayloadValidationSpec),
		"CreateInvocationResult", "CancelInvocationResult", "StreamEvent", "GetInvocationResult",
		"LookupInvocationResult",
	)
	if err != nil {
		return nil, err
	}
	rawGateway := gen.NewModelGatewayClient(config.Dependencies["model-gateway"], ModuleSlug, key)
	gateway, gatewayErr := modelclient.NewGatewayClient(rawGateway, validators)
	if gatewayErr != nil {
		return nil, gatewayErr
	}
	jobsClient := gen.NewJobsClient(config.Dependencies["jobs"], ModuleSlug, key)
	publisher := outbox.NewEventPublisher(jobsClient)
	if err = localizationruntime.ConfigureExecutionAdapters(gateway, publisher); err != nil {
		return nil, err
	}
	planValidators, err := apivalidate.NewPayloadValidators([]byte(gen.PayloadValidationSpec),
		"GatewayResolveTaskRouteResult", "GatewayEstimateTokensResult", "GatewayQuoteCostResult", "JobsCreateJobResult",
	)
	if err != nil {
		return nil, err
	}
	if err = localizationruntime.ConfigurePlanAdapters(rawGateway, jobsClient, planValidators); err != nil {
		return nil, err
	}
	sourceValidators, err := apivalidate.NewPayloadValidators([]byte(gen.PayloadValidationSpec),
		"ContentDocumentBody", "ContentReadPublishedRevisionResult", "ContentValidatePublicationsResult", "ContentReadPublicTreeResult",
	)
	if err != nil {
		return nil, err
	}
	if err = localizationruntime.ConfigureSourceClient(gen.NewContentClient(config.Dependencies["content"], ModuleSlug, key), sourceValidators, key); err != nil {
		return nil, err
	}
	spec, err := gen.GetSwagger()
	if err != nil {
		return nil, platform.NewError(platform.CodeIntegrityError, false, "本域内嵌接口规格不可读")
	}
	identity := gen.NewIdentityClient(config.Dependencies["identity"], ModuleSlug, key)
	handlers := language.NewLanguageHandlers()
	for _, additional := range []map[string]http.Handler{language.NewSuggestionPolicyHandlers(), glossary.NewGlossaryHandlers(), translation.NewTranslationHandlers(), interfacecatalog.NewInterfaceHandlers(), suggestion.NewPreferenceHandlers(), suggestion.NewSuggestionHandlers()} {
		for id, handler := range additional {
			handlers[id] = handler
		}
	}
	handler, err := apivalidate.NewServiceHandler(spec, platform.ServiceBoundaryConfig{
		Self:    ModuleSlug,
		Anchors: anchors,
		Runtime: func(ctx context.Context) (platform.RuntimeView, error) {
			return lifecycle.ReadRuntime(ctx, runtimeAuthority)
		},
		OpenedDataEpoch: view.DataEpoch,
		AdmitBusiness:   lifecycle.SimpleAdmission(runtimeAuthority.ReadRuntimeState, view.DataEpoch),
		Authorize:       apivalidate.NewIdentityAuthorizer(identity),
		ServiceActorCallers: map[string][]string{"readLanguageSuggestionApproval": {"model-gateway"},
			"listLanguages": {"public-site"}, "readInterfaceCatalog": {"public-site"}, "listTranslationTitles": {"public-site"},
		},
		AllowedCallers: map[string][]string{"readLanguageSuggestionPolicy": {"portal"}, "putLanguageSuggestionPolicy": {"portal"}, "readLanguageSuggestionApproval": {"model-gateway"},
			"putLanguage":          {"portal"},
			"setLanguageEnabled":   {"portal"},
			"estimateLanguagePlan": {"portal"},
			"approveLanguagePlan":  {"portal"},
			"listLanguages":        {"portal", "public-site"},
			"putGlossaryTerm":      {"portal"}, "deleteGlossaryTerm": {"portal"}, "listGlossary": {"portal"}, "rollbackAutomaticGlossaryBatch": {"portal"}, "applyApprovedGlossaryProposal": {"memory"},
			"saveLanguagePreference": {"public-site"}, "suggestLanguage": {"portal"}, "readTranslation": {"public-site", "qa"}, "listTranslationTitles": {"public-site"}, "listTranslationProgress": {"portal"}, "createTranslation": {"portal"}, "cancelTranslation": {"portal"}, "readTranslationUnits": {"portal"}, "editTranslationUnit": {"portal"}, "setUnitProtection": {"portal"}, "putInterfaceString": {"portal"}, "readInterfaceCatalog": {"portal", "public-site"}, "requestInterfaceTranslation": {"portal"},
		},
	}, handlers)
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
	siteHTTP := &http.Client{Transport: serviceauth.SigningTransport(ModuleSlug, "site-config", key, nil), Timeout: 5 * time.Second}
	siteURL := strings.TrimRight(config.Dependencies["site-config"], "/") + "/v1/config"
	application.SetBackgroundTasks([]platform.BackgroundTask{{Name: "localization.auto-translate", Run: func(work context.Context) error {
		return lifecycle.RunRecoveryLoop(work, platform.RecoveryLoopConfig{PollMillis: 10000, Runtime: func(c context.Context) (platform.RuntimeView, error) {
			return lifecycle.ReadRuntime(c, runtimeAuthority)
		}, WriteWindow: func(context.Context) (time.Time, error) { return time.Time{}, nil }, Recover: func(tick context.Context) error {
			deadline := time.Now().UTC().Add(30 * time.Second)
			id := platform.NewIdentifier()
			op := platform.OperationContext{RequestID: id, OperationID: id, RootOperationID: id, CallerService: ModuleSlug, Deadline: deadline.Format(time.RFC3339Nano), DataEpoch: view.DataEpoch, CostClass: platform.CostClassBackground,
				Actor: platform.AuthContext{Kind: "service", SubjectID: ModuleSlug, SiteID: "system", ExpiresAt: deadline.Format(time.RFC3339Nano), Grants: []string{}}}
			request, err := http.NewRequestWithContext(platform.WithOperationContext(platform.WithPortalProof(tick, ""), op), http.MethodGet, siteURL, nil)
			if err != nil {
				return nil
			}
			response, err := siteHTTP.Do(request)
			if err != nil {
				return nil
			}
			raw, _ := io.ReadAll(io.LimitReader(response.Body, 1<<20))
			response.Body.Close()
			if response.StatusCode != http.StatusOK {
				return nil // 站点还没初始化，或不允许读取
			}
			var config struct {
				Config struct {
					SiteID string `json:"siteId"`
				} `json:"config"`
			}
			if json.Unmarshal(raw, &config) != nil || config.Config.SiteID == "" {
				return nil
			}
			op.Actor.SiteID = config.Config.SiteID
			work := platform.WithOperationContext(platform.WithPortalProof(tick, ""), op)
			return translation.AutoTranslate(work, op)
		}})
	}}})
	retain = true
	application.Mount(handler, paths, func() {
		localizationruntime.ClearLanguageGateway()
		_ = store.Close()
	})
	return application, nil
}

// NewRuntimeClient 构造 site-config 运行权威客户端，供进程模板与 Ready
// 读取当前 dataEpoch。它只装配客户端，不在构造阶段发起网络请求。
func NewRuntimeClient(config platform.ServiceConfig) (platform.SiteConfigClient, error) {
	if config.Module != ModuleSlug {
		return nil, platform.NewError(platform.CodeValidation, false, "配置module与本域服务身份不符")
	}
	if config.SigningKeyRef == "" {
		return nil, platform.NewError(platform.CodeDependencyUnavailable, true, "服务签名密钥引用不可用")
	}
	key, err := lifecycle.LoadSigningReference(config.SigningKeyRef)
	if err != nil {
		return nil, err
	}
	return lifecycle.NewSiteConfigClient(config, key)
}
