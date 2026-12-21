// Package model 装配索引域的公共模型机制，不直接访问模型供应方。
package model

import (
	"context"
	"database/sql"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/apivalidate"
	"nice-wiki/libs/platform/modelclient"
	"nice-wiki/libs/platform/serviceclient"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/knowledge/internal/gen"
)

type InvokeModelInput struct {
	SemanticKey string                         `json:"-"`
	Request     platform.CreateInvocationInput `json:"request"`
	Stream      bool                           `json:"stream"`
}
type InvokeModelResult = platform.InvokeModelOutcome

type ModelRuntime struct {
	Raw             *serviceclient.ModelGatewayClient
	DB              *sql.DB
	WriteWindow     platform.WriteWindowConfig
	OwnerID         string
	BeforeDispatch  func(context.Context) error
	Gateway         platform.GatewayClient
	AdmissionPermit *platform.AdmissionPermit
	OnEvent         func(platform.StreamEvent) error
}
type modelRuntimeKey struct{}

// NewModelRuntime 仅从生产方 schema 构造严格公共网关适配。
func NewModelRuntime(raw *serviceclient.ModelGatewayClient, db *sql.DB, window platform.WriteWindowConfig) (_ ModelRuntime, caught error) {
	defer try.Return(&caught)
	validators := try.Value(apivalidate.NewPayloadValidators([]byte(gen.PayloadValidationSpec),
		"CreateInvocationResult", "CancelInvocationResult", "StreamEvent", "GetInvocationResult", "LookupInvocationResult",
	))
	gateway := try.Value(modelclient.NewGatewayClient(raw, validators))
	return ModelRuntime{Raw: raw, Gateway: gateway, DB: db, WriteWindow: window}, nil
}
func WithModelRuntime(ctx context.Context, runtime ModelRuntime) context.Context {
	return context.WithValue(ctx, modelRuntimeKey{}, runtime)
}

// InvokeModel 将幂等、续读、取消交给平台；本域只绑定步骤及已消费的许可。
func InvokeModel(ctx context.Context, op platform.OperationContext, input InvokeModelInput) (_ InvokeModelResult, caught error) {
	defer try.Return(&caught)
	runtime, ok := ctx.Value(modelRuntimeKey{}).(ModelRuntime)
	try.RejectIf(!ok || runtime.Gateway == nil, platform.CodeDependencyUnavailable, false, "模型网关执行链未装配")
	if op.CostClass == platform.CostClassQA {
		input.Request.AdmissionPermit = runtime.AdmissionPermit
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
	try.Check(MarkModelDispatch(ctx, op, runtime, key))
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
