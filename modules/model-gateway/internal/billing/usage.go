package billing

import (
	"context"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	gatewayruntime "nice-wiki/modules/model-gateway/internal/runtime"
)

type RecordUsageInput struct {
	InvocationID      string `json:"invocationId"`
	AttemptID         string `json:"attemptId"`
	ProviderRequestID string `json:"providerRequestId"`
	InputTokens       int    `json:"inputTokens"`
	OutputTokens      int    `json:"outputTokens"`
	UsageHash         string `json:"usageHash"`
}

type RecordUsageResult struct {
	Accepted  bool `json:"accepted"`
	Duplicate bool `json:"duplicate"`
}

func UsageDigest(input RecordUsageInput) string {
	raw, _ := platform.CanonicalJSON([]any{input.ProviderRequestID, input.InputTokens, input.OutputTokens})
	return platform.HashBytes(raw)
}

// RecordUsage 保存 Token 限流所需的供应方用量和真实调用 ID。
func RecordUsage(ctx context.Context, op platform.OperationContext, input RecordUsageInput) (_ RecordUsageResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(input.UsageHash != UsageDigest(input), platform.CodeIntegrityError, false, "供应方用量摘要不一致")
	tx := try.Value(gatewayruntime.BeginFinalization(ctx, op))
	defer tx.Close()
	record := try.Value(gatewayruntime.ReadInvocationRecord(tx, op, input.InvocationID))
	attempt := try.Value(gatewayruntime.ReadAttemptRecord(tx, input.AttemptID))
	try.RejectIf(attempt.Attempt.InvocationId != record.Invocation.InvocationId || attempt.DispatchedNS == 0, platform.CodeForbidden, false, "未派发尝试不能接受供应方用量")
	var previousHash, previousAttempt string
	err := tx.Tx.QueryRowContext(tx.Context, `SELECT usage_hash,attempt_id FROM invocation_usage WHERE provider_id=? AND provider_request_id=?`, attempt.Provider.ProviderId, input.ProviderRequestID).Scan(&previousHash, &previousAttempt)
	if err == nil {
		try.RejectIf(previousHash != input.UsageHash || previousAttempt != input.AttemptID, platform.CodeIntegrityError, false, "相同供应方调用ID存在冲突用量")
		return RecordUsageResult{Accepted: true, Duplicate: true}, nil
	}
	try.Map(err, gatewayruntime.ExecutionStorageError)
	try.RejectIf(attempt.Attempt.ProviderRequestId != nil && *attempt.Attempt.ProviderRequestId != input.ProviderRequestID, platform.CodeIntegrityError, false, "供应方调用ID与本次尝试不一致")
	raw, _ := platform.CanonicalJSON(input)
	try.Map(platform.Exec(tx.Context, tx.Tx, `INSERT INTO invocation_usage(provider_id,provider_request_id,invocation_id,attempt_id,usage_hash,usage_json,created_ns) VALUES(?,?,?,?,?,?,?)`, attempt.Provider.ProviderId, input.ProviderRequestID, input.InvocationID, input.AttemptID, input.UsageHash, raw, time.Now().UnixNano()), gatewayruntime.ExecutionStorageError)
	attempt.Attempt.ProviderRequestId = &input.ProviderRequestID
	attempt.UsageHash = input.UsageHash
	try.Check(gatewayruntime.SaveAttemptRecord(tx, attempt))
	for i := range record.Invocation.Attempts {
		if record.Invocation.Attempts[i].AttemptId == input.AttemptID {
			record.Invocation.Attempts[i] = attempt.Attempt
		}
	}
	if record.ActiveAttemptID == input.AttemptID {
		record.Invocation.ProviderRequestId = &input.ProviderRequestID
	}
	try.Check(gatewayruntime.SaveInvocationRecord(tx, record))
	try.Map(platform.Exec(tx.Context, tx.Tx, `UPDATE reservations SET state='settled' WHERE attempt_id=?`, input.AttemptID), gatewayruntime.ExecutionStorageError)
	try.Map(platform.Exec(tx.Context, tx.Tx, `UPDATE fee_commitments SET state='settled' WHERE attempt_id=?`, input.AttemptID), gatewayruntime.ExecutionStorageError)
	try.Check(tx.Commit())
	return RecordUsageResult{Accepted: true}, nil
}
