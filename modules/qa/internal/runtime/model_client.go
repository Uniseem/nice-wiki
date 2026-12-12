package runtime

import (
	"context"
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/modelclient"
	"nice-wiki/libs/platform/try"
)

type InvokeModelInput struct {
	Request platform.CreateInvocationInput `json:"request"`
	Stream  bool                           `json:"stream"`
}
type InvokeModelResult = platform.InvokeModelOutcome

// InvokeModel 只装配本域步骤与原准入许可，付费/续读/取消交平台。
func InvokeModel(ctx context.Context, op OperationContext, input InvokeModelInput) (_ InvokeModelResult, caught error) {
	defer try.Return(&caught)
	runtime := try.Value(FromContext(ctx))
	try.RejectIf(runtime.Gateway == nil, platform.CodeDependencyUnavailable, false, "问答模型网关尚未装配")
	if op.CostClass == platform.CostClassQA {
		permit := runtime.Permit()
		try.RejectIf(permit == nil, platform.CodeForbidden, false, "问答模型调用缺少已消费许可")
		input.Request.AdmissionPermit = permit
	}
	key := "qa." + platform.HashBytes([]byte(op.OperationID+":"+input.Request.IDempotencyKey))
	input.Request.IDempotencyKey = key
	outcome, err := modelclient.InvokeModel(platform.WithOperationContext(platform.WithPortalProof(ctx, ""), op), runtime.Gateway, op, platform.InvokeModelRequest{Request: input.Request, IDempotencyKey: key, Stream: input.Stream, OnEvent: runtime.OnModelEvent, OnAccepted: runtime.OnModelAccepted})
	if err == nil && outcome.CurrentSnapshot != nil && outcome.CurrentSnapshot.Invocation.RateLimitMessage != nil {
		err = platform.NewError(platform.CodeRateLimited, false, "%s", *outcome.CurrentSnapshot.Invocation.RateLimitMessage)
	}
	return outcome, err
}

// ModelText 只读取网关已持久化的完整winning文本；费用状态另行保留。
func ModelText(outcome InvokeModelResult) (string, error) {
	if outcome.State != "completed" || outcome.CurrentSnapshot == nil || outcome.CurrentSnapshot.Output == nil || outcome.CurrentSnapshot.Output.Text == nil {
		return "", platform.NewError(platform.CodeDependencyUnavailable, false, "模型完整文本尚未持久化，保留原调用待查询")
	}
	return *outcome.CurrentSnapshot.Output.Text, nil
}
