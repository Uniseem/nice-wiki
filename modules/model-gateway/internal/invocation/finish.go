package invocation

import (
	"context"
	"errors"
	"fmt"
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/model-gateway/internal/billing"
	"nice-wiki/modules/model-gateway/internal/gen"
	gatewayruntime "nice-wiki/modules/model-gateway/internal/runtime"
	"os"
	"runtime/debug"
	"time"
)

// ReleaseUnacceptedAttempt只凭未派发或持久明确未接收证明释放，不凭超时推零。
func ReleaseUnacceptedAttempt(ctx context.Context, op OperationContext, invocationID, attemptID string) (caught error) {
	defer try.Return(&caught)
	tx := try.Value(gatewayruntime.BeginFinalization(ctx, op))
	defer tx.Close()
	record := try.Value(gatewayruntime.ReadInvocationRecord(tx, op, invocationID))
	attempt := try.Value(gatewayruntime.ReadAttemptRecord(tx, attemptID))
	try.RejectIf(attempt.Attempt.InvocationId != invocationID, platform.CodeForbidden, false, "未收费证明不属于本调用")
	if attempt.DispatchedNS > 0 {
		evidence := try.Value(ReadAttemptEvidence(tx, attemptID))
		try.RejectIf(evidence.AcceptanceProof != "not_accepted", platform.CodeConflict, false, "供应方接收未知不能释放held")
	}
	reservation := try.Value(billing.ReadReservation(tx, attempt.Attempt.ReservationId))
	if reservation.State != "held" {
		return nil
	}
	var zero any
	if reservation.PricingKnown {
		zero = 0
	}
	if _, err := tx.Tx.ExecContext(tx.Context, `UPDATE reservations SET state='released',held_micro_usd=?,version=version+1 WHERE reservation_id=?`, zero, reservation.ReservationId); err != nil {
		return gatewayruntime.ExecutionStorageError(err)
	}
	if _, err := tx.Tx.ExecContext(tx.Context, `UPDATE fee_commitments SET state='released',amount_micro_usd=0,pricing_known=1 WHERE reservation_id=?`, reservation.ReservationId); err != nil {
		return gatewayruntime.ExecutionStorageError(err)
	}
	attempt.Attempt.State = gen.AttemptState("failed")
	try.Check(gatewayruntime.SaveAttemptRecord(tx, attempt))
	for i := range record.Invocation.Attempts {
		if record.Invocation.Attempts[i].AttemptId == attemptID {
			record.Invocation.Attempts[i] = attempt.Attempt
		}
	}
	try.Check(gatewayruntime.SaveInvocationRecord(tx, record))
	return tx.Commit()
}
func FinishCancelledInvocation(ctx context.Context, op OperationContext, record gatewayruntime.InvocationRecord) (_ string, caught error) {
	defer try.Return(&caught)
	if record.ActiveAttemptID != "" {
		work, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		attempt := try.Value(ReadExecutionAttempt(work, op, record.ActiveAttemptID))
		if attempt.DispatchedNS == 0 {
			try.Check(ReleaseUnacceptedAttempt(ctx, op, record.Invocation.InvocationId, attempt.Attempt.AttemptId))
		} else {
			tx := try.Value(gatewayruntime.BeginFinalization(ctx, op))
			reservation, err := billing.ReadReservation(tx, attempt.Attempt.ReservationId)
			tx.Close()
			try.Check(err)
			if reservation.State == "held" {
				if _, err := billing.MarkUnknownCharge(ctx, op, billing.MarkUnknownChargeInput{InvocationID: record.Invocation.InvocationId, AttemptID: attempt.Attempt.AttemptId, Reason: "cancel_after_dispatch", ProviderRequestID: attempt.Attempt.ProviderRequestId}); err != nil {
					return "", err
				}
			}
		}
	}
	try.Check(FinishInvocation(ctx, op, record.Invocation.InvocationId, "cancelled", platform.CodeCancelled))
	return "cancelled", nil
}
func FinishInvocation(ctx context.Context, op OperationContext, id, state, code string) error {
	return finishInvocation(ctx, op, id, state, code, nil)
}

func finishInvocationAfterError(ctx context.Context, op OperationContext, id, state string, cause error) error {
	var message *string
	var failure *platform.Error
	if errors.As(cause, &failure) && failure.Code == platform.CodeRateLimited {
		message = &failure.Message
	}
	return finishInvocation(ctx, op, id, state, ErrorCode(cause), message)
}

func finishInvocation(ctx context.Context, op OperationContext, id, state, code string, rateLimitMessage *string) (caught error) {
	defer try.Return(&caught)
	if os.Getenv("NW_DEBUG") != "" && state != "succeeded" {
		fmt.Fprintf(os.Stderr, "调用结束 invocation=%s 状态=%s 错误码=%s\n%s\n", id, state, code, debugStack())
	}
	tx := try.Value(gatewayruntime.BeginFinalization(ctx, op))
	defer tx.Close()
	record := try.Value(gatewayruntime.ReadInvocationRecord(tx, op, id))
	if record.Invocation.State == "succeeded" || record.Invocation.State == "cancelled" || record.Invocation.State == "failed" || record.Invocation.State == "reconciled" {
		return nil
	}
	if record.CancelRequested {
		state = "cancelled"
		code = platform.CodeCancelled
		rateLimitMessage = nil
	}
	if record.ActiveAttemptID != "" {
		attempt := try.Value(gatewayruntime.ReadAttemptRecord(tx, record.ActiveAttemptID))
		if state == "succeeded" {
			evidence := try.Value(ReadAttemptEvidence(tx, attempt.Attempt.AttemptId))
			try.RejectIf(!evidence.Completed || evidence.Code != "" || record.Invocation.ResultAttemptId == nil || *record.Invocation.ResultAttemptId != attempt.Attempt.AttemptId, platform.CodeIntegrityError, false, "未完成校验的供应方结果不能成功交付")
		}
		if attempt.Attempt.State != "charge_unknown" && attempt.Attempt.State != "reconciled" {
			if state == "succeeded" {
				attempt.Attempt.State = gen.AttemptState("succeeded")
			} else {
				attempt.Attempt.State = gen.AttemptState("failed")
			}
			try.Check(gatewayruntime.SaveAttemptRecord(tx, attempt))
			for i := range record.Invocation.Attempts {
				if record.Invocation.Attempts[i].AttemptId == attempt.Attempt.AttemptId {
					record.Invocation.Attempts[i] = attempt.Attempt
				}
			}
		}
	}
	record.Invocation.State = gen.InvocationState(state)
	record.Invocation.RateLimitMessage = rateLimitMessage
	record.TerminalNS = time.Now().UnixNano()
	record.LeaseID = ""
	record.LeaseUntilNS = 0
	event := gatewayruntime.StreamEvent{Event: "error", Invocation: &record.Invocation, Code: Nonempty(code)}
	if state == "succeeded" {
		event.Event = "completed"
		event.Code = nil
		event.Output = record.Output
	} else if state == "cancelled" {
		event.Event = "cancelled"
	}
	try.Check(gatewayruntime.SaveInvocationEvent(tx, &record, event))
	try.Check(gatewayruntime.ReleaseResolvedReferences(tx, record))
	return tx.Commit()
}

// FinishInterruptedInvocation在本地IO失败后仅收敛已持久派发事实，不重发供应方请求。
func FinishInterruptedInvocation(ctx context.Context, op OperationContext, id, state, code string) (caught error) {
	defer try.Return(&caught)
	tx := try.Value(gatewayruntime.BeginFinalization(ctx, op))
	record, err := gatewayruntime.ReadInvocationRecord(tx, op, id)
	if err != nil {
		tx.Close()
		return err
	}
	var attempt gatewayruntime.AttemptRecord
	var held bool
	if record.ActiveAttemptID != "" {
		attempt, err = gatewayruntime.ReadAttemptRecord(tx, record.ActiveAttemptID)
		if err == nil {
			reservation, readErr := billing.ReadReservation(tx, attempt.Attempt.ReservationId)
			err = readErr
			held = reservation.State == "held"
		}
	}
	tx.Close()
	try.Check(err)
	if record.ActiveAttemptID != "" && held {
		if attempt.DispatchedNS == 0 {
			try.Check(ReleaseUnacceptedAttempt(ctx, op, id, attempt.Attempt.AttemptId))
		} else {
			if _, err := billing.MarkUnknownCharge(ctx, op, billing.MarkUnknownChargeInput{InvocationID: id, AttemptID: attempt.Attempt.AttemptId, Reason: "local_evidence_unavailable", ProviderRequestID: attempt.Attempt.ProviderRequestId}); err != nil {
				return err
			}
			state = "charge_unknown"
		}
	}
	return FinishInvocation(ctx, op, id, state, code)
}

func debugStack() string {
	if os.Getenv("NW_DEBUG_STACK") == "" {
		return ""
	}
	return string(debug.Stack())
}

func debugErr(err error) {
	if os.Getenv("NW_DEBUG") != "" {
		fmt.Fprintf(os.Stderr, "调用失败原因：%v\n", err)
	}
}
