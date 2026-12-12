// Package app 装配 analytics 域的启动依赖与 HTTP 容器；不承载统计、审计、
// 导出或匿名访问业务规则。
package app

import (
	"context"
	"encoding/json"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/apivalidate"
	"nice-wiki/libs/platform/inbox"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/outbox"
	"nice-wiki/libs/platform/serviceclient"
	"nice-wiki/libs/platform/worker"
	analytics "nice-wiki/modules/analytics/internal"
	"nice-wiki/modules/analytics/internal/gen"
	"nice-wiki/modules/analytics/internal/transport"
)

// ModuleSlug 是本域服务身份；配置指向其他域时拒绝装配。
const ModuleSlug = "analytics"

// BuildApplication 校验 analytics 启动配置，装配服务依赖与业务入口。
func BuildApplication(ctx context.Context, config platform.ServiceConfig) (*transport.Application, error) {
	if config.Module != ModuleSlug {
		return nil, platform.NewError(platform.CodeValidation, false, "配置module与本域服务身份不符")
	}
	if err := lifecycle.EnsureDataLayout(config.DataRoot); err != nil {
		return nil, err
	}
	anchors, key, err := lifecycle.LoadServiceIdentity(config)
	if err != nil {
		return nil, err
	}

	runtimeAuthority, view, err := lifecycle.OpenRuntime(ctx, config, key)
	if err != nil {
		return nil, err
	}
	if config.Dependencies["identity"] == "" {
		return nil, platform.NewError(platform.CodeDependencyUnavailable, false, "identity授权地址未配置")
	}
	identity := serviceclient.NewIdentityClient(config.Dependencies["identity"], ModuleSlug, key)
	site := serviceclient.NewSiteConfigClient(config.Dependencies["site-config"], ModuleSlug, key)
	validator, err := apivalidate.NewPayloadValidator([]byte(gen.PayloadValidationSpec), "AnalyticsSiteConfigResult")
	if err != nil {
		return nil, err
	}
	siteID, err := readSiteIdentity(ctx, site, view.DataEpoch, validator)
	if err != nil {
		return nil, err
	}
	store, err := analytics.OpenStore(ctx, config.DataRoot, siteID, view.DataEpoch, key)
	if err != nil {
		return nil, err
	}
	if err = analytics.BindReportingTimeZone(ctx, store, config.ReportingTimeZone, view); err != nil {
		_ = store.Close()
		return nil, err
	}
	store.Window = lifecycle.CachedRuntime(runtimeAuthority)
	store.Authorize = apivalidate.NewIdentityAuthorizer(identity)
	if endpoint := config.Dependencies["model-gateway"]; endpoint != "" {
		validateUsagePage, e := apivalidate.NewPayloadValidator([]byte(gen.PayloadValidationSpec), "AnalyticsUsageStatisticsPageResult")
		if e != nil {
			_ = store.Close()
			return nil, e
		}
		store.UsageGateway = &analytics.UsageGateway{
			Reader:       serviceclient.NewModelGatewayClient(endpoint, ModuleSlug, key),
			ValidatePage: validateUsagePage,
			SiteID:       siteID,
			DataEpoch:    view.DataEpoch,
		}
	}
	recovery, cancelRecovery, recoveryOp := analytics.BackgroundOperation(ctx, store, 30*time.Second)
	if err = analytics.RecoverExports(recovery, recoveryOp); err != nil {
		cancelRecovery()
		_ = store.Close()
		return nil, err
	}
	cancelRecovery()
	if config.Dependencies["jobs"] == "" {
		_ = store.Close()
		return nil, platform.NewError(platform.CodeDependencyUnavailable, false, "jobs地址未配置")
	}
	jobs := serviceclient.NewJobsClient(config.Dependencies["jobs"], ModuleSlug, key)
	validators := worker.ResponseValidators{}
	for _, name := range []string{"ClaimJobResult", "StartJobResult", "HeartbeatJobResult", "CheckLeaseResult", "CompleteJobResult", "FailJobResult"} {
		validator, e := apivalidate.NewPayloadValidator([]byte(gen.PayloadValidationSpec), "AnalyticsJobs"+name)
		if e != nil {
			_ = store.Close()
			return nil, e
		}
		validators[name] = validator
	}
	store.Jobs, err = worker.NewJobsClient(jobs, validators)
	if err != nil {
		_ = store.Close()
		return nil, err
	}
	store.Submitter = jobs
	store.ValidateCreateJob, err = apivalidate.NewPayloadValidator([]byte(gen.PayloadValidationSpec), "AnalyticsJobsCreateJobResult")
	if err != nil {
		_ = store.Close()
		return nil, err
	}
	ack, e := apivalidate.NewPayloadValidator([]byte(gen.PayloadValidationSpec), "AnalyticsJobsAcknowledgeEventResult")
	if e != nil {
		_ = store.Close()
		return nil, e
	}
	store.Consumer, err = inbox.NewEventConsumer(jobs, ack)
	if err != nil {
		_ = store.Close()
		return nil, err
	}
	store.Publisher = outbox.NewEventPublisher(jobs)
	eventSchemas := map[string]string{"qa.turn.completed": "AnalyticsQaCompletedPayload", "qa.turn.failed": "AnalyticsQaFailedPayload", "invocation.settled": "AnalyticsSettledPayload", "invocation.reconciled": "AnalyticsReconciledPayload"}
	eventValidators := map[string]func(json.RawMessage) error{}
	for event, schema := range eventSchemas {
		validate, e := apivalidate.NewPayloadValidator([]byte(gen.PayloadValidationSpec), schema)
		if e != nil {
			_ = store.Close()
			return nil, e
		}
		eventValidators[event] = validate
	}
	store.ValidateEvent = func(name string, version int, payload json.RawMessage) error {
		validate := eventValidators[name]
		if version != 1 || validate == nil {
			return platform.NewError(platform.CodeUnsupportedSchema, false, "统计事件schema未登记")
		}
		return validate(payload)
	}
	application, err := transport.NewApplication(config, anchors, runtimeAuthority, store, identity)
	if err != nil {
		_ = store.Close()
		return nil, err
	}
	return application, nil
}

// readSiteIdentity只消费生产方严格完整响应中的真实siteId，不自行生成站点身份。
func readSiteIdentity(ctx context.Context, client *gen.SiteConfigClient, epoch string, validate func(json.RawMessage) error) (string, error) {
	work, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	deadline, _ := work.Deadline()
	id := platform.NewIdentifier()
	op := platform.OperationContext{RequestID: id, OperationID: id, RootOperationID: id, CallerService: ModuleSlug, Actor: platform.AuthContext{Kind: "service", SubjectID: ModuleSlug}, DataEpoch: epoch, Deadline: deadline.UTC().Format(time.RFC3339Nano)}
	raw, err := client.ReadSiteConfig(platform.WithOperationContext(work, op))
	if err != nil {
		return "", err
	}
	if err = validate(raw); err != nil {
		return "", platform.NewError(platform.CodeIntegrityError, false, "站点配置响应不符合生产合同")
	}
	var result struct {
		Config struct {
			SiteID string `json:"siteId"`
		} `json:"config"`
	}
	if json.Unmarshal(raw, &result) != nil || result.Config.SiteID == "" {
		return "", platform.NewError(platform.CodeDependencyUnavailable, true, "站点身份尚未建立")
	}
	return result.Config.SiteID, nil
}
