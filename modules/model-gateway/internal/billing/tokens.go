package billing

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/model-gateway/internal/gen"
	gatewayruntime "nice-wiki/modules/model-gateway/internal/runtime"
)

// PriceSnapshot 保留调用记录中的兼容字段，本站不再计算或结算美元费用。
func ModelPrice(model gen.Model, epoch string, now time.Time) gen.PriceSnapshot {
	warning := "当前版本已暂停计费。"
	raw, _ := platform.CanonicalJSON([]any{"model-identity-v1", epoch, model.ModelId, model.ProviderModelVersion, model.Version})
	return gen.PriceSnapshot{
		PriceSnapshotId: platform.HashBytes(raw),
		ModelId:         model.ModelId,
		Currency:        gen.USD,
		EffectiveAt:     gen.Timestamp(now.UTC()),
		PricingKnown:    false,
		Warning:         &warning,
	}
}

// ReserveAttempt 只记录 Token 限流所需的预算与作用域。
func ReserveAttempt(ctx context.Context, op platform.OperationContext, input ReserveAttemptInput) (caught error) {
	defer try.Return(&caught)
	tx := try.Value(gatewayruntime.BeginExecution(ctx, op, true))
	defer tx.Close()
	replay, err := gatewayruntime.ReplayExecutionReceipt(tx, op, "model-gateway.ReserveAttempt", input.IdempotencyKey, input, &struct{}{})
	try.Check(err)
	if replay {
		return nil
	}
	record := try.Value(gatewayruntime.ReadInvocationRecord(tx, op, input.InvocationID))
	attempt := input.PreparedAttempt
	try.RejectIf(attempt.Attempt.AttemptId != input.AttemptID || attempt.Attempt.InvocationId != input.InvocationID || attempt.Attempt.Ordinal != len(record.Invocation.Attempts)+1 || attempt.LeaseID != record.LeaseID || record.LeaseUntilNS <= time.Now().UnixNano(), platform.CodeStaleResult, false, "准备尝试与当前序列不一致")
	record.ActiveAttemptID = input.AttemptID
	try.RejectIf(record.CancelRequested, platform.CodeStaleResult, false, "已取消调用不能预留新尝试")
	try.RejectIf(op.CostClass == platform.CostClassQA && record.Binding == nil, platform.CodeForbidden, false, "问答缺少已验证许可范围")
	now := time.Now().UTC()
	try.Check(checkQATokenLimit(tx, record, attempt.InputTokenBudget+attempt.OutputTokenBudget, now))
	attemptRaw, _ := platform.CanonicalJSON(attempt.Attempt)
	modelRaw, _ := platform.CanonicalJSON(attempt.Model)
	providerRaw, _ := platform.CanonicalJSON(attempt.Provider)
	priceRaw, _ := platform.CanonicalJSON(attempt.Price)
	reservationID := attempt.Attempt.ReservationId
	try.Map(platform.Exec(tx.Context, tx.Tx, `INSERT INTO invocation_attempts(attempt_id,invocation_id,ordinal,attempt_json,model_json,provider_json,credential_version,price_snapshot_json,lease_id,lease_until_ns,input_token_budget,output_token_budget) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`, input.AttemptID, input.InvocationID, attempt.Attempt.Ordinal, attemptRaw, modelRaw, providerRaw, attempt.CredentialVersion, priceRaw, attempt.LeaseID, attempt.LeaseUntilNS, attempt.InputTokenBudget, attempt.OutputTokenBudget), gatewayruntime.ExecutionStorageError)
	try.Map(platform.Exec(tx.Context, tx.Tx, `INSERT INTO credential_references(attempt_id,provider_id,credential_version,data_epoch) VALUES(?,?,?,?)`, input.AttemptID, attempt.Provider.ProviderId, attempt.CredentialVersion, op.DataEpoch), gatewayruntime.ExecutionStorageError)
	try.Map(platform.Exec(tx.Context, tx.Tx, `INSERT INTO reservations(reservation_id,invocation_id,maximum_micro_usd,held_micro_usd,state,version,pricing_known,unknown_usage_count,attempt_id) VALUES(?,?,NULL,NULL,'held',1,0,0,?)`, reservationID, input.InvocationID, input.AttemptID), gatewayruntime.ExecutionStorageError)
	session, network := "", ""
	if record.Binding != nil {
		session, network = record.Binding.SessionBudgetScope, record.Binding.NetworkBudgetScope
	}
	try.Map(platform.Exec(tx.Context, tx.Tx, `INSERT INTO fee_commitments(reservation_id,attempt_id,site_id,data_epoch,cost_class,profile_id,root_operation_id,session_scope,network_scope,created_ns,state,pricing_known) VALUES(?,?,?,?,?,?,?,?,?,?,'held',0)`, reservationID, input.AttemptID, op.Actor.SiteID, op.DataEpoch, op.CostClass, record.Profile.ProfileId, op.RootOperationID, session, network, now.UnixNano()), gatewayruntime.ExecutionStorageError)
	attempt.Attempt.ReservationId = "reservation." + input.AttemptID
	try.Check(gatewayruntime.SaveAttemptRecord(tx, *attempt))
	record.Invocation.ReservationId = &attempt.Attempt.ReservationId
	record.Invocation.PriceSnapshotId = attempt.Price.PriceSnapshotId
	priceJSON, _ := platform.CanonicalJSON(attempt.Price)
	try.Map(platform.Exec(tx.Context, tx.Tx, `UPDATE invocations SET price_snapshot_json=? WHERE invocation_id=?`, priceJSON, input.InvocationID), gatewayruntime.ExecutionStorageError)
	record.Invocation.State = gen.InvocationState("reserved")
	record.Invocation.Attempts = append(record.Invocation.Attempts, attempt.Attempt)
	try.Check(gatewayruntime.SaveInvocationRecord(tx, record))
	try.Check(gatewayruntime.SaveExecutionReceipt(tx, op, "model-gateway.ReserveAttempt", input.IdempotencyKey, input, struct{}{}))
	try.Check(tx.Commit())
	return nil
}

type ReserveAttemptInput struct {
	InvocationID    string                        `json:"invocationId"`
	AttemptID       string                        `json:"attemptId"`
	IdempotencyKey  string                        `json:"idempotencyKey"`
	PreparedAttempt *gatewayruntime.AttemptRecord `json:"preparedAttempt"`
}

func checkQATokenLimit(tx *gatewayruntime.ExecutionTransaction, record gatewayruntime.InvocationRecord, additional int, now time.Time) (caught error) {
	defer try.Return(&caught)
	if record.Operation.CostClass != platform.CostClassQA {
		return nil
	}
	op := record.Operation
	var raw sql.NullString
	err := tx.Tx.QueryRowContext(tx.Context, `SELECT qa_token_limit_json FROM fee_budget_policy WHERE singleton=1 AND site_id=? AND data_epoch=?`, op.Actor.SiteID, op.DataEpoch).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !raw.Valid) {
		return nil
	}
	if err != nil {
		return platform.NormalizeIOError(err, platform.CodeDependencyUnavailable, true, "读取访客 Token 策略失败")
	}
	var policy gen.QaTokenLimit
	try.RejectIf(json.Unmarshal([]byte(raw.String), &policy) != nil || !ValidQATokenLimit(&policy), platform.CodeIntegrityError, false, "访客 Token 策略不可读")
	if !policy.Enabled {
		return nil
	}
	seconds := int64(*policy.WindowSeconds)
	windowStart := now.Unix() / seconds * seconds
	var visitor, network, site int64
	try.Map(tx.Tx.QueryRowContext(tx.Context, `WITH current_usage AS (
		SELECT f.session_scope,f.network_scope,
			COALESCE(json_extract(u.usage_json,'$.inputTokens')+json_extract(u.usage_json,'$.outputTokens'),a.input_token_budget+a.output_token_budget) AS tokens
		FROM fee_commitments f JOIN invocation_attempts a ON a.attempt_id=f.attempt_id
		LEFT JOIN invocation_usage u ON u.attempt_id=a.attempt_id AND u.usage_hash=a.usage_hash AND u.conflict_hash IS NULL
		WHERE f.site_id=? AND f.data_epoch=? AND f.cost_class='qa' AND f.state IN ('held','settled') AND f.created_ns>=?
	)
	SELECT COALESCE(SUM(CASE WHEN session_scope=? THEN tokens ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN network_scope=? THEN tokens ELSE 0 END),0),COALESCE(SUM(tokens),0) FROM current_usage`,
		op.Actor.SiteID, op.DataEpoch, time.Unix(windowStart, 0).UnixNano(), record.Binding.SessionBudgetScope, record.Binding.NetworkBudgetScope).Scan(&visitor, &network, &site), gatewayruntime.ExecutionStorageError)
	if exceedsTokenLimit(policy.VisitorTokens, visitor, additional) || exceedsTokenLimit(policy.NetworkTokens, network, additional) || exceedsTokenLimit(policy.SiteTokens, site, additional) {
		return platform.NewError(platform.CodeRateLimited, false, "%s", *policy.LimitMessage)
	}
	return nil
}

func exceedsTokenLimit(limit *int, used int64, additional int) bool {
	return limit != nil && int64(additional) > int64(*limit)-used
}

func ValidQATokenLimit(policy *gen.QaTokenLimit) bool {
	return policy == nil || !policy.Enabled || (policy.WindowSeconds != nil && *policy.WindowSeconds > 0 && policy.LimitMessage != nil && strings.TrimSpace(*policy.LimitMessage) != "" &&
		(policy.VisitorTokens != nil || policy.NetworkTokens != nil || policy.SiteTokens != nil))
}
