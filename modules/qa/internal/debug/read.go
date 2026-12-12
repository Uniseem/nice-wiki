package debug

import (
	"context"
	"database/sql"
	"encoding/json"
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/qa/internal/gen"
	qaruntime "nice-wiki/modules/qa/internal/runtime"
	"slices"
	"time"
)

type OperationContext = platform.OperationContext
type ReadDebugTurnInput struct {
	DebugID       string `json:"debugId"`
	AfterSequence int    `json:"afterSequence"`
}
type ReadDebugTurnResult = gen.ReadDebugTurnResult

func ReadDebugTurn(ctx context.Context, op OperationContext, input ReadDebugTurnInput) (_ ReadDebugTurnResult, caught error) {
	defer try.Return(&caught)
	try.Check(qaruntime.RequireAdmin(op, "qa.debug"))
	tx, err := qaruntime.BeginRead(ctx, op)
	try.Check(err)
	defer tx.Close()
	var raw []byte
	var actor string
	var expires int64
	err = tx.Tx.QueryRowContext(tx.Context, `SELECT debug_json,actor_id,expires_ns FROM debug_turns WHERE debug_id=? AND site_id=? AND data_epoch=?`, input.DebugID, op.Actor.SiteID, op.DataEpoch).Scan(&raw, &actor, &expires)
	try.RejectIf(err == sql.ErrNoRows, platform.CodeNotFound, false, "隔离诊断不存在")
	try.Map(err, qaruntime.StorageError)
	try.RejectIf(actor != op.Actor.SubjectID && !slices.Contains(op.Actor.Grants, "model.manage"), platform.CodeForbidden, false, "只能读取自己创建的隔离诊断")
	try.RejectIf(expires <= time.Now().UnixNano(), platform.CodeGone, false, "隔离诊断已超过保留期")
	var record gen.DebugTurn
	try.Check(qaruntime.DecodeResponse(tx.Runtime, "QaDebugTurn", raw, &record))
	try.RejectIf(record.DebugId != input.DebugID || record.ActorId != actor || string(record.Namespace) != "debug", platform.CodeIntegrityError, false, "隔离诊断记录身份不一致")
	rows, err := tx.Tx.QueryContext(tx.Context, `SELECT event_json FROM debug_events WHERE debug_id=? AND sequence>? ORDER BY sequence LIMIT 256`, input.DebugID, input.AfterSequence)
	try.Map(err, qaruntime.StorageError)
	defer rows.Close()
	result := ReadDebugTurnResult{Debug: record, Events: make([]gen.AnswerEvent, 0)}
	last := input.AfterSequence
	for rows.Next() {
		var raw []byte
		var event gen.AnswerEvent
		try.Map(rows.Scan(&raw), qaruntime.StorageError)
		try.RejectIf(json.Unmarshal(raw, &event) != nil || event.Sequence != last+1, platform.CodeIntegrityError, false, "隔离诊断事件不连续")
		last = event.Sequence
		result.Events = append(result.Events, event)
	}
	try.Map(rows.Err(), qaruntime.StorageError)
	return result, nil
}
