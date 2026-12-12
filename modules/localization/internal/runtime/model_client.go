package runtime

import (
	"context"
	"encoding/json"
	"math"
	"unicode/utf8"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/modelclient"
	"nice-wiki/libs/platform/outbox"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/localization/internal/gen"
)

type InvokeModelInput = platform.InvokeModelRequest
type InvokeModelResult = platform.InvokeModelOutcome

// PlanTaskRoute 是免费任务路由的保守主候选快照。
type PlanTaskRoute struct {
	TaskID            string
	ProfileID         string
	CostClass         string
	RouteVersion      platform.Hash
	ModelID           string
	ModelSnapshotHash platform.Hash
	Concurrency       int
}

// ConfigureExecutionAdapters 仅注入平台适配器，构造期间不探测或调用模型。
func ConfigureExecutionAdapters(gateway platform.GatewayClient, publisher platform.EventPublisher) error {
	store, _ := LanguageGateway()
	if store == nil {
		return platform.NewError(platform.CodeDependencyUnavailable, true, "本地化存储未装配")
	}
	store.gateway = gateway
	store.publisher = publisher
	return nil
}

// ConfigurePlanAdapters 装配免费路由、token 估价、报价与任务提交端口。
func ConfigurePlanAdapters(gateway *gen.ModelGatewayClient, jobs *gen.JobsClient, validators map[string]func(json.RawMessage) error) (caught error) {
	defer try.Return(&caught)
	store, _ := LanguageGateway()
	try.RejectIf(store == nil || gateway == nil || jobs == nil, platform.CodeDependencyUnavailable, true, "本地化计划生产方未装配")
	for _, name := range []string{"GatewayResolveTaskRouteResult", "GatewayEstimateTokensResult", "GatewayQuoteCostResult", "JobsCreateJobResult"} {
		try.RejectIf(validators[name] == nil, platform.CodeDependencyUnavailable, true, "本地化计划响应校验器未装配")
	}
	store.planGateway = gateway
	store.planJobs = jobs
	store.planValidators = validators
	return nil
}

func validatePlanPayload(name string, raw json.RawMessage) error {
	store, _ := LanguageGateway()
	if store == nil || store.planValidators[name] == nil {
		return platform.NewError(platform.CodeDependencyUnavailable, true, "本地化计划响应校验未装配")
	}
	return store.planValidators[name](raw)
}

// ResolvePlanTaskRoute 只读取当前 eligible 主候选，不创建调用或费用。
func ResolvePlanTaskRoute(ctx context.Context, op OperationContext, taskID string) (_ PlanTaskRoute, caught error) {
	defer try.Return(&caught)
	store, _ := LanguageGateway()
	try.RejectIf(store == nil || store.planGateway == nil, platform.CodeDependencyUnavailable, true, "模型任务路由未装配")
	raw, err := store.planGateway.ResolveTaskRoute(SourceOperation(ctx, op), struct {
		TaskID    string `json:"taskId"`
		CostClass string `json:"costClass"`
	}{taskID, op.CostClass})
	try.Check(err)
	err = validatePlanPayload("GatewayResolveTaskRouteResult", raw)
	try.Check(err)
	var response struct {
		Resolved struct {
			Profile struct {
				ProfileID   string `json:"profileId"`
				CostClass   string `json:"costClass"`
				Concurrency int    `json:"concurrency"`
			} `json:"profile"`
			Assignment struct {
				TaskID string `json:"taskId"`
			} `json:"assignment"`
		} `json:"resolved"`
		Candidates []struct {
			Model struct {
				ModelID string `json:"modelId"`
			} `json:"model"`
			ModelSnapshotHash string `json:"modelSnapshotHash"`
		} `json:"candidates"`
		RouteVersion string `json:"routeVersion"`
	}
	try.RejectIf(json.Unmarshal(raw, &response) != nil || response.Resolved.Assignment.TaskID != taskID ||
		response.Resolved.Profile.CostClass != op.CostClass || response.Resolved.Profile.ProfileID == "" ||
		len(response.Candidates) == 0 || !platform.ValidHash(response.RouteVersion) ||
		!platform.ValidIdentifier(response.Candidates[0].Model.ModelID) ||
		!platform.ValidHash(response.Candidates[0].ModelSnapshotHash), platform.CodeIntegrityError, false, "模型任务路由作用域或主候选不一致")
	return PlanTaskRoute{
		TaskID:            taskID,
		ProfileID:         response.Resolved.Profile.ProfileID,
		CostClass:         response.Resolved.Profile.CostClass,
		RouteVersion:      platform.Hash(response.RouteVersion),
		ModelID:           response.Candidates[0].Model.ModelID,
		ModelSnapshotHash: platform.Hash(response.Candidates[0].ModelSnapshotHash),
		Concurrency:       response.Resolved.Profile.Concurrency,
	}, nil
}

// EstimatePlanTextTokens 按生产方接口上限分批估算完整 Unicode 文本，不截断。
func EstimatePlanTextTokens(ctx context.Context, op OperationContext, modelID string, texts []string) (_ int64, caught error) {
	defer try.Return(&caught)
	store, _ := LanguageGateway()
	try.RejectIf(store == nil || store.planGateway == nil, platform.CodeDependencyUnavailable, true, "免费token估算未装配")
	try.RejectIf(!platform.ValidIdentifier(modelID), platform.CodeValidation, false, "token估算模型标识不合法")
	chunks := make([]string, 0, 256)
	var total int64
	flush := func() (caught error) {
		defer try.Return(&caught)
		if len(chunks) == 0 {
			return nil
		}
		raw, err := store.planGateway.EstimateTokens(SourceOperation(ctx, op), struct {
			ModelID  string                    `json:"modelId"`
			Texts    []string                  `json:"texts"`
			Messages []platform.GatewayMessage `json:"messages"`
		}{modelID, chunks, []platform.GatewayMessage{}})
		try.Check(err)
		err = validatePlanPayload("GatewayEstimateTokensResult", raw)
		try.Check(err)
		var response struct {
			InputTokens      int64  `json:"inputTokens"`
			EstimatorVersion string `json:"estimatorVersion"`
		}
		try.RejectIf(json.Unmarshal(raw, &response) != nil || response.InputTokens < 0 || response.EstimatorVersion == "" ||
			response.InputTokens > math.MaxInt64-total, platform.CodeIntegrityError, false, "免费token估算回执不合法")
		total += response.InputTokens
		chunks = chunks[:0]
		return nil
	}
	for _, text := range texts {
		try.RejectIf(!utf8.ValidString(text), platform.CodeIntegrityError, false, "待估文本不是有效UTF8")
		for len(text) > 0 {
			end := 0
			for end < len(text) && end < 4096 {
				_, size := utf8.DecodeRuneInString(text[end:])
				end += size
			}
			chunks = append(chunks, text[:end])
			text = text[end:]
			if len(chunks) == 256 {
				try.Check(flush())
			}
		}
	}
	try.Check(flush())
	return total, nil
}

// QuotePlanCost 只读当前真实固定价目，不写预算、额度或账本。
func QuotePlanCost(ctx context.Context, op OperationContext, modelID string, inputTokens, maximumOutputTokens int64) (_ gen.QuoteCostResult, caught error) {
	defer try.Return(&caught)
	store, _ := LanguageGateway()
	try.RejectIf(store == nil || store.planGateway == nil, platform.CodeDependencyUnavailable, true, "免费费用报价未装配")
	raw, err := store.planGateway.QuoteCost(SourceOperation(ctx, op), struct {
		ModelID             string `json:"modelId"`
		InputTokens         int64  `json:"inputTokens"`
		MaximumOutputTokens int64  `json:"maximumOutputTokens"`
	}{modelID, inputTokens, maximumOutputTokens})
	try.Check(err)
	err = validatePlanPayload("GatewayQuoteCostResult", raw)
	try.Check(err)
	var result gen.QuoteCostResult
	try.RejectIf(json.Unmarshal(raw, &result) != nil || result.PriceSnapshot.ModelId != modelID ||
		(result.PricingKnown && result.MaximumCost == nil) || (!result.PricingKnown && result.MaximumCost != nil), platform.CodeIntegrityError, false, "免费费用报价回执不合法")
	return result, nil
}

// CreatePlanJob 持久提交一条任务并按严格响应识别真实接受回执。
func CreatePlanJob(ctx context.Context, op OperationContext, input any, idempotencyKey string) (_ gen.AcceptedJob, caught error) {
	defer try.Return(&caught)
	store, _ := LanguageGateway()
	try.RejectIf(store == nil || store.planJobs == nil, platform.CodeDependencyUnavailable, true, "本地化计划任务端口未装配")
	raw, err := store.planJobs.CreateJob(SourceOperation(ctx, op), input, idempotencyKey)
	try.Check(err)
	err = validatePlanPayload("JobsCreateJobResult", raw)
	try.Check(err)
	var response struct {
		Job gen.AcceptedJob `json:"job"`
	}
	try.RejectIf(json.Unmarshal(raw, &response) != nil || !platform.ValidIdentifier(response.Job.JobId) ||
		!platform.ValidIdentifier(response.Job.OperationId) || response.Job.State != "queued", platform.CodeIntegrityError, false, "任务接受回执不合法")
	return response.Job, nil
}
func InvokeModel(ctx context.Context, op OperationContext, input InvokeModelInput) (InvokeModelResult, error) {
	store, _ := LanguageGateway()
	if store == nil || store.gateway == nil {
		return InvokeModelResult{}, platform.NewError(platform.CodeDependencyUnavailable, true, "本地化模型适配器未装配")
	}
	return modelclient.InvokeModel(ctx, store.gateway, op, input)
}

// PublishBatch 使用平台单批outbox；租约、旧代丢弃和失败退避只由平台实现。
func PublishBatch(ctx context.Context, limit int) (platform.RelayBatchResult, error) {
	store, runtimeClient := LanguageGateway()
	if store == nil || runtimeClient == nil || store.publisher == nil {
		return platform.RelayBatchResult{}, platform.NewError(platform.CodeDependencyUnavailable, true, "本地化事件发布依赖未装配")
	}
	return outbox.RunRelayBatch(ctx, outbox.NewStore(store.db), store.publisher, platform.RelayConfig{BatchLimit: limit, PollMillis: 1000, Runtime: func(work context.Context) (_ platform.RuntimeView, caught error) {
		defer try.Return(&caught)
		view := try.Value(runtimeClient.ReadRuntimeState(work))
		var state string
		try.IO(store.db.QueryRowContext(work, `SELECT state FROM local_barrier WHERE singleton=1`).Scan(&state), platform.CodeInternal, false, "本地化屏障不可读取")
		try.RejectIf(state != "released", platform.CodeLocked, true, "本地化屏障暂停事件转发")
		return view, nil
	}})
}
