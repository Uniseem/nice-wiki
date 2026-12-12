package billing

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/model-gateway/internal/gen"
	gatewayruntime "nice-wiki/modules/model-gateway/internal/runtime"
)

type SettleInvocationInput struct {
	InvocationID   string `json:"invocationId"`
	AttemptID      string `json:"attemptId"`
	UsageHash      string `json:"usageHash"`
	IdempotencyKey string `json:"idempotencyKey"`
}
type SettleInvocationResult struct {
	Entry       LedgerEntry `json:"entry"`
	Reservation Reservation `json:"reservation"`
}
type LedgerEntry struct {
	EntryId           string            `json:"entryId"`
	InvocationId      string            `json:"invocationId"`
	ProviderRequestId string            `json:"providerRequestId"`
	ActualCost        *gen.Money        `json:"actualCost,omitempty"`
	InputTokens       int               `json:"inputTokens"`
	OutputTokens      int               `json:"outputTokens"`
	Status            string            `json:"status"`
	CreatedAt         time.Time         `json:"createdAt"`
	AttemptId         string            `json:"attemptId"`
	PricingKnown      bool              `json:"pricingKnown"`
	PriceSnapshot     gen.PriceSnapshot `json:"priceSnapshot"`
}

func SettleInvocation(ctx context.Context, op OperationContext, input SettleInvocationInput) (result SettleInvocationResult, caught error) {
	defer try.Return(&caught)
	tx := try.Value(gatewayruntime.BeginFinalization(ctx, op))
	defer tx.Close()

	replay, err := gatewayruntime.ReplayExecutionReceipt(tx, op, "model-gateway.SettleInvocation", input.IdempotencyKey, input, &result)
	if err != nil || replay {
		return result, err
	}
	record := try.Value(gatewayruntime.ReadInvocationRecord(tx, op, input.InvocationID))
	attempt := try.Value(gatewayruntime.ReadAttemptRecord(tx, input.AttemptID))
	try.RejectIf(attempt.Attempt.InvocationId != input.InvocationID, platform.CodeForbidden, false, "结算尝试不属于本调用")
	usage := try.Value(ReadUsage(tx, attempt, input.UsageHash))
	reservation := try.Value(ReadReservation(tx, attempt.Attempt.ReservationId))
	try.RejectIf(reservation.State != "held", platform.CodeConflict, false, "此尝试已经结算或凭明确证明释放")
	actual := usage.ReportedCost
	if actual == nil && usage.PricingComplete {
		actual, err = ComputeUsageCost(attempt.Price, usage.InputTokens, usage.OutputTokens)
		try.Check(err)
	}
	entry := LedgerEntry{EntryId: "ledger." + input.AttemptID, InvocationId: input.InvocationID, AttemptId: input.AttemptID, ProviderRequestId: usage.ProviderRequestID, InputTokens: usage.InputTokens, OutputTokens: usage.OutputTokens, PriceSnapshot: attempt.Price, ActualCost: actual, PricingKnown: actual != nil, Status: "settled", CreatedAt: time.Now().UTC()}
	if actual == nil {
		entry.Status = "price_unknown"
	}
	try.Check(InsertLedgerEntry(tx, entry, usage.UsageHash, attempt.Price, ""))
	var zero, amount any
	unknown := 0
	if reservation.PricingKnown {
		zero = 0
	}
	if actual != nil {
		amount = actual.Micros
	}
	if !attempt.Price.PricingKnown {
		unknown = 1
	}
	try.Map(platform.Exec(tx.Context, tx.Tx, `UPDATE reservations SET state='settled',held_micro_usd=?,version=version+1,unknown_usage_count=unknown_usage_count+? WHERE reservation_id=?`, zero, unknown, reservation.ReservationId), gatewayruntime.ExecutionStorageError)
	// 已知价预留即使供应方最终金额未知也仍保持其原pricingKnown结构，held归零；账单未知单独记录。
	if reservation.PricingKnown {
		try.Map(platform.Exec(tx.Context, tx.Tx, `UPDATE reservations SET held_micro_usd=0 WHERE reservation_id=?`, reservation.ReservationId), gatewayruntime.ExecutionStorageError)
	}
	try.Map(platform.Exec(tx.Context, tx.Tx, `UPDATE fee_commitments SET state='settled',amount_micro_usd=?,pricing_known=? WHERE reservation_id=?`, amount, actual != nil, reservation.ReservationId), gatewayruntime.ExecutionStorageError)
	if actual != nil && attempt.Attempt.State == "charge_unknown" {
		state := "dispatching"
		if record.Invocation.State == "succeeded" {
			state = "succeeded"
		} else if record.Invocation.State == "cancelled" || record.Invocation.State == "failed" {
			state = "failed"
		}
		attempt.Attempt.State = gen.AttemptState(state)
		try.Check(gatewayruntime.SaveAttemptRecord(tx, attempt))
		for i := range record.Invocation.Attempts {
			if record.Invocation.Attempts[i].AttemptId == input.AttemptID {
				record.Invocation.Attempts[i] = attempt.Attempt
			}
		}
		try.Check(gatewayruntime.SaveInvocationRecord(tx, record))
	}
	result.Entry = entry
	result.Reservation, err = ReadReservation(tx, reservation.ReservationId)
	try.Check(err)
	try.Check(gatewayruntime.ReleaseResolvedReferences(tx, record))
	try.Check(gatewayruntime.SaveExecutionReceipt(tx, op, "model-gateway.SettleInvocation", input.IdempotencyKey, input, result))
	if err := tx.Commit(); err != nil {
		return SettleInvocationResult{}, err
	}
	return result, nil
}
func InsertLedgerEntry(tx *gatewayruntime.ExecutionTransaction, entry LedgerEntry, hash string, price gen.PriceSnapshot, supersedes string) error {
	var amount, previous any
	if entry.ActualCost != nil {
		amount = entry.ActualCost.Micros
	}
	if supersedes != "" {
		previous = supersedes
	}
	raw, _ := platform.CanonicalJSON(price)
	err := platform.Exec(tx.Context, tx.Tx, `INSERT INTO ledger_entries(entry_id,invocation_id,provider_request_id,actual_micro_usd,input_tokens,output_tokens,status,created_at,attempt_id,pricing_known,usage_hash,supersedes_entry_id,price_snapshot_json) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`, entry.EntryId, entry.InvocationId, entry.ProviderRequestId, amount, entry.InputTokens, entry.OutputTokens, entry.Status, entry.CreatedAt.UTC().Format(time.RFC3339Nano), entry.AttemptId, entry.PricingKnown, hash, previous, raw)
	return gatewayruntime.ExecutionStorageError(err)
}

type RecordUsageInput struct {
	InvocationID      string     `json:"invocationId"`
	AttemptID         string     `json:"attemptId"`
	ProviderRequestID string     `json:"providerRequestId"`
	InputTokens       int        `json:"inputTokens"`
	OutputTokens      int        `json:"outputTokens"`
	ReportedCost      *gen.Money `json:"reportedCost,omitempty"`
	UsageHash         string     `json:"usageHash"`
	PricingComplete   bool       `json:"pricingComplete"`
}
type RecordUsageResult struct {
	Accepted  bool `json:"accepted"`
	Duplicate bool `json:"duplicate"`
}

// UsageDigest 明确用量证据摘要，仅含真实供应方收费ID/token/金额，不含正文或密钥。
func UsageDigest(input RecordUsageInput) string {
	raw, _ := platform.CanonicalJSON(struct {
		RequestID       string     `json:"providerRequestId"`
		InputTokens     int        `json:"inputTokens"`
		OutputTokens    int        `json:"outputTokens"`
		Cost            *gen.Money `json:"reportedCost,omitempty"`
		PricingComplete bool       `json:"pricingComplete"`
	}{input.ProviderRequestID, input.InputTokens, input.OutputTokens, input.ReportedCost, input.PricingComplete})
	return platform.HashBytes(raw)
}
func RecordUsage(ctx context.Context, op OperationContext, input RecordUsageInput) (_ RecordUsageResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(input.UsageHash != UsageDigest(input), platform.CodeIntegrityError, false, "供应方用量摘要与脱敏证据不一致")
	tx := try.Value(gatewayruntime.BeginFinalization(ctx, op))
	defer tx.Close()
	record := try.Value(gatewayruntime.ReadInvocationRecord(tx, op, input.InvocationID))
	attempt := try.Value(gatewayruntime.ReadAttemptRecord(tx, input.AttemptID))
	try.RejectIf(attempt.Attempt.InvocationId != record.Invocation.InvocationId || attempt.DispatchedNS == 0, platform.CodeForbidden, false, "未派发尝试不能接受供应方用量")
	var previousHash, previousAttempt string
	var previous []byte
	err := tx.Tx.QueryRowContext(tx.Context, `SELECT usage_hash,attempt_id,usage_json FROM invocation_usage WHERE provider_id=? AND provider_request_id=?`, attempt.Provider.ProviderId, input.ProviderRequestID).Scan(&previousHash, &previousAttempt, &previous)
	if err == nil {
		if previousHash == input.UsageHash && previousAttempt == input.AttemptID {
			return RecordUsageResult{Accepted: true, Duplicate: true}, nil
		}
		try.Map(platform.Exec(tx.Context, tx.Tx, `UPDATE invocation_usage SET conflict_hash=? WHERE provider_id=? AND provider_request_id=?`, input.UsageHash, attempt.Provider.ProviderId, input.ProviderRequestID), gatewayruntime.ExecutionStorageError)
		try.Check(tx.Commit())
		return RecordUsageResult{}, platform.NewError(platform.CodeIntegrityError, false, "相同供应方收费ID存在冲突用量，需人工对账")
	}
	if err != sql.ErrNoRows {
		return RecordUsageResult{}, gatewayruntime.ExecutionStorageError(err)
	}
	try.RejectIf(attempt.Attempt.ProviderRequestId != nil && *attempt.Attempt.ProviderRequestId != input.ProviderRequestID, platform.CodeIntegrityError, false, "供应方收费ID与本次尝试不一致")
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
	try.Check(tx.Commit())
	return RecordUsageResult{Accepted: true}, nil
}
func ReadUsage(tx *gatewayruntime.ExecutionTransaction, attempt gatewayruntime.AttemptRecord, hash string) (_ RecordUsageInput, caught error) {
	defer try.Return(&caught)
	var raw []byte
	var conflict sql.NullString
	err := tx.Tx.QueryRowContext(tx.Context, `SELECT usage_json,conflict_hash FROM invocation_usage WHERE attempt_id=? AND usage_hash=?`, attempt.Attempt.AttemptId, hash).Scan(&raw, &conflict)
	try.RejectIf(err == sql.ErrNoRows, platform.CodeNotFound, false, "指定尝试的真实用量证据不存在")
	try.Map(err, gatewayruntime.ExecutionStorageError)
	var result RecordUsageInput
	if conflict.Valid || json.Unmarshal(raw, &result) != nil || result.UsageHash != UsageDigest(result) || result.AttemptID != attempt.Attempt.AttemptId {
		return result, platform.NewError(platform.CodeIntegrityError, false, "用量证据冲突或持久记录损坏")
	}
	return result, nil
}

type MarkUnknownChargeInput struct {
	InvocationID      string  `json:"invocationId"`
	AttemptID         string  `json:"attemptId,omitempty"`
	Reason            string  `json:"reason"`
	ProviderRequestID *string `json:"providerRequestId,omitempty"`
}
type MarkUnknownChargeResult struct {
	Invocation gen.Invocation `json:"invocation"`
}

func MarkUnknownCharge(ctx context.Context, op OperationContext, input MarkUnknownChargeInput) (_ MarkUnknownChargeResult, caught error) {
	defer try.Return(&caught)
	tx := try.Value(gatewayruntime.BeginFinalization(ctx, op))
	defer tx.Close()
	record := try.Value(gatewayruntime.ReadInvocationRecord(tx, op, input.InvocationID))
	id := input.AttemptID
	if id == "" {
		id = record.ActiveAttemptID
	}
	attempt := try.Value(gatewayruntime.ReadAttemptRecord(tx, id))
	try.RejectIf(attempt.Attempt.InvocationId != input.InvocationID || attempt.DispatchedNS == 0, platform.CodeConflict, false, "未派发尝试不能归为收费未知")
	reservation := try.Value(ReadReservation(tx, attempt.Attempt.ReservationId))
	try.RejectIf(reservation.State != "held", platform.CodeConflict, false, "已结算或明确释放的尝试不能重标未知")
	if input.ProviderRequestID != nil {
		try.RejectIf(attempt.Attempt.ProviderRequestId != nil && *attempt.Attempt.ProviderRequestId != *input.ProviderRequestID, platform.CodeIntegrityError, false, "未知费用证据更换了供应方收费ID")
		attempt.Attempt.ProviderRequestId = input.ProviderRequestID
	}
	attempt.Attempt.State = gen.AttemptState("charge_unknown")
	try.Check(gatewayruntime.SaveAttemptRecord(tx, attempt))
	for i := range record.Invocation.Attempts {
		if record.Invocation.Attempts[i].AttemptId == id {
			record.Invocation.Attempts[i] = attempt.Attempt
		}
	}
	if id == record.ActiveAttemptID && record.TerminalNS == 0 {
		record.Invocation.State = gen.InvocationState("charge_unknown")
	}
	try.Check(gatewayruntime.SaveInvocationRecord(tx, record))
	try.Check(tx.Commit())
	return MarkUnknownChargeResult{Invocation: record.Invocation}, nil
}
