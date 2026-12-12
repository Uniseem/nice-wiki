package stream

import (
	"context"
	"encoding/json"
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/model-gateway/internal/gen"
	gatewayruntime "nice-wiki/modules/model-gateway/internal/runtime"
	"time"
	"unicode/utf8"
)

type OperationContext = platform.OperationContext
type AppendStreamEventInput struct {
	InvocationID string                     `json:"invocationId"`
	Event        gatewayruntime.StreamEvent `json:"event"`
	LeaseID      string                     `json:"leaseId"`
}
type AppendStreamEventResult struct {
	Sequence int `json:"sequence"`
}
type ResumeStreamInput struct {
	InvocationID  string `json:"invocationId"`
	AfterSequence int    `json:"afterSequence"`
	Limit         int    `json:"limit"`
}
type ResumeStreamResult struct {
	Events       []gatewayruntime.StreamEvent `json:"events"`
	LastSequence int                          `json:"lastSequence"`
	Terminal     bool                         `json:"terminal"`
}

func AppendStreamEvent(ctx context.Context, op OperationContext, input AppendStreamEventInput) (_ AppendStreamEventResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(input.Event.Event != "delta" && input.Event.Event != "usage", platform.CodeValidation, false, "接受及终态事件必须与对应状态同事务保存")
	try.RejectIf(input.Event.Output != nil, platform.CodeValidation, false, "结构输出只允许completed事件")
	try.RejectIf(input.Event.Delta != nil && (!utf8.ValidString(*input.Event.Delta) || len(*input.Event.Delta) > 16384), platform.CodeValidation, false, "模型delta必须完整UTF8且不超过16KiB")
	tx := try.Value(gatewayruntime.BeginExecution(ctx, op, true))
	defer tx.Close()
	record := try.Value(gatewayruntime.ReadInvocationRecord(tx, op, input.InvocationID))
	try.RejectIf(record.LeaseID != input.LeaseID || record.LeaseUntilNS <= time.Now().UnixNano() || record.CancelRequested || InvocationTerminal(string(record.Invocation.State)), platform.CodeStaleResult, false, "模型流租约、取消或状态已经变化")
	if input.Event.Event == "delta" && record.Invocation.State == "dispatching" {
		attempt := try.Value(gatewayruntime.ReadAttemptRecord(tx, record.ActiveAttemptID))
		attempt.Attempt.State = gen.AttemptState("streaming")
		try.Check(gatewayruntime.SaveAttemptRecord(tx, attempt))
		record.Invocation.State = gen.InvocationState("streaming")
		for i := range record.Invocation.Attempts {
			if record.Invocation.Attempts[i].AttemptId == attempt.Attempt.AttemptId {
				record.Invocation.Attempts[i] = attempt.Attempt
			}
		}
	}
	try.Check(gatewayruntime.SaveInvocationEvent(tx, &record, input.Event))
	try.Check(tx.Commit())
	return AppendStreamEventResult{Sequence: record.Invocation.LastSequence}, nil
}
func ResumeStream(ctx context.Context, op OperationContext, input ResumeStreamInput) (_ ResumeStreamResult, caught error) {
	defer try.Return(&caught)
	tx := try.Value(gatewayruntime.BeginExecution(ctx, op, false))
	defer tx.Close()
	record := try.Value(gatewayruntime.ReadInvocationRecord(tx, op, input.InvocationID))
	try.RejectIf(input.AfterSequence > record.Invocation.LastSequence, platform.CodeValidation, false, "续读游标超过最后持久序号")
	if input.Limit == 0 {
		input.Limit = 20
	}
	var minimum int
	try.Map(tx.Tx.QueryRowContext(tx.Context, `SELECT COALESCE(MIN(sequence),0) FROM stream_events WHERE invocation_id=?`, input.InvocationID).Scan(&minimum), gatewayruntime.ExecutionStorageError)
	try.RejectIf(input.AfterSequence < record.Invocation.LastSequence && (minimum == 0 || input.AfterSequence < minimum-1), platform.CodeGone, false, "所需模型事件已超过保留区")
	rows, err := tx.Tx.QueryContext(tx.Context, `SELECT payload_json FROM stream_events WHERE invocation_id=? AND sequence>? ORDER BY sequence LIMIT ?`, input.InvocationID, input.AfterSequence, input.Limit)
	try.Map(err, gatewayruntime.ExecutionStorageError)
	defer rows.Close()
	result := ResumeStreamResult{Events: make([]gatewayruntime.StreamEvent, 0), LastSequence: record.Invocation.LastSequence, Terminal: record.TerminalNS > 0}
	sequence := input.AfterSequence
	for rows.Next() {
		var raw []byte
		var event gatewayruntime.StreamEvent
		if err := rows.Scan(&raw); err != nil {
			return result, gatewayruntime.ExecutionStorageError(err)
		}
		try.RejectIf(json.Unmarshal(raw, &event) != nil || event.Sequence != sequence+1, platform.CodeIntegrityError, false, "模型持久流序号不连续")
		sequence = event.Sequence
		result.Events = append(result.Events, event)
	}
	try.Map(rows.Err(), gatewayruntime.ExecutionStorageError)
	return result, nil
}
func InvocationTerminal(state string) bool {
	return state == "succeeded" || state == "failed" || state == "cancelled" || state == "charge_unknown" || state == "reconciled"
}
