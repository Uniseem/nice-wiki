package analytics

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/inbox"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/outbox"
	"nice-wiki/libs/platform/try"
	"nice-wiki/libs/platform/worker"
)

// RunPageBackground只装配本域回调；周期、worker、订阅机制分别复用公共库。
func RunPageBackground(ctx context.Context, rt *Runtime) error {
	work, cancel := context.WithCancel(ctx)
	defer cancel()
	var group sync.WaitGroup
	errors := make(chan error, 6)
	launchPageLoop := func(run func(context.Context) error) {
		group.Add(1)
		go func() {
			defer group.Done()
			err := run(work)
			if err != nil {
				select {
				case errors <- err:
				default:
				}
				cancel()
			}
		}()
	}
	launchPageLoop(func(ctx context.Context) (caught error) {
		defer try.Return(&caught)
		for ctx.Err() == nil {
			call, done, op := backgroundOperation(ctx, rt, "", "", 24*time.Hour)
			_, err := RunWorker(call, op, WorkerLoopInput{MaxConcurrency: 2})
			expired := call.Err() == context.DeadlineExceeded
			done()
			try.Check(err)
			try.RejectIf(!expired && ctx.Err() == nil, platform.CodeDependencyUnavailable, false, "公共任务循环提前退出")
		}
		return nil
	})
	launchPageLoop(func(ctx context.Context) error {
		return runAnalyticsPeriodic(ctx, rt, 60000, "聚合调度", SchedulePageAggregates)
	})
	launchPageLoop(func(ctx context.Context) (caught error) {
		defer try.Return(&caught)
		for ctx.Err() == nil {
			call, done, op := backgroundOperation(ctx, rt, "", "", 24*time.Hour)
			_, err := ConsumeEvents(call, op, ConsumeEventsInput{ConsumerID: "analytics", MaxInFlight: 4})
			expired := call.Err() == context.DeadlineExceeded
			done()
			try.Check(err)
			try.RejectIf(!expired && ctx.Err() == nil, platform.CodeDependencyUnavailable, false, "公共订阅循环提前退出")
		}
		return nil
	})
	launchPageLoop(func(ctx context.Context) error {
		return runAnalyticsPeriodic(ctx, rt, 1000, "聚合事件发布", func(ctx context.Context, op OperationContext) error {
			_, err := PublishAggregateEvents(ctx, op, PublishAggregateEventsInput{BatchSize: 100, DataEpoch: rt.Epoch})
			return err
		})
	})
	launchPageLoop(func(ctx context.Context) error {
		return runAnalyticsPeriodic(ctx, rt, 60000, "费用统计同步", func(ctx context.Context, op OperationContext) error { return SyncUsage(ctx, op, rt) })
	})
	launchPageLoop(func(ctx context.Context) error { return RunRetentionBackground(ctx, rt) })
	err := runAnalyticsPeriodic(work, rt, 5000, "访问信标落库", func(ctx context.Context, op OperationContext) error {
		_, err := FlushBeacons(ctx, op, FlushBeaconsInput{BatchSize: 500, DataEpoch: rt.Epoch})
		return err
	})
	cancel()
	group.Wait()
	if err != nil {
		return err
	}
	select {
	case err = <-errors:
		return err
	default:
		return nil
	}
}

// runAnalyticsPeriodic只装配本域可信操作，轮询/运行权威/安全窗口由平台统一执行。
func runAnalyticsPeriodic(ctx context.Context, rt *Runtime, millis int, label string, run func(context.Context, OperationContext) error) error {
	return lifecycle.RunRecoveryLoop(ctx, platform.RecoveryLoopConfig{PollMillis: millis, Runtime: rt.Window, Recover: func(ctx context.Context) error {
		call, cancel, op := backgroundOperation(ctx, rt, "", "", 30*time.Second)
		defer cancel()
		err := run(call, op)
		if err != nil && os.Getenv("NW_DEBUG") != "" {
			fmt.Fprintf(os.Stderr, "统计后台任务失败 %s：%v\n", label, err)
		}
		return err
	}})
}

// DrainBeacons只供HTTP停止或公共屏障私有cleanup上下文排空，不能用普通新写通行证。
func DrainBeacons(ctx context.Context, rt *Runtime) error {
	for {
		rt.mu.Lock()
		pending := len(rt.queue) != 0 || rt.dropped != 0
		rt.mu.Unlock()
		if !pending {
			return nil
		}
		call, cancel, op := backgroundOperation(ctx, rt, "", "", 4*time.Second)
		_, err := FlushBeacons(call, op, FlushBeaconsInput{BatchSize: 500, DataEpoch: rt.Epoch})
		cancel()
		if err != nil {
			return err
		}
	}
}

// RunRetentionBackground有界续清，仅把本域保留策略回调交给平台周期机制。
func RunRetentionBackground(ctx context.Context, rt *Runtime) error {
	lastHour, lastAudit := "", ""
	return runAnalyticsPeriodic(ctx, rt, 60000, "保留清理", func(call context.Context, op OperationContext) (caught error) {
		defer try.Return(&caught)
		now := time.Now().UTC()
		try.Check(PruneDaySalts(call, rt, now))
		for batch := 0; batch < 50; batch++ {
			result := try.Value(PurgeBeacons(call, op, PurgeBeaconsInput{Now: now.Format(analyticsTimeLayout), BatchSize: 500}))
			if result.Deleted < 500 {
				break
			}
		}
		hour := now.Format("2006-01-02T15")
		if lastHour != hour {
			if _, err := PurgeExports(call, op, PurgeExportsInput{Now: now.Format(analyticsTimeLayout)}); err != nil {
				return err
			}
			lastHour = hour
		}
		day := now.Format("2006-01-02")
		if lastAudit != day {
			result := try.Value(PurgeAuditHistory(call, op, PurgeAuditHistoryInput{Now: now.Format(analyticsTimeLayout), RetentionDays: 180}))
			if result.Deleted < 10000 {
				lastAudit = day
			}
		}
		return nil
	})
}

type WorkerLoopInput struct {
	MaxConcurrency int `json:"maxConcurrency"`
}
type WorkerLoopResult struct {
	Completed int64 `json:"completed"`
	Failed    int64 `json:"failed"`
}

// RunWorker仅装配本域执行器与真实租约镜像，领取/续租/完成仍由公共平台处理。
func RunWorker(ctx context.Context, op OperationContext, input WorkerLoopInput) (_ WorkerLoopResult, caught error) {
	defer try.Return(&caught)
	rt := try.Value(runtimeFrom(ctx, op))
	try.RejectIf(rt.Jobs == nil, platform.CodeDependencyUnavailable, true, "任务控制客户端未装配")
	execute := func(ctx context.Context, in platform.JobExecutionInput) (platform.JobExecutionResult, error) {
		return executePageAggregate(ctx, rt, in)
	}
	unavailable := func(context.Context, platform.JobExecutionInput) (platform.JobExecutionResult, error) {
		return platform.JobExecutionResult{}, platform.NewError(platform.CodeDependencyUnavailable, true, "费用聚合与对账权威协议尚未完整装配")
	}
	counts, err := worker.RunWorkerLoopWithResult(ctx, rt.Jobs, platform.WorkerConfig{Owner: "analytics", JobTypes: []string{"analytics.aggregate-hourly", "analytics.aggregate-daily", "analytics.aggregate-usage", "analytics.reconcile-usage"}, MaxConcurrency: input.MaxConcurrency, Runtime: rt.Window, OperationContext: func(ctx context.Context, job platform.ClaimedJob) (OperationContext, error) {
		return aggregateJobOperation(ctx, rt, job)
	}, OnLeaseRenewed: recordAggregateLease, OnCancellationObserved: cancelAggregateLease}, platform.JobExecutorRegistry{"analytics.aggregate-hourly": execute, "analytics.aggregate-daily": execute, "analytics.aggregate-usage": unavailable, "analytics.reconcile-usage": unavailable})
	return WorkerLoopResult{Completed: counts.Completed, Failed: counts.Failed + counts.Cancelled}, err
}

type ReadJobRecoveryInput = platform.OwnerRecoveryRequest
type ReadJobRecoveryResult = platform.OwnerRecoveryResult

// ReadJobRecovery 只给 jobs 证明原聚合任务能否重排：聚合按水位重算整段、不调模型，本地租约镜像过期即可安全重排。
func ReadJobRecovery(ctx context.Context, op OperationContext, input ReadJobRecoveryInput) (ReadJobRecoveryResult, error) {
	result := ReadJobRecoveryResult{Status: "unknown", PaidResultRefs: []string{}}
	if op.CallerService != "jobs" || op.Actor.Kind != "service" || input.Owner != "analytics" {
		return result, platform.NewError(platform.CodeForbidden, false, "恢复证明只允许jobs读取本域原任务")
	}
	if input.DataEpoch != op.DataEpoch {
		return result, platform.NewError(platform.CodeStaleResult, false, "恢复请求不是当前数据代次")
	}
	rt, err := runtimeFrom(ctx, op)
	if err != nil {
		return result, err
	}
	var ref, root, kind, jobID, expires string
	err = rt.DB.QueryRowContext(ctx, `SELECT input_ref,root_operation_id,job_type,job_id,lease_expires_at FROM aggregate_jobs WHERE input_id=? AND data_epoch=?`, input.InputRef.ObjectID, op.DataEpoch).Scan(&ref, &root, &kind, &jobID, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return result, platform.NewError(platform.CodeIntegrityError, false, "恢复请求的原聚合任务不存在")
	}
	if err != nil {
		return result, storageError(err)
	}
	expected, _ := platform.CanonicalJSON(input.InputRef)
	if ref != string(expected) || root != input.RootOperationID || kind != input.Type || (jobID != "" && jobID != input.JobID) {
		return result, platform.NewError(platform.CodeIntegrityError, false, "恢复请求与原聚合任务输入不一致")
	}
	if at, err := time.Parse(analyticsTimeLayout, expires); err == nil && at.After(time.Now()) {
		result.Status = "pending"
		return result, nil
	}
	result.Status = "safeToRetry"
	return result, nil
}

type ConsumeEventsInput struct {
	ConsumerID  string `json:"consumerId"`
	MaxInFlight int    `json:"maxInFlight"`
}
type ConsumeEventsResult struct {
	Acknowledged int64 `json:"acknowledged"`
	Skipped      int64 `json:"skipped"`
	Failed       int64 `json:"failed"`
}

// ConsumeEvents将费用事件交给权威页投影入口，提交成功后由平台确认。
func ConsumeEvents(ctx context.Context, op OperationContext, input ConsumeEventsInput) (_ ConsumeEventsResult, caught error) {
	defer try.Return(&caught)
	rt := try.Value(runtimeFrom(ctx, op))
	try.RejectIf(input.ConsumerID != "analytics" || rt.Consumer == nil || rt.ValidateEvent == nil, platform.CodeDependencyUnavailable, false, "事件consumer身份或真实依赖未装配")
	qa := func(ctx context.Context, event EventDelivery) error {
		call, ok := platform.OperationContextFrom(ctx)
		if !ok {
			return platform.NewError(platform.CodeUnauthenticated, false, "订阅上下文缺失")
		}
		result, err := ProjectQaTurn(WithRuntime(ctx, rt), call, event)
		if err == nil && !result.Applied {
			return inbox.ErrEventSkipped
		}
		return err
	}
	usage := func(ctx context.Context, event EventDelivery) error {
		call, ok := platform.OperationContextFrom(ctx)
		if !ok {
			return platform.NewError(platform.CodeUnauthenticated, false, "订阅上下文缺失")
		}
		result, err := ConsumeAnalyticsEvent(WithUsageGateway(WithRuntime(ctx, rt), rt.UsageGateway), call, ConsumeAnalyticsEventInput{Event: event.Envelope})
		if err == nil && !result.Accepted {
			return inbox.ErrEventSkipped
		}
		return err
	}
	counts, err := inbox.RunConsumerWithResult(ctx, rt.Consumer, platform.ConsumerConfig{SiteID: rt.SiteID, ConsumerID: "analytics", Events: []string{"qa.turn.completed@1", "qa.turn.failed@1", "invocation.settled@1", "invocation.reconciled@1"}, MaxInFlight: input.MaxInFlight, Runtime: rt.Window, ValidatePayload: rt.ValidateEvent}, platform.EventHandlerRegistry{"qa.turn.completed": qa, "qa.turn.failed": qa, "invocation.settled": usage, "invocation.reconciled": usage})
	return ConsumeEventsResult{Acknowledged: counts.Acknowledged, Skipped: counts.Skipped, Failed: counts.Failed}, err
}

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

// PublishAggregateEvents只装配本域批次，通用领取/重试/隔离由平台处理。
func PublishAggregateEvents(ctx context.Context, op OperationContext, in PublishAggregateEventsInput) (_ PublishAggregateEventsResult, caught error) {
	defer try.Return(&caught)
	rt := try.Value(runtimeFrom(ctx, op))
	try.RejectIf(rt.Publisher == nil, platform.CodeDependencyUnavailable, true, "事件转发端口未装配")
	limit := int(in.BatchSize)
	if limit < 1 || limit > 100 {
		limit = 100
	}
	result, err := outbox.RunRelayBatch(platform.WithOperationContext(ctx, op), outbox.NewStore(rt.DB), rt.Publisher, platform.RelayConfig{BatchLimit: limit, PollMillis: 1000, Runtime: rt.Window})
	return PublishAggregateEventsResult{Sent: result.Relayed}, err
}
