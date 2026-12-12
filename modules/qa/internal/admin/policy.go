package admin

import (
	"context"
	"encoding/json"
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/qa/internal/gen"
	qaruntime "nice-wiki/modules/qa/internal/runtime"
	"strconv"
)

type OperationContext = platform.OperationContext
type ReadQaPolicyInput struct{}
type ReadQaPolicyResult = gen.ReadQaPolicyResult
type ReadPublicCapabilityInput struct{}
type ReadPublicCapabilityResult = gen.ReadPublicCapabilityResult

func ReadQaPolicy(ctx context.Context, op OperationContext, input ReadQaPolicyInput) (_ ReadQaPolicyResult, caught error) {
	defer try.Return(&caught)
	try.Check(qaruntime.RequireAdmin(op, "qa.manage"))
	tx := try.Value(qaruntime.BeginRead(ctx, op))
	defer tx.Close()
	policy := try.Value(qaruntime.ReadPolicy(tx))
	return ReadQaPolicyResult{Policy: policy, Version: policy.Version}, nil
}

// ReadPublicCapability 读取公开策略，以及提问翻译和回答的模型就绪状态。
func ReadPublicCapability(ctx context.Context, op OperationContext, input ReadPublicCapabilityInput) (_ ReadPublicCapabilityResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.Actor.Kind != "service" || op.Actor.SubjectID != op.CallerService || (op.CallerService != "site-config" && op.CallerService != "public-site") || platform.PortalProofFrom(ctx) != "", platform.CodeForbidden, false, "不允许读取公开问答能力")
	tx := try.Value(qaruntime.BeginRead(ctx, op))
	runtime := tx.Runtime
	policy, policyErr := qaruntime.ReadPolicy(tx)
	tx.Close()
	try.Check(policyErr)
	if !policy.Enabled {
		return ReadPublicCapabilityResult{Available: false, Reason: gen.ReadPublicCapabilityResultReason("not_configured")}, nil
	}
	try.RejectIf(runtime.Models == nil, platform.CodeDependencyUnavailable, false, "模型配置权威未装配")
	tasks := []string{"qa.translate-question", "qa.answer"}
	raw := try.Value(runtime.Models.ReadTaskAvailability(qaruntime.ServiceReadContext(ctx, op), struct {
		Tasks []string `json:"taskIds"`
	}{tasks}))
	var response struct {
		Tasks []struct {
			TaskID    string `json:"taskId"`
			Available bool   `json:"available"`
			Reason    string `json:"reason"`
		} `json:"tasks"`
	}
	try.Check(qaruntime.DecodeResponse(runtime, "ModelTaskAvailabilityResult", raw, &response))
	try.RejectIf(len(response.Tasks) != len(tasks), platform.CodeDependencyUnavailable, false, "任务配置可用性回执不完整")
	result := ReadPublicCapabilityResult{Available: true, Reason: gen.ReadPublicCapabilityResultReason("available")}
	for i, item := range response.Tasks {
		try.RejectIf(item.TaskID != tasks[i] || item.Available != (item.Reason == "available"), platform.CodeDependencyUnavailable, false, "任务配置可用性回执不一致")
		if !item.Available {
			result.Available = false
			if item.Reason == "not_configured" {
				result.Reason = gen.ReadPublicCapabilityResultReason("not_configured")
			} else if result.Reason != gen.ReadPublicCapabilityResultReason("not_configured") {
				result.Reason = gen.ReadPublicCapabilityResultReason("unavailable")
			}
		}
	}
	return result, nil
}

type PutQaPolicyInput = gen.PutQaPolicyInput
type PutQaPolicyResult = gen.PutQaPolicyResult

// PutQaPolicy 乐观并发地替换公开问答策略；同幂等键重放原结果，不重复写。
func PutQaPolicy(ctx context.Context, op OperationContext, input PutQaPolicyInput) (_ PutQaPolicyResult, caught error) {
	defer try.Return(&caught)
	try.Check(qaruntime.RequireAdmin(op, "qa.manage"))
	tx := try.Value(qaruntime.BeginWrite(ctx, op))
	defer tx.Close()
	var replayed PutQaPolicyResult
	if found, replayErr := qaruntime.ReplayReceipt(tx, op, "qa.PutQaPolicy", input.IdempotencyKey, input, &replayed); replayErr != nil || found {
		return replayed, replayErr
	}
	current := try.Value(qaruntime.ReadPolicy(tx))
	try.RejectIf(current.Version != input.ExpectedVersion, platform.CodeVersionMismatch, false, "问答策略版本已变化")
	next := input.Policy
	next.Version = current.Version + 1
	raw, err := json.Marshal(next)
	try.RejectIf(err != nil || tx.Runtime.Validators["QaPolicy"] == nil || tx.Runtime.Validators["QaPolicy"](raw) != nil, platform.CodeValidation, false, "问答策略不符合合同")
	_, err = tx.Tx.ExecContext(tx.Context, `UPDATE qa_policy SET version=?,policy_json=? WHERE singleton=1 AND version=?`, next.Version, raw, current.Version)
	try.Map(err, qaruntime.StorageError)
	// 保留天数改了，进行中的会话也按“创建时间 + 新天数”到期：缩短立刻生效，延长也一并顺延。
	if delta := next.RecordRetentionDays - current.RecordRetentionDays; delta != 0 {
		_, err = tx.Tx.ExecContext(tx.Context, `UPDATE conversations SET expires_at=strftime('%Y-%m-%dT%H:%M:%fZ',expires_at,?) WHERE state='active'`, strconv.Itoa(delta)+" days")
		try.Map(err, qaruntime.StorageError)
	}
	result := PutQaPolicyResult{Policy: next}
	err = qaruntime.SaveReceipt(tx, op, "qa.PutQaPolicy", input.IdempotencyKey, input, result)
	try.Check(err)
	err = tx.Commit()
	try.Check(err)
	return result, nil
}
