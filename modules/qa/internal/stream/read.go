package stream

import (
	"context"
	"encoding/json"
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/qa/internal/gen"
	qaruntime "nice-wiki/modules/qa/internal/runtime"
	"time"
)

type ResumeAnswerStreamInput struct {
	TurnID        string `json:"turnId"`
	AfterSequence int    `json:"afterSequence"`
	Limit         int    `json:"limit"`
}
type ResumeAnswerStreamResult struct {
	Events       []gen.AnswerEvent `json:"events"`
	Terminal     bool              `json:"terminal"`
	LastSequence int               `json:"lastSequence"`
}

// ResumeAnswerStream 只续读持久事件，不触发业务或模型；HTTP层另发不占序号的心跳。
func ResumeAnswerStream(ctx context.Context, op OperationContext, input ResumeAnswerStreamInput) (_ ResumeAnswerStreamResult, caught error) {
	defer try.Return(&caught)
	tx := try.Value(qaruntime.BeginRead(ctx, op))
	defer tx.Close()
	record := try.Value(qaruntime.ReadTurn(tx, op, input.TurnID, true))
	try.RejectIf(record.TerminalNS > 0 && time.Since(time.Unix(0, record.TerminalNS)) > 24*time.Hour, platform.CodeGone, false, "流事件已超过保留期")
	try.RejectIf(input.AfterSequence > record.Turn.LastSequence, platform.CodeValidation, false, "流游标超过最后持久事件")
	rows, err := tx.Tx.QueryContext(tx.Context, `SELECT event_json FROM turn_events WHERE turn_id=? AND sequence>? ORDER BY sequence LIMIT ?`, input.TurnID, input.AfterSequence, input.Limit)
	try.Map(err, qaruntime.StorageError)
	defer rows.Close()
	result := ResumeAnswerStreamResult{Events: make([]gen.AnswerEvent, 0), LastSequence: input.AfterSequence}
	for rows.Next() {
		var raw []byte
		var event gen.AnswerEvent
		try.Map(rows.Scan(&raw), qaruntime.StorageError)
		try.RejectIf(json.Unmarshal(raw, &event) != nil || event.Sequence != result.LastSequence+1, platform.CodeIntegrityError, false, "流事件序号不连续")
		result.Events = append(result.Events, event)
		result.LastSequence = event.Sequence
	}
	try.Map(rows.Err(), qaruntime.StorageError)
	result.Terminal = qaruntime.IsTerminal(record.State) && result.LastSequence == record.Turn.LastSequence
	return result, nil
}
