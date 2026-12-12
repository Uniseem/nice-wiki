// Package app 只装配版本化生产方，不读取owner业务数据。
package app

import (
	"context"
	"encoding/json"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/apivalidate"
	"nice-wiki/libs/platform/serviceclient"
	"nice-wiki/libs/platform/try"
	jobs "nice-wiki/modules/jobs/internal"
	"nice-wiki/modules/jobs/internal/gen"
)

func ReadQueueSiteID(ctx context.Context, client *gen.SiteConfigClient, epoch string, validate func(json.RawMessage) error) (_ string, caught error) {
	defer try.Return(&caught)
	try.RejectIf(client == nil || validate == nil || !platform.ValidIdentifier(epoch), platform.CodeDependencyUnavailable, true, "站点身份读取器未完整装配")
	work, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	deadline, _ := work.Deadline()
	id := platform.NewIdentifier()
	op := platform.OperationContext{RequestID: id, OperationID: id, RootOperationID: id, CallerService: ModuleSlug, DataEpoch: epoch, Deadline: deadline.UTC().Format(time.RFC3339Nano), Actor: platform.AuthContext{Kind: "service", SubjectID: ModuleSlug}}
	raw, err := client.ReadSiteConfig(platform.WithOperationContext(work, op))
	try.Check(err)
	err = validate(raw)
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "当前站点配置响应不符合合同")
	var result struct {
		Config struct {
			SiteID string `json:"siteId"`
		} `json:"config"`
	}
	try.RejectIf(json.Unmarshal(raw, &result) != nil || result.Config.SiteID == "", platform.CodeDependencyUnavailable, true, "当前站点身份尚未建立")
	return result.Config.SiteID, nil
}
func NewOwnerRecoveryChecker(config platform.ServiceConfig, key platform.SigningKey, siteID jobs.SiteIDProvider) (_ jobs.OwnerRecoveryChecker, caught error) {
	defer try.Return(&caught)
	try.RejectIf(siteID == nil, platform.CodeDependencyUnavailable, true, "站点身份按需读取器尚未装配")
	validate := try.Value(apivalidate.NewPayloadValidator([]byte(gen.PayloadValidationSpec), "KnowledgeOwnerRecoveryResult"))
	// 各任务所属服务提供同一形状的恢复证明接口（结果都是公共 OwnerRecoveryResult）。
	owners := map[string]func(context.Context, string, any) (json.RawMessage, error){}
	if url := config.Dependencies["knowledge"]; url != "" {
		owners["knowledge"] = serviceclient.NewKnowledgeClient(url, ModuleSlug, key).ReadJobRecovery
	}
	if url := config.Dependencies["analytics"]; url != "" {
		owners["analytics"] = serviceclient.NewAnalyticsClient(url, ModuleSlug, key).ReadJobRecovery
	}
	if url := config.Dependencies["media"]; url != "" {
		owners["media"] = serviceclient.NewMediaClient(url, ModuleSlug, key).ReadJobRecovery
	}
	return func(ctx context.Context, original platform.OperationContext, input jobs.OwnerRecoveryRequest) (_ jobs.OwnerRecoveryResult, caught error) {
		defer try.Return(&caught)
		// 管理员人工重试时 ctx 带着其委托证明；恢复证明只以 jobs 服务身份读取。
		ctx = platform.WithPortalProof(ctx, "")
		result := jobs.OwnerRecoveryResult{Status: "unknown", PaidResultRefs: []string{}}
		readRecovery := owners[input.Owner]
		if readRecovery == nil {
			return result, platform.NewError(platform.CodeDependencyUnavailable, true, "任务所属域恢复读取尚未装配")
		}
		if input.DataEpoch != original.DataEpoch {
			return result, platform.NewError(platform.CodeVersionMismatch, false, "原任务恢复读取代次不可确认")
		}
		currentSiteID, err := siteID(ctx, input.DataEpoch)
		if err != nil {
			return result, err
		}
		if currentSiteID == "" {
			return result, platform.NewError(platform.CodeDependencyUnavailable, true, "原任务恢复读取站点尚未建立")
		}
		try.RejectIf(!platform.ValidIdentifier(currentSiteID), platform.CodeIntegrityError, false, "原任务恢复读取站点身份不合法")
		work, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		deadline, _ := work.Deadline()
		id := platform.NewIdentifier()
		expires := deadline.UTC().Format(time.RFC3339Nano)
		op := platform.OperationContext{RequestID: id, OperationID: id, RootOperationID: input.RootOperationID, CallerService: ModuleSlug, DataEpoch: input.DataEpoch, Deadline: expires, Actor: platform.AuthContext{Kind: "service", SubjectID: ModuleSlug, SiteID: currentSiteID, ExpiresAt: expires}}
		raw, err := readRecovery(platform.WithOperationContext(work, op), input.JobID, input)
		if err != nil {
			return result, err
		}
		try.RejectIf(validate(raw) != nil || json.Unmarshal(raw, &result) != nil, platform.CodeIntegrityError, false, "任务所属域恢复证明不符合合同")
		try.RejectIf(result.ResultRef != nil && (result.ResultRef.Owner != input.Owner || result.ResultRef.Version < 1), platform.CodeIntegrityError, false, "任务所属域结果引用身份不匹配")
		return result, nil
	}, nil
}
