package invocation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"strconv"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/model-gateway/internal/billing"
	"nice-wiki/modules/model-gateway/internal/catalog"
	"nice-wiki/modules/model-gateway/internal/concurrency"
	"nice-wiki/modules/model-gateway/internal/gen"
	"nice-wiki/modules/model-gateway/internal/provider"
	gatewayruntime "nice-wiki/modules/model-gateway/internal/runtime"
	"nice-wiki/modules/model-gateway/internal/stream"
	"nice-wiki/modules/model-gateway/internal/tokens"
)

type DispatchInvocationInput struct {
	InvocationID string `json:"invocationId"`
	LeaseID      string `json:"leaseId"`
}
type DispatchInvocationResult struct {
	Invocation  gen.Invocation           `json:"invocation"`
	Outcome     provider.ProviderOutcome `json:"-"`
	FailureCode string                   `json:"failureCode,omitempty"`
}

func DispatchInvocation(ctx context.Context, op OperationContext, input DispatchInvocationInput) (_ DispatchInvocationResult, caught error) {
	defer try.Return(&caught)
	record := try.Value(ReadExecutionRecord(ctx, op, input.InvocationID))
	attempt := try.Value(ReadExecutionAttempt(ctx, op, record.ActiveAttemptID))
	failure := func(cause error) (DispatchInvocationResult, error) {
		if os.Getenv("NW_DEBUG") != "" {
			fmt.Fprintf(os.Stderr, "派发失败 invocation=%s 原因=%v\n", input.InvocationID, cause)
		}
		return DispatchInvocationResult{Invocation: record.Invocation, Outcome: provider.ProviderOutcome{AcceptanceProof: "not_accepted", Code: ErrorCode(cause)}, FailureCode: ErrorCode(cause)}, nil
	}
	if record.LeaseID != input.LeaseID || record.LeaseUntilNS <= time.Now().UnixNano() || record.CancelRequested || attempt.DispatchedNS != 0 || attempt.Attempt.State != "reserved" {
		return failure(platform.NewError(platform.CodeStaleResult, false, "派发原租约或状态已变化"))
	}
	if err := gatewayruntime.CheckLanguageSuggestionApproval(ctx, op, record.Request); err != nil {
		return failure(err)
	}
	if err := ValidateInputModel(record.Request, attempt.Model, string(attempt.Provider.Adapter)); err != nil {
		return failure(err)
	}
	slotInput := concurrency.AcquireProviderSlotInput{ProviderID: attempt.Provider.ProviderId, InvocationID: input.InvocationID, LeaseSeconds: 30}
	wait, stopWaiting := context.WithDeadline(ctx, record.Invocation.Deadline)
	canWait := attempt.Provider.ConcurrencyLimit > 0 && (record.Probe != nil || record.Profile.Concurrency > 0)
	slot, err := waitProviderSlot(wait, op, slotInput, canWait)
	stopWaiting()
	if err != nil {
		return failure(err)
	}
	defer func() {
		_, _ = concurrency.ReleaseProviderSlot(ctx, op, concurrency.ReleaseProviderSlotInput{LeaseID: slot.LeaseID, InvocationID: input.InvocationID})
	}()
	if record.Request.ExpectedEmbeddingSpace != nil {
		space, err := catalog.ModelEmbeddingSpace(attempt.Model)
		if err != nil {
			return failure(err)
		}
		expected := record.Request.ExpectedEmbeddingSpace
		if expected.SpaceId != space.SpaceID || expected.Provider != space.Provider || expected.ModelVersion != space.ModelVersion || expected.Dimensions != space.Dimensions || expected.PreprocessingVersion != space.PreprocessingVersion {
			return failure(platform.NewError(platform.CodeStaleResult, false, "实际供应方发送前嵌入空间不匹配"))
		}
	}
	request, err := provider.BuildProviderRequest(ctx, op, provider.BuildProviderRequestInput{InvocationID: input.InvocationID, Attempt: attempt.Attempt.Ordinal})
	if err != nil {
		return failure(err)
	}
	tx, err := gatewayruntime.BeginExecution(ctx, op, true)
	if err != nil {
		return failure(err)
	}
	current, err := gatewayruntime.ReadInvocationRecord(tx, op, input.InvocationID)
	if err != nil {
		tx.Close()
		return DispatchInvocationResult{}, err
	}
	if current.LeaseID != input.LeaseID || current.LeaseUntilNS <= time.Now().UnixNano() || current.CancelRequested {
		tx.Close()
		return failure(platform.NewError(platform.CodeStaleResult, false, "供应方发送前租约已变化"))
	}
	active, err := gatewayruntime.ReadAttemptRecord(tx, current.ActiveAttemptID)
	if err != nil {
		tx.Close()
		return DispatchInvocationResult{}, err
	}
	if active.DispatchedNS != 0 || active.Attempt.AttemptId != attempt.Attempt.AttemptId {
		tx.Close()
		return DispatchInvocationResult{}, platform.NewError(platform.CodeConflict, false, "同尝试不能再次派发")
	}
	active.DispatchedNS = time.Now().UnixNano()
	active.Attempt.State = gen.AttemptState("dispatching")
	current.Invocation.State = gen.InvocationState("dispatching")
	for i := range current.Invocation.Attempts {
		if current.Invocation.Attempts[i].AttemptId == active.Attempt.AttemptId {
			current.Invocation.Attempts[i] = active.Attempt
		}
	}
	if err := gatewayruntime.SaveAttemptRecord(tx, active); err != nil {
		tx.Close()
		return DispatchInvocationResult{}, err
	}
	if err := gatewayruntime.SaveInvocationRecord(tx, current); err != nil {
		tx.Close()
		return DispatchInvocationResult{}, err
	}
	if err := tx.Commit(); err != nil {
		tx.Close()
		return DispatchInvocationResult{}, err
	}
	tx.Close()
	outcome, sendErr := provider.SendProviderRequest(ctx, request, attempt.Provider, string(record.Request.Capability), record.Request.CandidateIds, func(delta string) error {
		_, err := stream.AppendStreamEvent(ctx, op, stream.AppendStreamEventInput{InvocationID: input.InvocationID, LeaseID: input.LeaseID, Event: gatewayruntime.StreamEvent{Event: "delta", Delta: &delta}})
		return err
	})
	code := ""
	if sendErr != nil {
		code = ErrorCode(sendErr)
	}
	if code == "" && outcome.Output != nil && len(outcome.Output.ToolCalls) > 0 {
		allowed := map[string]bool{}
		if record.Request.Tools != nil {
			for _, tool := range *record.Request.Tools {
				allowed[tool.Name] = true
			}
		}
		for _, call := range outcome.Output.ToolCalls {
			if !allowed[call.Name] || (record.Request.ToolChoice != nil && *record.Request.ToolChoice == "none") {
				code = platform.CodeIntegrityError
			}
		}
	}
	if code == "" && record.Request.Capability == "embedding" {
		space, err := catalog.ModelEmbeddingSpace(attempt.Model)
		if err != nil {
			code = ErrorCode(err)
		} else if outcome.Output == nil || len(outcome.Output.Vectors) != len(record.Request.Texts) {
			code = platform.CodeIntegrityError
		} else {
			outcome.Output.EmbeddingSpace = &platform.EmbeddingSpace{SpaceID: space.SpaceID, Provider: space.Provider, ModelVersion: space.ModelVersion, Dimensions: int64(space.Dimensions), PreprocessingVersion: space.PreprocessingVersion}
			_, err = tokens.ValidateEmbeddingSpace(ctx, op, tokens.ValidateEmbeddingSpaceInput{Space: gen.EmbeddingSpace{SpaceId: space.SpaceID, Provider: space.Provider, ModelVersion: space.ModelVersion, Dimensions: space.Dimensions, PreprocessingVersion: space.PreprocessingVersion}, Vectors: outcome.Output.Vectors})
			if err != nil {
				code = ErrorCode(err)
			}
		}
	}
	if code != "" {
		outcome.Code = code
		if outcome.Completed && code == platform.CodeIntegrityError {
			outcome.Completed = false
			outcome.Output = nil
		}
	}
	final, err := gatewayruntime.BeginFinalization(ctx, op)
	try.Check(err)
	defer final.Close()
	current, err = gatewayruntime.ReadInvocationRecord(final, op, input.InvocationID)
	try.Check(err)
	if outcome.Output != nil {
		current.Output = outcome.Output
	}
	active, err = gatewayruntime.ReadAttemptRecord(final, attempt.Attempt.AttemptId)
	try.Check(err)
	if outcome.Completed && code == "" {
		try.RejectIf(current.Invocation.ResultAttemptId != nil && *current.Invocation.ResultAttemptId != active.Attempt.AttemptId, platform.CodeIntegrityError, false, "已有完整结果不能改写来源attempt")
		id := active.Attempt.AttemptId
		current.Invocation.ResultAttemptId = &id
	}
	if outcome.RequestID != "" {
		active.Attempt.ProviderRequestId = &outcome.RequestID
		if current.ActiveAttemptID == active.Attempt.AttemptId {
			current.Invocation.ProviderRequestId = &outcome.RequestID
		}
	}
	try.Check(gatewayruntime.SaveAttemptRecord(final, active))
	raw, _ := platform.CanonicalJSON(outcome)
	if _, err := final.Tx.ExecContext(final.Context, `INSERT INTO attempt_evidence(attempt_id,outcome_json,outcome_hash,recorded_ns) VALUES(?,?,?,?)`, active.Attempt.AttemptId, raw, platform.HashBytes(raw), time.Now().UnixNano()); err != nil {
		return DispatchInvocationResult{}, gatewayruntime.ExecutionStorageError(err)
	}
	try.Check(gatewayruntime.SaveInvocationRecord(final, current))
	try.Check(final.Commit())
	return DispatchInvocationResult{Invocation: current.Invocation, Outcome: outcome, FailureCode: code}, nil
}

func waitProviderSlot(ctx context.Context, op OperationContext, input concurrency.AcquireProviderSlotInput, canWait bool) (concurrency.AcquireProviderSlotResult, error) {
	for {
		slot, err := concurrency.AcquireProviderSlot(ctx, op, input)
		var problem *platform.Error
		if !canWait || !errors.As(err, &problem) || problem.Code != platform.CodeRateLimited {
			return slot, err
		}
		timer := time.NewTimer(time.Duration(200+rand.IntN(300)) * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return slot, platform.NormalizeIOError(ctx.Err(), platform.CodeDeadlineExceeded, false, "等待模型并发槽位超时")
		case <-timer.C:
		}
	}
}
func ReadAttemptEvidence(tx *gatewayruntime.ExecutionTransaction, id string) (provider.ProviderOutcome, error) {
	var raw []byte
	var hash string
	var result provider.ProviderOutcome
	if err := tx.Tx.QueryRowContext(tx.Context, `SELECT outcome_json,outcome_hash FROM attempt_evidence WHERE attempt_id=?`, id).Scan(&raw, &hash); err == sql.ErrNoRows {
		return result, platform.NewError(platform.CodeNotFound, false, "原派发尚无完整持久响应证据")
	} else if err != nil {
		return result, gatewayruntime.ExecutionStorageError(err)
	}
	if platform.HashBytes(raw) != hash || json.Unmarshal(raw, &result) != nil {
		return result, platform.NewError(platform.CodeIntegrityError, false, "供应方脱敏证据损坏")
	}
	canonical, err := platform.CanonicalJSON(result)
	if err != nil || platform.HashBytes(canonical) != hash {
		return result, platform.NewError(platform.CodeIntegrityError, false, "供应方证据含未知或不完整字段，不能损失信息读取")
	}
	return result, nil
}

type ExecuteInvocationInput struct {
	InvocationID string `json:"invocationId"`
}
type ExecuteInvocationResult struct {
	State string `json:"state"`
}

func InvocationResultState(state string) string {
	switch state {
	case "succeeded":
		return "completed"
	case "cancelled":
		return "cancelled"
	case "charge_unknown":
		return "charge_unknown"
	default:
		return "failed"
	}
}

func ExecuteInvocation(ctx context.Context, op OperationContext, input ExecuteInvocationInput) (_ ExecuteInvocationResult, caught error) {
	defer try.Return(&caught)
	record, claimed := try.Pair(ClaimInvocationLease(ctx, op, input.InvocationID))
	if !claimed {
		return ExecuteInvocationResult{State: InvocationResultState(string(record.Invocation.State))}, nil
	}
	work, cancel := context.WithCancel(ctx)
	defer cancel()
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-work.Done():
				return
			case <-ticker.C:
				if err := RenewInvocationLease(work, op, input.InvocationID, record.LeaseID); err != nil {
					cancel()
					return
				}
			}
		}
	}()
	defer func() { close(stop); <-stopped }()
	for {
		current, err := ReadExecutionRecord(work, op, input.InvocationID)
		if err != nil {
			_ = FinishInterruptedInvocation(ctx, op, input.InvocationID, "failed", ErrorCode(err))
			return ExecuteInvocationResult{}, err
		}
		record = current
		if record.CancelRequested || work.Err() != nil {
			state, err := FinishCancelledInvocation(ctx, op, record)
			return ExecuteInvocationResult{State: state}, err
		}
		if record.ActiveAttemptID == "" {
			prepared, err := PrepareInvocationAttempt(work, op, record, 0, "initial")
			if err != nil {
				debugErr(err)
				_ = FinishInvocation(ctx, op, input.InvocationID, "failed", ErrorCode(err))
				return ExecuteInvocationResult{}, err
			}
			maximum, err := billing.ComputeUsageCost(prepared.Price, prepared.InputTokenBudget, prepared.OutputTokenBudget)
			if err != nil {
				debugErr(err)
				_ = FinishInvocation(ctx, op, input.InvocationID, "failed", ErrorCode(err))
				return ExecuteInvocationResult{}, err
			}
			_, err = billing.ReserveCost(work, op, billing.ReserveCostInput{InvocationID: input.InvocationID, AttemptID: prepared.Attempt.AttemptId, MaximumCost: maximum, PricingKnown: maximum != nil, IdempotencyKey: "reserve." + prepared.Attempt.AttemptId, PreparedAttempt: &prepared})
			if err != nil {
				debugErr(err)
				_ = finishInvocationAfterError(ctx, op, input.InvocationID, "failed", err)
				return ExecuteInvocationResult{}, err
			}
		}
		dispatched, err := DispatchInvocation(work, op, DispatchInvocationInput{InvocationID: input.InvocationID, LeaseID: record.LeaseID})
		if err != nil {
			_ = FinishInterruptedInvocation(ctx, op, input.InvocationID, "failed", ErrorCode(err))
			return ExecuteInvocationResult{}, err
		}
		outcome := dispatched.Outcome
		finalRead, cancelRead := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		record, err = ReadExecutionRecord(finalRead, op, input.InvocationID)
		if err != nil {
			cancelRead()
			return ExecuteInvocationResult{}, err
		}
		attempt, err := ReadExecutionAttempt(finalRead, op, record.ActiveAttemptID)
		cancelRead()
		try.Check(err)
		usageRecorded := false
		if outcome.InputTokens != nil && outcome.OutputTokens != nil && outcome.RequestID != "" {
			usage := billing.RecordUsageInput{InvocationID: input.InvocationID, AttemptID: attempt.Attempt.AttemptId, ProviderRequestID: outcome.RequestID, InputTokens: *outcome.InputTokens, OutputTokens: *outcome.OutputTokens, ReportedCost: outcome.ReportedCost, PricingComplete: outcome.PricingComplete}
			usage.UsageHash = billing.UsageDigest(usage)
			if _, err := billing.RecordUsage(ctx, op, usage); err == nil {
				if _, err = billing.SettleInvocation(ctx, op, billing.SettleInvocationInput{InvocationID: input.InvocationID, AttemptID: attempt.Attempt.AttemptId, UsageHash: usage.UsageHash, IdempotencyKey: "settle." + attempt.Attempt.AttemptId}); err == nil {
					usageRecorded = true
				}
			}
		}
		if !usageRecorded && outcome.AcceptanceProof != "not_accepted" {
			_, err = billing.MarkUnknownCharge(ctx, op, billing.MarkUnknownChargeInput{InvocationID: input.InvocationID, AttemptID: attempt.Attempt.AttemptId, Reason: "usage_missing", ProviderRequestID: Nonempty(outcome.RequestID)})
			try.Check(err)
		}
		if dispatched.FailureCode == "" && outcome.Completed {
			// 结果与费用分离：完整结果交付，缺账单的attempt仍unknown+held，不自动重算。
			try.Check(FinishInvocation(ctx, op, input.InvocationID, "succeeded", ""))
			return ExecuteInvocationResult{State: "completed"}, nil
		}
		if outcome.AcceptanceProof == "not_accepted" {
			try.Check(ReleaseUnacceptedAttempt(ctx, op, input.InvocationID, attempt.Attempt.AttemptId))
		}
		providerCode := dispatched.FailureCode
		if usageRecorded && (providerCode == platform.CodeIntegrityError || providerCode == platform.CodeUnsupportedSchema) {
			providerCode = "invalid_structured_output"
		}
		classification, _ := provider.ClassifyFailure(ctx, op, provider.ClassifyFailureInput{HTTPStatus: outcome.HTTPStatus, ProviderCode: providerCode, ResponseStarted: outcome.OutputStarted, AcceptanceProof: outcome.AcceptanceProof, UsageRecorded: usageRecorded})
		var fixed gatewayruntime.FixedRoute
		try.RejectIf(json.Unmarshal(record.Route, &fixed) != nil, platform.CodeIntegrityError, false, "固定备用路线损坏")
		index := -1
		for i, candidate := range fixed.Candidates {
			if candidate.Model.ModelId == attempt.Model.ModelId {
				index = i
				break
			}
		}
		try.RejectIf(index < 0, platform.CodeIntegrityError, false, "已派发尝试不属于不可变路线")
		if work.Err() != nil || record.CancelRequested {
			state, err := FinishCancelledInvocation(ctx, op, record)
			return ExecuteInvocationResult{State: state}, err
		}
		if record.Probe != nil || outcome.OutputStarted || work.Err() != nil || record.CancelRequested || outcome.Completed || classification.Classification == "terminal" {
			state := "failed"
			if !usageRecorded && outcome.AcceptanceProof != "not_accepted" {
				state = "charge_unknown"
			}
			err := FinishInvocation(ctx, op, input.InvocationID, state, dispatched.FailureCode)
			return ExecuteInvocationResult{State: InvocationResultState(state)}, err
		}
		reason := "fallback"
		next := index + 1
		if classification.Classification == "retry_same" {
			used := false
			for _, old := range record.Invocation.Attempts {
				if old.ModelId == attempt.Model.ModelId && old.RetryReason == "structured_retry" {
					used = true
				}
			}
			if !used {
				reason = "structured_retry"
				next = index
			}
		}
		if next < 0 || next >= len(fixed.Candidates) {
			state := "failed"
			if !usageRecorded && outcome.AcceptanceProof != "not_accepted" {
				state = "charge_unknown"
			}
			err := FinishInvocation(ctx, op, input.InvocationID, state, dispatched.FailureCode)
			return ExecuteInvocationResult{State: InvocationResultState(state)}, err
		}
		_, err = CreateFallbackAttempt(work, op, CreateFallbackAttemptInput{InvocationID: input.InvocationID, PreviousAttemptID: attempt.Attempt.AttemptId, NextModelID: fixed.Candidates[next].Model.ModelId, Reason: reason, IdempotencyKey: "fallback." + attempt.Attempt.AttemptId + ":" + reason})
		if err != nil {
			state := "failed"
			if !usageRecorded && outcome.AcceptanceProof != "not_accepted" {
				state = "charge_unknown"
			}
			_ = finishInvocationAfterError(ctx, op, input.InvocationID, state, err)
			return ExecuteInvocationResult{}, err
		}
	}
}
func ReadExecutionRecord(ctx context.Context, op OperationContext, id string) (gatewayruntime.InvocationRecord, error) {
	tx, err := gatewayruntime.BeginExecution(ctx, op, false)
	if err != nil {
		return gatewayruntime.InvocationRecord{}, err
	}
	defer tx.Close()
	return gatewayruntime.ReadInvocationRecord(tx, op, id)
}
func ReadExecutionAttempt(ctx context.Context, op OperationContext, id string) (gatewayruntime.AttemptRecord, error) {
	tx, err := gatewayruntime.BeginExecution(ctx, op, false)
	if err != nil {
		return gatewayruntime.AttemptRecord{}, err
	}
	defer tx.Close()
	return gatewayruntime.ReadAttemptRecord(tx, id)
}
func ClaimInvocationLease(ctx context.Context, op OperationContext, id string) (gatewayruntime.InvocationRecord, bool, error) {
	tx, err := gatewayruntime.BeginExecution(ctx, op, true)
	if err != nil {
		return gatewayruntime.InvocationRecord{}, false, err
	}
	defer tx.Close()
	record, err := gatewayruntime.ReadInvocationRecord(tx, op, id)
	if err != nil {
		return record, false, err
	}
	if record.Invocation.State == "succeeded" || record.Invocation.State == "failed" || record.Invocation.State == "cancelled" || record.Invocation.State == "charge_unknown" || record.Invocation.State == "reconciled" {
		return record, false, nil
	}
	now := time.Now()
	if record.LeaseID != "" && record.LeaseUntilNS > now.UnixNano() {
		return record, false, platform.NewError(platform.CodeConflict, false, "原模型调用仍由有效执行租约持有")
	}
	record.LeaseID = platform.NewIdentifier()
	until := min(now.Add(30*time.Second).UnixNano(), record.Invocation.Deadline.UnixNano())
	record.LeaseUntilNS = until
	if record.ActiveAttemptID != "" {
		attempt, err := gatewayruntime.ReadAttemptRecord(tx, record.ActiveAttemptID)
		if err != nil {
			return record, false, err
		}
		if attempt.DispatchedNS > 0 {
			return record, false, platform.NewError(platform.CodeConflict, false, "已派发租约只能收敛未知，不能重新消费")
		}
		attempt.LeaseID = record.LeaseID
		attempt.LeaseUntilNS = until
		if err := gatewayruntime.SaveAttemptRecord(tx, attempt); err != nil {
			return record, false, err
		}
	}
	if err := gatewayruntime.SaveInvocationRecord(tx, record); err != nil {
		return record, false, err
	}
	if err := tx.Commit(); err != nil {
		return record, false, err
	}
	return record, true, nil
}
func RenewInvocationLease(ctx context.Context, op OperationContext, id, leaseID string) (caught error) {
	defer try.Return(&caught)
	tx := try.Value(gatewayruntime.BeginExecution(ctx, op, true))
	defer tx.Close()
	record := try.Value(gatewayruntime.ReadInvocationRecord(tx, op, id))
	now := time.Now()
	try.RejectIf(record.LeaseID != leaseID || record.LeaseUntilNS <= now.UnixNano() || record.CancelRequested, platform.CodeStaleResult, false, "模型执行租约或取消状态已变化")
	until := min(now.Add(30*time.Second).UnixNano(), record.Invocation.Deadline.UnixNano())
	record.LeaseUntilNS = until
	if record.ActiveAttemptID != "" {
		attempt := try.Value(gatewayruntime.ReadAttemptRecord(tx, record.ActiveAttemptID))
		attempt.LeaseID = leaseID
		attempt.LeaseUntilNS = until
		try.Check(gatewayruntime.SaveAttemptRecord(tx, attempt))
	}
	if _, err := tx.Tx.ExecContext(tx.Context, `UPDATE provider_slots SET expires_ns=? WHERE invocation_id=? AND data_epoch=?`, until, id, op.DataEpoch); err != nil {
		return gatewayruntime.ExecutionStorageError(err)
	}
	try.Check(gatewayruntime.SaveInvocationRecord(tx, record))
	return tx.Commit()
}
func PrepareInvocationAttempt(ctx context.Context, op OperationContext, record gatewayruntime.InvocationRecord, index int, reason string) (_ gatewayruntime.AttemptRecord, caught error) {
	defer try.Return(&caught)
	try.Check(gatewayruntime.CheckLanguageSuggestionApproval(ctx, op, record.Request))
	var route gatewayruntime.FixedRoute
	try.RejectIf(json.Unmarshal(record.Route, &route) != nil || index < 0 || index >= len(route.Candidates), platform.CodeIntegrityError, false, "固定尝试路线不可读")
	candidate := route.Candidates[index]
	try.Check(ValidateInputModel(record.Request, candidate.Model, string(candidate.Provider.Adapter)))
	if record.Request.ExpectedEmbeddingSpace != nil {
		space := try.Value(catalog.ModelEmbeddingSpace(candidate.Model))
		expected := record.Request.ExpectedEmbeddingSpace
		try.RejectIf(expected.SpaceId != space.SpaceID || expected.Provider != space.Provider || expected.ModelVersion != space.ModelVersion || expected.Dimensions != space.Dimensions || expected.PreprocessingVersion != space.PreprocessingVersion, platform.CodeStaleResult, false, "备用预留前固定嵌入空间不匹配")
	}
	inputBudget := 0
	if record.Request.Capability == "vision" {
		inputBudget = candidate.Model.MaxInputTokens
		try.RejectIf(inputBudget < 1, platform.CodeDependencyUnavailable, false, "视觉模型须声明完整输入窗口作保守费用上界")
	} else {
		texts := append([]string{}, record.Request.Texts...)
		if record.Request.Query != nil {
			texts = append(texts, *record.Request.Query)
		}
		if record.Request.Decision != nil {
			raw, _ := json.Marshal(record.Request.Decision)
			texts = append(texts, string(raw))
		}
		estimated := try.Value(tokens.EstimateTokens(ctx, op, tokens.EstimateTokensInput{ModelId: candidate.Model.ModelId, Texts: texts, Messages: record.Request.Messages, Tools: record.Request.Tools}))
		inputBudget = estimated.InputTokens
		if candidate.Model.MaxInputTokens > 0 && inputBudget > candidate.Model.MaxInputTokens {
			try.RejectIf(record.Request.TaskId != "qa.answer", platform.CodeBudgetExceeded, false, "输入保守预算超过固定模型窗口")
			// 原生 Agent 用实际用量管理默认窗口。UTF8 费用上界不能提前缩小它的可用上下文；
			// 预留仍以模型物理输入上限为界，真实请求保持完整并由供应方校验。
			inputBudget = candidate.Model.MaxInputTokens
		}
	}
	ordinal := len(record.Invocation.Attempts) + 1
	id := "attempt." + platform.HashBytes([]byte(record.Invocation.InvocationId+":"+candidate.Model.ModelId+":"+reason+":"+strconv.Itoa(ordinal)))
	hash := try.Value(gatewayruntime.ModelSnapshotHash(candidate.Model))
	attempt := gen.Attempt{ModelSnapshotHash: &hash, AttemptId: id, InvocationId: record.Invocation.InvocationId, Ordinal: ordinal, ModelId: candidate.Model.ModelId, State: gen.AttemptState("reserved"), ReservationId: "reservation." + id, RetryReason: gen.AttemptRetryReason(reason)}
	return gatewayruntime.AttemptRecord{Attempt: attempt, Model: candidate.Model, Provider: candidate.Provider, CredentialVersion: candidate.CredentialVersion, Price: candidate.Price, LeaseID: record.LeaseID, LeaseUntilNS: record.LeaseUntilNS, InputTokenBudget: inputBudget, OutputTokenBudget: min(record.Request.MaximumOutputTokens, candidate.Model.MaxOutputTokens)}, nil
}
func ErrorCode(err error) string {
	var problem *platform.Error
	if errors.As(err, &problem) {
		return problem.Code
	}
	return platform.CodeInternal
}
func Nonempty(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

type CreateFallbackAttemptInput struct {
	InvocationID      string `json:"invocationId"`
	PreviousAttemptID string `json:"previousAttemptId"`
	NextModelID       string `json:"nextModelId"`
	Reason            string `json:"reason"`
	IdempotencyKey    string `json:"idempotencyKey"`
}
type CreateFallbackAttemptResult struct {
	Attempt gen.Attempt `json:"attempt"`
}

func CreateFallbackAttempt(ctx context.Context, op OperationContext, input CreateFallbackAttemptInput) (_ CreateFallbackAttemptResult, caught error) {
	defer try.Return(&caught)
	record := try.Value(ReadExecutionRecord(ctx, op, input.InvocationID))
	try.RejectIf(record.Probe != nil, platform.CodeForbidden, false, "后台探测不能自动新增收费尝试")
	try.RejectIf(record.CancelRequested, platform.CodeCancelled, false, "已取消调用不能新增付费尝试")
	if record.ActiveAttemptID != input.PreviousAttemptID {
		if len(record.Invocation.Attempts) > 0 {
			last := record.Invocation.Attempts[len(record.Invocation.Attempts)-1]
			if last.ModelId == input.NextModelID && string(last.RetryReason) == input.Reason {
				return CreateFallbackAttemptResult{Attempt: last}, nil
			}
		}
		return CreateFallbackAttemptResult{}, platform.NewError(platform.CodeConflict, false, "备用尝试的前驱已经变化")
	}
	previous := try.Value(ReadExecutionAttempt(ctx, op, input.PreviousAttemptID))
	var route gatewayruntime.FixedRoute
	try.RejectIf(json.Unmarshal(record.Route, &route) != nil, platform.CodeIntegrityError, false, "备用路线损坏")
	oldIndex, nextIndex := -1, -1
	for i, candidate := range route.Candidates {
		if candidate.Model.ModelId == previous.Model.ModelId {
			oldIndex = i
		}
		if candidate.Model.ModelId == input.NextModelID {
			nextIndex = i
		}
	}
	if input.Reason == "structured_retry" {
		try.RejectIf(oldIndex != nextIndex, platform.CodeForbidden, false, "格式重试不能暗换模型")
		for _, attempt := range record.Invocation.Attempts {
			try.RejectIf(attempt.ModelId == input.NextModelID && attempt.RetryReason == "structured_retry", platform.CodeBudgetExceeded, false, "同模型最多一次独立格式重试")
		}
	} else {
		try.RejectIf(input.Reason != "fallback" || nextIndex != oldIndex+1, platform.CodeForbidden, false, "备用模型必须是固定路线的直接后继")
		for _, attempt := range record.Invocation.Attempts {
			try.RejectIf(attempt.ModelId == input.NextModelID, platform.CodeBudgetExceeded, false, "同备用模型不得再次付费尝试")
		}
	}
	try.RejectIf(nextIndex < 0 || len(record.Invocation.Attempts) >= len(route.Candidates)+1, platform.CodeBudgetExceeded, false, "固定路线已耗尽")
	prepared := try.Value(PrepareInvocationAttempt(ctx, op, record, nextIndex, input.Reason))
	maximum := try.Value(billing.ComputeUsageCost(prepared.Price, prepared.InputTokenBudget, prepared.OutputTokenBudget))
	if _, err := billing.ReserveCost(ctx, op, billing.ReserveCostInput{InvocationID: input.InvocationID, AttemptID: prepared.Attempt.AttemptId, MaximumCost: maximum, PricingKnown: maximum != nil, IdempotencyKey: "reserve." + prepared.Attempt.AttemptId, PreparedAttempt: &prepared}); err != nil {
		return CreateFallbackAttemptResult{}, err
	}
	return CreateFallbackAttemptResult{Attempt: prepared.Attempt}, nil
}
