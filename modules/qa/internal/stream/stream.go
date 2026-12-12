package stream

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
	"unicode/utf8"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/qa/internal/gen"
	qaruntime "nice-wiki/modules/qa/internal/runtime"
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

type OperationContext = platform.OperationContext
type AppendAnswerEventInput struct {
	TurnID         string          `json:"turnId"`
	Event          gen.AnswerEvent `json:"event"`
	LeaseID        string          `json:"leaseId"`
	SourceStep     string          `json:"sourceStep,omitempty"`
	SourceSequence *int64          `json:"sourceSequence,omitempty"`
}
type AppendAnswerEventResult struct {
	Sequence int `json:"sequence"`
}

func AppendAnswerEvent(ctx context.Context, op OperationContext, input AppendAnswerEventInput) (_ AppendAnswerEventResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf((input.SourceStep == "") != (input.SourceSequence == nil), platform.CodeValidation, false, "流事件来源身份和序号须同时提供")
	switch string(input.Event.Event) {
	case "accepted", "progress", "step", "delta", "citation", "invalidate":
	default:
		return AppendAnswerEventResult{}, platform.NewError(platform.CodeValidation, false, "终态事件必须与轮次终态同事务写入")
	}
	try.RejectIf(input.Event.Delta != nil && (!utf8.ValidString(*input.Event.Delta) || len(*input.Event.Delta) > 16384), platform.CodeValidation, false, "流式片段超过预算或UTF8不完整")
	tx := try.Value(qaruntime.BeginWrite(ctx, op))
	defer tx.Close()
	record := try.Value(qaruntime.ReadTurn(tx, op, input.TurnID, false))
	try.Check(qaruntime.CheckTurnLease(record, input.LeaseID))
	if input.SourceStep != "" && input.SourceSequence != nil {
		var raw []byte
		err := tx.Tx.QueryRowContext(tx.Context, `SELECT event_json FROM turn_events WHERE turn_id=? AND source_step=? AND source_sequence=?`, input.TurnID, input.SourceStep, *input.SourceSequence).Scan(&raw)
		if err == nil {
			var previous gen.AnswerEvent
			try.RejectIf(json.Unmarshal(raw, &previous) != nil, platform.CodeIntegrityError, false, "原流事件损坏")
			expected := input.Event
			expected.Sequence = previous.Sequence
			a, _ := platform.CanonicalJSON(previous)
			b, _ := platform.CanonicalJSON(expected)
			try.RejectIf(string(a) != string(b), platform.CodeIntegrityError, false, "同源流事件序号对应不同内容")
			return AppendAnswerEventResult{Sequence: previous.Sequence}, nil
		}
		if err != sql.ErrNoRows {
			return AppendAnswerEventResult{}, qaruntime.StorageError(err)
		}
	}
	event := input.Event
	event.Sequence = record.Turn.LastSequence + 1
	try.Check(SaveEvent(tx, &record, event, input.SourceStep, input.SourceSequence))
	try.Check(tx.Commit())
	return AppendAnswerEventResult{Sequence: event.Sequence}, nil
}

// SaveEvent 由已持有短事务且校验租约/终态的调用者使用；提交后读者才可见。
func SaveEvent(tx *qaruntime.Transaction, record *qaruntime.TurnRecord, event gen.AnswerEvent, source string, sequence *int64) (caught error) {
	defer try.Return(&caught)
	event.Sequence = record.Turn.LastSequence + 1
	if event.Turn != nil {
		current := *event.Turn
		current.LastSequence = event.Sequence
		event.Turn = &current
	}
	raw, err := platform.CanonicalJSON(event)
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "流事件无法编码")
	var step any
	if source != "" {
		step = source
	}
	_, err = tx.Tx.ExecContext(tx.Context, `INSERT INTO turn_events(turn_id,sequence,event_json,created_ns,source_step,source_sequence) VALUES(?,?,?,?,?,?)`, record.Turn.TurnId, event.Sequence, raw, time.Now().UnixNano(), step, sequence)
	try.Map(err, qaruntime.StorageError)
	record.Turn.LastSequence = event.Sequence
	switch string(event.Event) {
	case "delta":
		if event.Delta != nil {
			record.Answer += *event.Delta
		}
	case "invalidate":
		record.Answer = ""
	case "citation":
		if event.Citation != nil {
			found := false
			for _, citation := range record.Citations {
				if citation.CitationId == event.Citation.CitationId {
					found = true
					break
				}
			}
			if !found {
				record.Citations = append(record.Citations, *event.Citation)
			}
		}
	}
	return qaruntime.SaveTurn(tx, *record)
}
