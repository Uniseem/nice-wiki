// Package app 装配 model-gateway 域的启动依赖、恢复入口与生命周期容器。
package app

import (
	"context"
	"encoding/json"
	"path/filepath"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/apivalidate"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/serviceclient"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/model-gateway/internal/admin"
	"nice-wiki/modules/model-gateway/internal/billing"
	"nice-wiki/modules/model-gateway/internal/catalog"
	"nice-wiki/modules/model-gateway/internal/gen"
	"nice-wiki/modules/model-gateway/internal/invocation"
	"nice-wiki/modules/model-gateway/internal/routing"
	gatewayruntime "nice-wiki/modules/model-gateway/internal/runtime"
	"nice-wiki/modules/model-gateway/internal/security"
	"nice-wiki/modules/model-gateway/internal/tokens"
	"nice-wiki/modules/model-gateway/internal/transport"
)

// ModuleSlug 是本域固定的服务身份；配置不能装配成其他服务。
const ModuleSlug = "model-gateway"

// BuildApplication 校验 model-gateway 启动配置，装配服务依赖与业务入口。
func BuildApplication(ctx context.Context, config platform.ServiceConfig) (_ *transport.Application, caught error) {
	defer try.Return(&caught)
	try.Check(validateConfig(config))
	catalog.AllowLoopbackHTTP = config.AllowLocalHTTP
	try.Check(lifecycle.EnsureDataLayout(config.DataRoot))
	anchors, key, err := lifecycle.LoadServiceIdentity(config)
	try.Check(err)

	runtimeAuthority, runtimeView, err := lifecycle.OpenRuntime(ctx, config, key)
	try.Check(err)

	store, err := gatewayruntime.OpenDatabase(config.DataRoot)
	try.Check(err)
	gatewayruntime.InstallStore(store, config.MasterKeyRef)
	if err = store.SetDataEpoch(ctx, runtimeView.DataEpoch); err != nil {
		_ = store.Close()
		return nil, err
	}
	retain := false
	defer func() {
		if !retain {
			_ = store.Close()
		}
	}()
	taskGroup, err := lifecycle.NewTaskGroup(ctx, 256, lifecycle.SimpleAdmission(runtimeAuthority.ReadRuntimeState, runtimeView.DataEpoch))
	try.Check(err)
	validators, err := apivalidate.NewPayloadValidators([]byte(gen.PayloadValidationSpec),
		"MediaReadAssetResult", "LanguageSuggestionApprovalResult", "SiteInitializationStatusResult", "GatewaySiteConfigResult",
	)
	try.Check(err)
	siteClient := serviceclient.NewSiteConfigClient(config.Dependencies["site-config"], ModuleSlug, key)
	siteID, err := ReadGatewaySiteID(ctx, siteClient, runtimeView.DataEpoch, validators["GatewaySiteConfigResult"])
	try.Check(err)
	mediaClient := serviceclient.NewMediaClient(config.Dependencies["media"], ModuleSlug, key)
	options := gatewayruntime.ExecutionOptions{SiteID: siteID, Anchors: anchors, Tasks: taskGroup, Media: mediaClient, MediaBytes: mediaClient, Jobs: serviceclient.NewJobsClient(config.Dependencies["jobs"], ModuleSlug, key), Validators: validators, WriteWindow: func(work context.Context) (platform.RuntimeView, error) {
		view, err := runtimeAuthority.ReadRuntimeState(work)
		if err == nil && view.DataEpoch != runtimeView.DataEpoch {
			return platform.RuntimeView{}, platform.NewError(platform.CodeStaleResult, false, "模型写窗口代际已变化")
		}
		return view, err
	}}
	if base := config.Dependencies["localization"]; base != "" {
		options.LanguageApprovals = serviceclient.NewLocalizationClient(base, ModuleSlug, key)
	}
	gatewayruntime.InstallExecutionOptions(options)
	spec, err := gen.GetSwagger()
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "本域内嵌接口规格不可读")
	identityClient := serviceclient.NewIdentityClient(config.Dependencies["identity"], ModuleSlug, key)
	authorize := apivalidate.NewIdentityAuthorizer(identityClient)
	assignmentCallers := []string{"portal"}
	seen := map[string]bool{"portal": true}
	for _, task := range gen.AITaskCatalog {
		if !seen[task.Owner] {
			assignmentCallers = append(assignmentCallers, task.Owner)
			seen[task.Owner] = true
		}
	}
	usageCallers := append(append([]string{}, assignmentCallers...), "analytics")
	usageServices := append(append([]string{}, assignmentCallers[1:]...), "analytics")
	handlers := catalog.NewTaskAvailabilityHandlers(authorize)
	for operationID, handler := range routing.NewRouteHandlers() {
		handlers[operationID] = handler
	}
	for operationID, handler := range invocation.NewExecutionHandlers() {
		handlers[operationID] = handler
	}
	ledgerHandlers, err := admin.NewLedgerHandlers(key)
	try.Check(err)
	for operationID, handler := range ledgerHandlers {
		handlers[operationID] = handler
	}
	for operationID, handler := range billing.NewPriceHandlers() {
		handlers[operationID] = handler
	}
	for operationID, handler := range tokens.NewTokenizerHandlers() {
		handlers[operationID] = handler
	}
	for operationID, handler := range tokens.NewTokenHandlers() {
		handlers[operationID] = handler
	}
	for operationID, handler := range catalog.NewCatalogRefreshHandlers() {
		handlers[operationID] = handler
	}
	for operationID, handler := range catalog.NewCatalogHandlers() {
		handlers[operationID] = handler
	}
	for operationID, handler := range catalog.NewDiscoveryHandlers() {
		handlers[operationID] = handler
	}
	for operationID, handler := range admin.NewAdminHandlers(authorize) {
		handlers[operationID] = handler
	}
	for operationID, handler := range catalog.NewProfileHandlers() {
		handlers[operationID] = handler
	}
	for operationID, handler := range security.NewCredentialHandlers() {
		handlers[operationID] = handler
	}
	handler, err := apivalidate.NewServiceHandler(spec, platform.ServiceBoundaryConfig{
		Self:            ModuleSlug,
		Anchors:         anchors,
		Runtime:         lifecycle.CachedRuntime(runtimeAuthority),
		OpenedDataEpoch: runtimeView.DataEpoch,
		Authorize:       authorize,
		ServiceActorCallers: map[string][]string{"resolveTaskRoute": assignmentCallers[1:], "tokenizeText": {"knowledge"}, "lookupInference": assignmentCallers[1:],
			"createInference": assignmentCallers[1:], "readUsageStatisticsPage": {"analytics"}, "quoteCost": assignmentCallers[1:], "cancelInference": assignmentCallers[1:], "queryUsage": usageServices, "readModels": assignmentCallers[1:], "readProfiles": assignmentCallers[1:], "readInference": assignmentCallers[1:], "resumeInference": assignmentCallers[1:]},
		AllowedCallers: map[string][]string{
			"resolveTaskRoute":             assignmentCallers[1:],
			"readUsageStatisticsPage":      {"analytics"},
			"lookupInference":              assignmentCallers[1:],
			"getLedger":                    {"portal"},
			"readInference":                assignmentCallers,
			"resumeInference":              assignmentCallers,
			"reconcileCharge":              {"portal"},
			"createInference":              assignmentCallers[1:],
			"cancelInference":              assignmentCallers[1:],
			"queryUsage":                   usageCallers,
			"readTaskAvailability":         {"qa"},
			"getPriceBook":                 {"portal"},
			"quoteCost":                    assignmentCallers,
			"tokenizeText":                 {"knowledge"},
			"estimateTokens":               {"localization"},
			"putTaskAssignment":            {"portal"},
			"putProfile":                   {"portal"},
			"putProvider":                  {"portal"},
			"putModel":                     {"portal"},
			"refreshModelCatalog":          {"portal"},
			"putCredential":                {"portal"},
			"listProviderCredentials":      {"portal"},
			"setProviderCredentialEnabled": {"portal"},
			"readConnectionProbe":          {"portal"},
			"rotateCredential":             {"portal"},
			"readTaskAssignments":          assignmentCallers,
			"readModels":                   assignmentCallers,
			"readProfiles":                 assignmentCallers,
			"readAdminCatalog":             {"portal"},
			"readProviderCatalog":          {"portal"},
			"discoverProviderModels":       {"portal"},
			"createConnectionProbe":        {"portal"},
			"readFeeBudgetPolicy":          {"portal"},
			"putFeeBudgetPolicy":           {"portal"},
		},
	}, handlers)
	try.Check(err)
	application := transport.NewApplication(config, anchors, runtimeAuthority, runtimeView.DataEpoch, true, true, true)
	retain = true
	initialized := func(work context.Context) (bool, error) {
		return ReadInitializationState(work, siteClient, validators["SiteInitializationStatusResult"])
	}
	application.ConfigureBusiness(handler, nil, func(context.Context) error { return store.Close() }, func(context.Context) (bool, error) { return true, nil }, initialized)
	return application, nil
}

func validateConfig(config platform.ServiceConfig) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(config.Module != ModuleSlug, platform.CodeValidation, false, "配置module与本域服务身份不符")
	try.RejectIf(config.Listen == "" || !filepath.IsAbs(config.DataRoot), platform.CodeValidation, false, "本域监听或数据目录配置不合法")
	try.RejectIf(config.TrustAnchorRef == "" || config.SigningKeyRef == "", platform.CodeValidation, false, "本域服务身份引用不完整")
	for _, dependency := range []string{"identity", "site-config", "media", "jobs"} {
		try.RejectIf(config.Dependencies == nil || config.Dependencies[dependency] == "", platform.CodeDependencyUnavailable, true, "缺少本域启动依赖地址")
	}
	return nil
}

// ReadInitializationState只读site-config实际初始化权威，不以epoch推测。
func ReadInitializationState(ctx context.Context, client *gen.SiteConfigClient, validate func(json.RawMessage) error) (_ bool, caught error) {
	defer try.Return(&caught)
	work, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	deadline, _ := work.Deadline()
	id := platform.NewIdentifier()
	op := platform.OperationContext{RequestID: id, OperationID: id, RootOperationID: id, CallerService: ModuleSlug, Deadline: deadline.UTC().Format(time.RFC3339Nano), Actor: platform.AuthContext{Kind: "service", SubjectID: ModuleSlug, SiteID: "system", Grants: []string{}, ExpiresAt: deadline.UTC().Format(time.RFC3339Nano)}}
	raw := try.Value(client.ReadInitializationStatus(platform.WithOperationContext(platform.WithPortalProof(work, ""), op)))
	var status struct {
		Initialized bool `json:"initialized"`
	}
	try.RejectIf(validate(raw) != nil || json.Unmarshal(raw, &status) != nil, platform.CodeIntegrityError, false, "站点初始化权威响应不符合合同")
	return status.Initialized, nil
}

// ReadGatewaySiteID只取生产方严格响应的真实siteId，不把system或旧费用行当当前站点。
func ReadGatewaySiteID(ctx context.Context, client *gen.SiteConfigClient, epoch string, validate func(json.RawMessage) error) (_ string, caught error) {
	defer try.Return(&caught)
	work, cancel := context.WithTimeout(platform.WithPortalProof(ctx, ""), 2500*time.Millisecond)
	defer cancel()
	deadline, _ := work.Deadline()
	id := platform.NewIdentifier()
	op := platform.OperationContext{RequestID: id, OperationID: id, RootOperationID: id, CallerService: ModuleSlug, Actor: platform.AuthContext{Kind: "service", SubjectID: ModuleSlug}, DataEpoch: epoch, Deadline: deadline.UTC().Format(time.RFC3339Nano)}
	raw := try.Value(client.ReadSiteConfig(platform.WithOperationContext(work, op)))
	try.RejectIf(validate(raw) != nil, platform.CodeIntegrityError, false, "站点配置响应不符合生产合同")
	var result struct {
		Config struct {
			SiteID string `json:"siteId"`
		} `json:"config"`
	}
	try.RejectIf(json.Unmarshal(raw, &result) != nil || result.Config.SiteID == "", platform.CodeDependencyUnavailable, true, "网关当前站点尚未初始化")
	return result.Config.SiteID, nil
}
