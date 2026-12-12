// Package model 装配索引域的公共模型机制，不直接访问模型供应方。
package model

import (
	"context"
	"database/sql"
	"encoding/json"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/apivalidate"
	"nice-wiki/libs/platform/modelclient"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/knowledge/internal/gen"
)

type OperationContext = platform.OperationContext
type InvokeModelInput struct {
	SemanticKey string                         `json:"-"`
	Request     platform.CreateInvocationInput `json:"request"`
	Stream      bool                           `json:"stream"`
}
type InvokeModelResult = platform.InvokeModelOutcome

type ModelRuntime struct {
	Raw                  *gen.ModelGatewayClient
	ValidateTokenization func(json.RawMessage) error
	ValidateUsage        func(json.RawMessage) error
	DB                   *sql.DB
	WriteWindow          platform.WriteWindowConfig
	Expectations         map[string]ModelExpectation
	OwnerID              string
	BeforeDispatch       func(context.Context) error
	Gateway              platform.GatewayClient
	AdmissionPermit      *platform.AdmissionPermit
	OnEvent              func(platform.StreamEvent) error
}
type modelRuntimeKey struct{}

// NewModelRuntime 仅从生产方 schema 构造严格公共网关适配。
func NewModelRuntime(raw *gen.ModelGatewayClient, db *sql.DB, window platform.WriteWindowConfig) (_ ModelRuntime, caught error) {
	defer try.Return(&caught)
	validators := try.Value(apivalidate.NewPayloadValidators([]byte(gen.PayloadValidationSpec),
		"CreateInvocationResult", "CancelInvocationResult", "StreamEvent", "GetInvocationResult",
		"LookupInvocationResult", "GatewayTokenizeTextResult", "GatewayQueryUsageResult",
	))
	gateway := try.Value(modelclient.NewGatewayClient(raw, validators))
	return ModelRuntime{Raw: raw, ValidateUsage: validators["GatewayQueryUsageResult"], ValidateTokenization: validators["GatewayTokenizeTextResult"], Gateway: gateway, DB: db, WriteWindow: window}, nil
}
func WithModelRuntime(ctx context.Context, runtime ModelRuntime) context.Context {
	return context.WithValue(ctx, modelRuntimeKey{}, runtime)
}

// InvokeModel 将幂等、续读、取消交给平台；本域只绑定步骤及已消费的许可。
func InvokeModel(ctx context.Context, op OperationContext, input InvokeModelInput) (_ InvokeModelResult, caught error) {
	defer try.Return(&caught)
	runtime, ok := ctx.Value(modelRuntimeKey{}).(ModelRuntime)
	try.RejectIf(!ok || runtime.Gateway == nil, platform.CodeDependencyUnavailable, false, "模型网关执行链未装配")
	if op.CostClass == platform.CostClassQA {
		input.Request.AdmissionPermit = runtime.AdmissionPermit
	}
	if expected, ok := runtime.Expectations[input.Request.TaskID]; ok {
		input.Request.ExpectedRouteVersion = expected.RouteVersion
		input.Request.ExpectedPriceSnapshots = expected.Prices
	}
	semantic := input.SemanticKey
	if semantic == "" {
		semantic = input.Request.IDempotencyKey
	}
	key := "knowledge." + platform.HashBytes([]byte(op.OperationID+":"+semantic))
	key, original, found, err := BeginModelStep(ctx, op, runtime, key, semantic, input.Request)
	try.Check(err)
	if found {
		return original, nil
	}
	input.Request.IDempotencyKey = key // 实际RPC/lookup用持久原key；助手临时摘要不是外发幂等字段。
	if runtime.BeforeDispatch != nil {
		if err = runtime.BeforeDispatch(ctx); err != nil {
			if HasCompleteResult(original) {
				return original, nil
			}
			return InvokeModelResult{}, err
		}
	}
	err = MarkModelDispatch(ctx, op, runtime, key)
	try.Check(err)
	outcome, err := modelclient.InvokeModel(platform.WithOperationContext(ctx, op), runtime.Gateway, op, platform.InvokeModelRequest{Request: input.Request, IDempotencyKey: key, Stream: true, OnEvent: func(event platform.StreamEvent) error {
		if err := SaveModelProgress(ctx, op, runtime, key, event); err != nil {
			return err
		}
		if input.Stream && runtime.OnEvent != nil {
			return runtime.OnEvent(event)
		}
		return nil
	}})
	if outcome.InvocationID != "" {
		if saved := RecordModelObservation(ctx, op, runtime, key, outcome); saved != nil {
			return outcome, saved
		}
	}
	if err != nil {
		if HasCompleteResult(original) {
			return original, nil
		}
		return outcome, err
	}
	if !HasCompleteResult(outcome) && HasCompleteResult(original) {
		return original, nil
	}
	return outcome, nil
}

// CompletedOutput 只读取终态结构化结果，收费未知、失败和缺输出均不重算。
func CompletedOutput(outcome InvokeModelResult, capability string) (_ *platform.ModelOutput, caught error) {
	defer try.Return(&caught)
	try.RejectIf(!HasCompleteResult(outcome), platform.CodeDependencyUnavailable, false, "模型结果未成功完成，保留原调用待查")
	if outcome.CurrentSnapshot != nil && outcome.CurrentSnapshot.Output != nil {
		try.RejectIf(outcome.CurrentSnapshot.Output.Capability != capability, platform.CodeIntegrityError, false, "原模型当前完整输出能力不一致")
		return outcome.CurrentSnapshot.Output, nil
	}
	var output *platform.ModelOutput
	for _, event := range outcome.Events {
		if event.Output != nil {
			try.RejectIf(output != nil || event.Event != platform.StreamCompleted || event.Output.Capability != capability, platform.CodeIntegrityError, false, "模型结构结果不唯一或能力不匹配")
			output = event.Output
		}
	}
	try.RejectIf(output == nil, platform.CodeIntegrityError, false, "模型缺少结构化完成结果")
	return output, nil
}

// BindAdmissionPermit 复制请求独立的运行上下文；网关仍负责权威验签。
func BindAdmissionPermit(ctx context.Context, op OperationContext, permit *gen.AdmissionPermit) (_ context.Context, caught error) {
	defer try.Return(&caught)
	if op.CostClass != platform.CostClassQA {
		return ctx, nil
	}
	runtime, ok := ctx.Value(modelRuntimeKey{}).(ModelRuntime)
	try.RejectIf(!ok, platform.CodeDependencyUnavailable, false, "模型执行链未装配")
	runtime.AdmissionPermit = nil
	if op.CostClass == platform.CostClassQA {
		try.RejectIf(permit == nil || permit.Token == "" || permit.RequestId != op.RootOperationID || permit.DataEpoch != op.DataEpoch || (op.Actor.Kind == "visitor" && permit.SubjectId != op.Actor.SubjectID) || (op.Actor.Kind == "service" && op.CallerService != "qa") || (permit.Action != "qa.ask" && permit.Action != "qa.followup") || string(permit.Audience) != "model-gateway", platform.CodeForbidden, false, "知识模型调用缺少本轮已消费准入许可")
		runtime.AdmissionPermit = &platform.AdmissionPermit{AdmissionID: permit.AdmissionId, RequestID: permit.RequestId, SubjectID: permit.SubjectId, Action: permit.Action, Token: permit.Token, ExpiresAt: platform.Timestamp(permit.ExpiresAt.UTC().Format("2006-01-02T15:04:05.999999999Z07:00")), SessionBudgetScope: permit.SessionBudgetScope, NetworkBudgetScope: permit.NetworkBudgetScope, DataEpoch: permit.DataEpoch, Audience: string(permit.Audience)}
	}
	return WithModelRuntime(ctx, runtime), nil
}

// WithModelLease 仅装配jobs真实CheckLease；原结果复用无新付费，派发前锁外核权威。
func WithModelLease(ctx context.Context, check func(context.Context) error) (context.Context, error) {
	runtime, ok := ctx.Value(modelRuntimeKey{}).(ModelRuntime)
	if !ok || check == nil {
		return nil, platform.NewError(platform.CodeDependencyUnavailable, false, "模型步骤缺真实租约检查")
	}
	runtime.BeforeDispatch = check
	return WithModelRuntime(ctx, runtime), nil
}

type ModelExpectation struct {
	RouteVersion platform.Hash
	Prices       []platform.ExpectedPriceSnapshot
}

// WithModelExpectations 只绑定原明确批准的MG opaque路由与真实价格快照；接受事务CAS由MG拥有。
func WithModelExpectations(ctx context.Context, expectations map[string]ModelExpectation) (context.Context, error) {
	runtime, ok := ctx.Value(modelRuntimeKey{}).(ModelRuntime)
	if !ok {
		return nil, platform.NewError(platform.CodeDependencyUnavailable, false, "原模型批准策略未装配")
	}
	runtime.Expectations = map[string]ModelExpectation{}
	for task, value := range expectations {
		value.Prices = append([]platform.ExpectedPriceSnapshot{}, value.Prices...)
		runtime.Expectations[task] = value
	}
	return WithModelRuntime(ctx, runtime), nil
}

type TokenizeSourceInput struct {
	ModelID string             `json:"modelId"`
	Space   gen.EmbeddingSpace `json:"space"`
	Text    string             `json:"text"`
}
type TokenizeSourceResult struct {
	TokenEnds  []int `json:"tokenEnds"`
	TokenCount int   `json:"tokenCount"`
}

// TokenizeSource 只调用免费真实BPE端口，核完整空间与原文字节，不猜测分词。
func TokenizeSource(ctx context.Context, op OperationContext, input TokenizeSourceInput) (_ TokenizeSourceResult, caught error) {
	defer try.Return(&caught)
	runtime, ok := ctx.Value(modelRuntimeKey{}).(ModelRuntime)
	try.RejectIf(!ok || runtime.Raw == nil || runtime.ValidateTokenization == nil, platform.CodeDependencyUnavailable, false, "真实分词端口未装配")
	service := op
	service.CallerService = "knowledge"
	service.Actor = platform.AuthContext{SubjectID: "knowledge", Kind: "service", SiteID: op.Actor.SiteID, ExpiresAt: op.Deadline, Grants: []string{}}
	raw, err := runtime.Raw.TokenizeText(platform.WithOperationContext(platform.WithPortalProof(ctx, ""), service), struct {
		ModelID string `json:"modelId"`
		Text    string `json:"text"`
	}{input.ModelID, input.Text})
	try.Check(err)
	err = runtime.ValidateTokenization(raw)
	try.Check(err)
	var result struct {
		Space            gen.EmbeddingSpace `json:"embeddingSpace"`
		TokenizerVersion string             `json:"tokenizerVersion"`
		TokenCount       int                `json:"tokenCount"`
		TokenEnds        []int              `json:"byteTokenEnds"`
		TextHash         string             `json:"textHash"`
	}
	try.RejectIf(json.Unmarshal(raw, &result) != nil || result.Space != input.Space || result.TokenizerVersion != input.Space.PreprocessingVersion || result.TextHash != platform.HashBytes([]byte(input.Text)) || result.TokenCount != len(result.TokenEnds), platform.CodeIntegrityError, false, "真实分词来源、空间或计数不一致")
	previous := 0
	for _, end := range result.TokenEnds {
		try.RejectIf(end <= previous || end > len(input.Text), platform.CodeIntegrityError, false, "真实分词字节范围不一致")
		previous = end
	}
	try.RejectIf(previous != len(input.Text), platform.CodeIntegrityError, false, "真实分词未覆盖完整原文")
	return TokenizeSourceResult{TokenEnds: result.TokenEnds, TokenCount: result.TokenCount}, nil
}
