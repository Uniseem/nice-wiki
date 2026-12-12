package analytics

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/inbox"
	"nice-wiki/libs/platform/try"
	"time"
)

type qaTurnProjection struct {
	Revision                                                     int64
	EventType, Hash, Day, Locale, AnswerKind, CacheHit, Code, At string
}

// ConsumeAnalyticsEvent只把事件当作原费用引用，完整读取权威V2页后再原子提交。
// 事件hash、重复、低修订与同ID冲突隔离均交给platform inbox，成功返回后才允许确认。
func ConsumeAnalyticsEvent(ctx context.Context, op OperationContext, in ConsumeAnalyticsEventInput) (_ ConsumeAnalyticsEventResult, caught error) {
	defer try.Return(&caught)
	rt := try.Value(runtimeFrom(ctx, op))
	ref := try.Value(parseUsageEventReference(in.Event, rt.Epoch))
	// 从头收齐固定上界，包含未入账attempt/held事实；不把事件修订当作账项水位。
	snapshot := try.Value(FetchUsagePage(ctx, op, UsageGatewayFetchInput{DataEpoch: rt.Epoch}))
	projection := UsageProjectionInput{DataEpoch: rt.Epoch, Changes: []UsageLedgerChange{}, Observations: []UsageObservation{}}
	for _, page := range snapshot.Pages {
		projection.Changes = append(projection.Changes, page.Changes...)
		projection.Observations = append(projection.Observations, page.Observations...)
	}
	work, _, tx, cancel, err := beginWrite(ctx, op)
	try.Check(err)
	defer cancel()
	defer tx.Rollback()
	// 必须是事务首项写入；冲突时只提交平台隔离标记，不能被错误回滚抹掉。
	claimed, err := inbox.ClaimInboxBeforeWrite(work, tx, in.Event, func() error { return storageError(tx.Commit()) })
	try.Check(err)
	if !claimed {
		return ConsumeAnalyticsEventResult{}, storageError(tx.Commit())
	}
	err = validateUsageEventReference(ref, rt.SiteID, projection.Changes, projection.Observations)
	try.Check(err)
	_, err = ProjectUsageTx(work, op, tx, projection)
	try.Check(err)
	// 此水位只描述已持久的完整V2来源范围，不启用仍读V1表的统计查询。
	_, err = tx.ExecContext(work, `INSERT INTO aggregation_watermarks(source,revision,updated_at) VALUES('usage-v2-events',?,?) ON CONFLICT(source) DO UPDATE SET revision=excluded.revision,updated_at=excluded.updated_at WHERE excluded.revision>aggregation_watermarks.revision`, snapshot.Watermark, time.Now().UTC().Format(analyticsTimeLayout))
	try.Map(err, storageError)
	err = tx.Commit()
	try.Map(err, storageError)
	return ConsumeAnalyticsEventResult{Accepted: true}, nil
}

// ProjectQaTurn在同一事务去重/单调修订，替换事实时撤旧分类，绝不累计重复事件。
func ProjectQaTurn(ctx context.Context, op OperationContext, input EventDelivery) (_ EventHandled, caught error) {
	defer try.Return(&caught)
	event := input.Envelope
	try.RejectIf(event.Producer != "qa" || event.EventVersion != 1 || (event.EventType != "qa.turn.completed" && event.EventType != "qa.turn.failed"), platform.CodeForbidden, false, "问答统计事件生产者或版本不匹配")
	rt := try.Value(runtimeFrom(ctx, op))
	try.RejectIf(event.DataEpoch != rt.Epoch, platform.CodeVersionMismatch, false, "问答统计事件代次不匹配")
	try.RejectIf(rt.CountingLocation == nil, platform.CodeDependencyUnavailable, false, "可信报表时区未配置")
	var payload struct {
		TurnID         string `json:"turnId"`
		Language       string `json:"language"`
		CacheHit       string `json:"cacheHit"`
		AnswerKind     string `json:"answerKind"`
		Code           string `json:"code"`
		AnswerRevision int64  `json:"answerRevision"`
		Epoch          string `json:"dataEpoch"`
	}
	try.RejectIf(json.Unmarshal(event.Payload, &payload) != nil || payload.Epoch != event.DataEpoch || payload.TurnID != event.SubjectID, platform.CodeIntegrityError, false, "问答统计载荷与信封不一致")
	try.RejectIf(event.EventType == "qa.turn.completed" && payload.AnswerRevision != event.Revision, platform.CodeIntegrityError, false, "问答完成修订与信封不同")
	digest, _ := platform.CanonicalJSON([]any{event.Producer, event.EventType, event.SubjectID, event.Revision, event.OccurredAt, event.Payload})
	at, _ := time.Parse(time.RFC3339Nano, event.OccurredAt)
	fact := qaTurnProjection{Revision: event.Revision, EventType: event.EventType, Hash: platform.HashBytes(digest), Day: at.In(rt.CountingLocation).Format("2006-01-02"), Locale: payload.Language, AnswerKind: payload.AnswerKind, CacheHit: payload.CacheHit, Code: payload.Code, At: at.UTC().Format(analyticsTimeLayout)}
	work, _, tx, cancel, err := beginWrite(ctx, op)
	try.Check(err)
	defer cancel()
	defer tx.Rollback()
	claimed, err := inbox.ClaimInbox(tx, event)
	try.Check(err)
	if !claimed {
		return EventHandled{}, storageError(tx.Commit())
	}
	var old qaTurnProjection
	err = tx.QueryRowContext(work, `SELECT source_revision,event_type,payload_hash,day,locale,answer_kind,cache_hit,error_code,occurred_at FROM qa_turn_projection WHERE turn_id=? AND data_epoch=?`, payload.TurnID, rt.Epoch).Scan(&old.Revision, &old.EventType, &old.Hash, &old.Day, &old.Locale, &old.AnswerKind, &old.CacheHit, &old.Code, &old.At)
	exists := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return EventHandled{}, storageError(err)
	}
	if exists && fact.Revision <= old.Revision {
		try.RejectIf(fact.Revision == old.Revision && (fact.Hash != old.Hash || fact.EventType != old.EventType), platform.CodeConflict, false, "同问答修订对应不同原事实")
		_, err = advanceWatermark(work, tx, "qa-inbox")
		try.Check(err)
		return EventHandled{}, storageError(tx.Commit())
	}
	if exists {
		err = applyQaCounts(work, tx, rt.Epoch, old, -1)
		try.Check(err)
	}
	err = applyQaCounts(work, tx, rt.Epoch, fact, 1)
	try.Check(err)
	_, err = tx.ExecContext(work, `DELETE FROM unanswered_records WHERE record_id=?`, payload.TurnID)
	try.Map(err, storageError)
	if fact.AnswerKind == "no_evidence" || fact.AnswerKind == "out_of_scope" {
		_, err = tx.ExecContext(work, `INSERT INTO unanswered_records VALUES(?,?,?,?)`, payload.TurnID, fact.Locale, fact.At, rt.Epoch)
		try.Map(err, storageError)
	}
	_, err = tx.ExecContext(work, `INSERT INTO qa_turn_projection VALUES(?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(turn_id) DO UPDATE SET source_revision=excluded.source_revision,event_type=excluded.event_type,payload_hash=excluded.payload_hash,day=excluded.day,locale=excluded.locale,answer_kind=excluded.answer_kind,cache_hit=excluded.cache_hit,error_code=excluded.error_code,occurred_at=excluded.occurred_at,data_epoch=excluded.data_epoch`, payload.TurnID, fact.Revision, fact.EventType, fact.Hash, fact.Day, fact.Locale, fact.AnswerKind, fact.CacheHit, fact.Code, fact.At, rt.Epoch)
	if err == nil {
		_, err = advanceWatermark(work, tx, "qa")
	}
	if err == nil {
		err = tx.Commit()
	}
	try.Map(err, storageError)
	return EventHandled{Applied: true}, nil
}

func applyQaCounts(ctx context.Context, tx *sql.Tx, epoch string, fact qaTurnProjection, delta int64) (caught error) {
	defer try.Return(&caught)
	kinds := []string{"failed." + fact.Code}
	if fact.EventType == "qa.turn.completed" {
		kinds = []string{"completed", "answer." + fact.AnswerKind, "cache." + fact.CacheHit}
	}
	for _, kind := range kinds {
		if delta > 0 {
			if _, err := tx.ExecContext(ctx, `INSERT INTO qa_turn_counts VALUES(?,?,?,1,?) ON CONFLICT(day,locale,kind) DO UPDATE SET count=count+1`, fact.Day, fact.Locale, kind, epoch); err != nil {
				return storageError(err)
			}
		} else {
			result, err := tx.ExecContext(ctx, `UPDATE qa_turn_counts SET count=count-1 WHERE day=? AND locale=? AND kind=? AND data_epoch=? AND count>0`, fact.Day, fact.Locale, kind, epoch)
			try.Map(err, storageError)
			count, err := result.RowsAffected()
			try.Map(err, storageError)
			try.RejectIf(count != 1, platform.CodeIntegrityError, false, "原问答分类计数与修订事实不同")
		}
	}
	return nil
}
