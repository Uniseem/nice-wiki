// Package analytics 实现统计与审计域中合同已写明的纯函数。
package analytics

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/outbox"
	"nice-wiki/libs/platform/try"
)

// AggregateHourly 在同一事务固定明细快照，替换已封闭的小时桶和水位。
func AggregateHourly(ctx context.Context, op OperationContext, in AggregateHourlyInput) (_ AggregateHourlyResult, caught error) {
	defer try.Return(&caught)
	hour, err := time.Parse(time.RFC3339Nano, in.Hour)
	try.RejectIf(err != nil || !hour.Equal(hour.UTC().Truncate(time.Hour)) || hour.Add(time.Hour).After(time.Now().UTC()), platform.CodeValidation, false, "聚合小时必须为已封闭UTC整点")
	err = checkAggregateLease(ctx, in.Execution)
	try.Check(err)
	work, _, tx, cancel, err := beginWrite(ctx, op)
	try.Check(err)
	defer cancel()
	defer tx.Rollback()
	err = verifyAggregateLease(work, tx, op, in.Execution)
	try.Check(err)
	var previous AggregateHourlyResult
	found, source, err := readAggregate(work, tx, "hourly", hour.UTC().Format(analyticsTimeLayout), in.SourceWatermark, &previous)
	try.Check(err)
	if found {
		return previous, nil
	}
	try.RejectIf(hour.Before(time.Now().UTC().AddDate(0, 0, -30)), platform.CodeStaleResult, false, "原始明细已超过保留期，不能重建缺失小时")
	start, end := hour.UTC().Format(analyticsTimeLayout), hour.Add(time.Hour).UTC().Format(analyticsTimeLayout)
	rows, err := tx.QueryContext(work, "SELECT document_id,locale,count(*),count(DISTINCT daily_visitor_hash) FROM beacon_inbox WHERE occurred_at>=? AND occurred_at<? AND event_type='page-view' AND data_epoch=? GROUP BY document_id,locale ORDER BY document_id,locale LIMIT 10001", start, end, op.DataEpoch)
	try.IO(err, platform.CodeInternal, true, "读取匿名小时明细失败")
	result := AggregateHourlyResult{Rows: []StatisticRow{}}
	for rows.Next() {
		row := StatisticRow{PeriodStart: start}
		if err = rows.Scan(&row.DocumentID, &row.Locale, &row.Views, &row.Visits); err != nil {
			break
		}
		result.Rows = append(result.Rows, row)
	}
	if err == nil {
		err = rows.Err()
	}
	_ = rows.Close()
	try.IO(err, platform.CodeInternal, true, "读取匿名小时分组失败")
	try.RejectIf(len(result.Rows) > 10000, platform.CodeBudgetExceeded, false, "小时聚合超过结果预算")
	_, err = tx.ExecContext(work, "DELETE FROM hourly_page_counts WHERE hour=?", start)
	try.IO(err, platform.CodeInternal, true, "替换小时聚合失败")
	for _, row := range result.Rows {
		bucketRows, e := tx.QueryContext(work, "SELECT elapsed_bucket,count(*) FROM beacon_inbox WHERE occurred_at>=? AND occurred_at<? AND event_type='page-view' AND document_id=? AND locale=? AND data_epoch=? GROUP BY elapsed_bucket", start, end, row.DocumentID, row.Locale, op.DataEpoch)
		try.IO(e, platform.CodeInternal, true, "读取时延分桶失败")
		buckets := map[string]int64{}
		for bucketRows.Next() {
			var bucket string
			var count int64
			if e = bucketRows.Scan(&bucket, &count); e != nil {
				break
			}
			buckets[bucket] = count
		}
		if e == nil {
			e = bucketRows.Err()
		}
		_ = bucketRows.Close()
		try.IO(e, platform.CodeInternal, true, "读取时延分桶失败")
		raw, e := platform.CanonicalJSON(buckets)
		try.Check(e)
		_, err = tx.ExecContext(work, "INSERT INTO hourly_page_counts VALUES(?,?,?,?,?,?,?)", start, row.DocumentID, row.Locale, row.Views, row.Visits, string(raw), op.DataEpoch)
		try.IO(err, platform.CodeInternal, true, "保存小时聚合失败")
	}
	result.Revision, err = advanceWatermark(work, tx, "pages")
	if err == nil {
		err = enqueueAggregate(tx, op, result.Revision, hour.Format("2006-01-02"), "hourly")
	}
	if err == nil {
		err = saveAggregate(work, tx, "hourly", hour.UTC().Format(analyticsTimeLayout), source, result)
	}
	if err == nil {
		err = verifyAggregateLease(work, tx, op, in.Execution)
	}
	if err == nil {
		err = tx.Commit()
	}
	try.IO(err, platform.CodeInternal, true, "提交小时聚合失败")
	return result, nil
}

// AggregateDaily 采用IANA日界线，夏令时日不假定为24小时。
func AggregateDaily(ctx context.Context, op OperationContext, in AggregateDailyInput) (_ AggregateDailyResult, caught error) {
	defer try.Return(&caught)
	rt := try.Value(runtimeFrom(ctx, op))
	loc := rt.CountingLocation
	try.RejectIf(loc == nil, platform.CodeDependencyUnavailable, false, "可信报表时区未配置")
	try.RejectIf(in.Timezone != loc.String(), platform.CodeValidation, false, "任务日界线与可信部署时区不同")
	day, err := time.ParseInLocation("2006-01-02", in.Day, loc)
	try.RejectIf(err != nil || day.AddDate(0, 0, 1).After(time.Now()), platform.CodeValidation, false, "日聚合尚未封闭")
	err = checkAggregateLease(ctx, in.Execution)
	try.Check(err)
	work, _, tx, cancel, err := beginWrite(ctx, op)
	try.Check(err)
	defer cancel()
	defer tx.Rollback()
	err = verifyAggregateLease(work, tx, op, in.Execution)
	try.Check(err)
	var previous AggregateDailyResult
	key := in.Day + "/" + in.Timezone
	found, source, err := readAggregate(work, tx, "daily", key, in.SourceWatermark, &previous)
	try.Check(err)
	if found {
		return previous, nil
	}
	try.RejectIf(day.Before(time.Now().In(loc).AddDate(0, 0, -30)), platform.CodeStaleResult, false, "原始明细已超过保留期，不能重建缺失日报")
	_, err = tx.ExecContext(work, "DELETE FROM daily_page_counts WHERE day=? AND timezone=?", in.Day, in.Timezone)
	try.IO(err, platform.CodeInternal, true, "替换日聚合失败")
	_, err = tx.ExecContext(work, "INSERT INTO daily_page_counts SELECT ?,?,document_id,locale,count(*),count(DISTINCT daily_visitor_hash),? FROM beacon_inbox WHERE occurred_at>=? AND occurred_at<? AND event_type='page-view' AND data_epoch=? GROUP BY document_id,locale", in.Day, in.Timezone, op.DataEpoch, day.UTC().Format(analyticsTimeLayout), day.AddDate(0, 0, 1).UTC().Format(analyticsTimeLayout), op.DataEpoch)
	try.IO(err, platform.CodeInternal, true, "保存日聚合失败")
	_, err = tx.ExecContext(work, `DELETE FROM daily_page_dimensions WHERE day=? AND timezone=?`, in.Day, in.Timezone)
	try.Map(err, storageError)
	_, err = tx.ExecContext(work, `INSERT INTO daily_page_dimensions SELECT ?,?,document_id,locale,source_domain,country_code,count(*),count(DISTINCT daily_visitor_hash),? FROM beacon_inbox WHERE occurred_at>=? AND occurred_at<? AND event_type='page-view' AND data_epoch=? GROUP BY document_id,locale,source_domain,country_code`, in.Day, in.Timezone, op.DataEpoch, day.UTC().Format(analyticsTimeLayout), day.AddDate(0, 0, 1).UTC().Format(analyticsTimeLayout), op.DataEpoch)
	try.Map(err, storageError)
	var count int64
	err = tx.QueryRowContext(work, `SELECT count(*) FROM daily_page_dimensions WHERE day=? AND timezone=?`, in.Day, in.Timezone).Scan(&count)
	try.Map(err, storageError)
	try.RejectIf(count > 100000, platform.CodeBudgetExceeded, false, "日报维度超过预算")
	revision, err := advanceWatermark(work, tx, "pages")
	if err == nil {
		err = enqueueAggregate(tx, op, revision, in.Day, "daily")
	}
	if err == nil {
		err = saveAggregate(work, tx, "daily", key, source, AggregateDailyResult{Revision: revision})
	}
	if err == nil {
		err = verifyAggregateLease(work, tx, op, in.Execution)
	}
	if err == nil {
		err = tx.Commit()
	}
	try.IO(err, platform.CodeInternal, true, "提交日聚合失败")
	return AggregateDailyResult{Revision: revision}, nil
}

func enqueueAggregate(tx *sql.Tx, op OperationContext, revision int64, day, kind string) error {
	raw, err := json.Marshal(struct {
		Revision int64  `json:"aggregateRevision"`
		Day      string `json:"day"`
		Kind     string `json:"kind"`
	}{revision, day, kind})
	if err != nil {
		return platform.NewError(platform.CodeInternal, false, "聚合事件编码失败")
	}
	return outbox.EnqueueEvent(tx, platform.EventEnvelope{EventID: platform.NewIdentifier(), EventType: "analytics.aggregate-updated.v1", EventVersion: 1, Producer: "analytics", SubjectID: "analytics." + kind, Revision: revision, OccurredAt: platform.Now(), DataEpoch: op.DataEpoch, Payload: raw})
}

func readAggregate(ctx context.Context, tx *sql.Tx, kind, key string, expected int64, out any) (_ bool, _ int64, caught error) {
	defer try.Return(&caught)
	var source int64
	err := tx.QueryRowContext(ctx, "SELECT revision FROM beacon_period_watermarks WHERE kind=? AND period_key=?", kind, key).Scan(&source)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	try.IO(err, platform.CodeInternal, true, "读取明细来源水位失败")
	if source != expected {
		return false, source, platform.NewError(platform.CodeStaleResult, false, "任务来源水位已有真实修订，须新不可变输入")
	}
	var stored int64
	var raw string
	err = tx.QueryRowContext(ctx, "SELECT source_watermark,result_json FROM aggregate_runs WHERE kind=? AND period_key=?", kind, key).Scan(&stored, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, source, nil
	}
	try.IO(err, platform.CodeInternal, true, "读取聚合原结果失败")
	if source != stored {
		return false, source, nil
	}
	try.RejectIf(json.Unmarshal([]byte(raw), out) != nil, platform.CodeIntegrityError, false, "聚合原结果损坏")
	return true, source, nil
}

func saveAggregate(ctx context.Context, tx *sql.Tx, kind, key string, source int64, result any) error {
	raw, err := json.Marshal(result)
	if err != nil {
		return platform.NewError(platform.CodeInternal, false, "聚合结果编码失败")
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO aggregate_runs VALUES(?,?,?,?) ON CONFLICT(kind,period_key) DO UPDATE SET source_watermark=excluded.source_watermark,result_json=excluded.result_json", kind, key, source, string(raw))
	return platform.NormalizeIOError(err, platform.CodeInternal, true, "保存聚合固定来源结果失败")
}

// AggregateJobBody是本域持久不可变元数据对象，不包含原访客元数据。
type AggregateJobBody struct {
	SchemaVersion   int    `json:"schemaVersion"`
	Kind            string `json:"kind"`
	Period          string `json:"period"`
	Timezone        string `json:"timezone"`
	SourceWatermark int64  `json:"sourceWatermark"`
	SiteID          string `json:"siteId"`
	DataEpoch       string `json:"dataEpoch"`
}
type aggregateIntent struct {
	ID, Kind, Key, Operation, Root string
	Body                           AggregateJobBody
	Ref                            platform.ObjectRef
}
type JobSubmitter interface {
	CreateJob(context.Context, any, string) (json.RawMessage, error)
}

// SchedulePageAggregates选择真实变动的已封闭周期；每分钟有界推进，不补造来源水位。
func SchedulePageAggregates(ctx context.Context, op OperationContext) (caught error) {
	defer try.Return(&caught)
	rt, err := runtimeFrom(ctx, op)
	try.Check(err)
	err = admitAggregateScheduling(ctx, rt)
	try.Check(err)
	try.RejectIf(rt.CountingLocation == nil, platform.CodeDependencyUnavailable, false, "可信报表时区未配置")
	now := time.Now()
	hour := now.UTC().Truncate(time.Hour).Add(-time.Hour)
	local := now.In(rt.CountingLocation)
	today := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, rt.CountingLocation)
	candidates := map[string]string{}
	if now.Sub(hour.Add(time.Hour)) >= 5*time.Minute {
		candidates["hourly/"+hour.Format(analyticsTimeLayout)] = "hourly"
	}
	if now.Sub(today) >= 10*time.Minute {
		candidates["daily/"+today.AddDate(0, 0, -1).Format("2006-01-02")+"/"+rt.CountingLocation.String()] = "daily"
	}
	rows, err := rt.DB.QueryContext(ctx, `SELECT p.kind,p.period_key FROM beacon_period_watermarks p LEFT JOIN aggregate_runs a ON a.kind=p.kind AND a.period_key=p.period_key WHERE p.period_key>=? AND (a.source_watermark IS NULL OR a.source_watermark<p.revision) ORDER BY p.period_key,p.kind LIMIT 500`, now.AddDate(0, 0, -30).Format("2006-01-02"))
	try.Map(err, storageError)
	for rows.Next() {
		var kind, key string
		if err = rows.Scan(&kind, &key); err != nil {
			break
		}
		if kind == "hourly" || kind == "daily" {
			candidates[kind+"/"+key] = kind
		}
	}
	if err == nil {
		err = rows.Err()
	}
	_ = rows.Close()
	try.Map(err, storageError)
	for combined, kind := range candidates {
		key := combined[len(kind)+1:]
		period := key
		zone := ""
		var end time.Time
		if kind == "hourly" {
			start, e := time.Parse(analyticsTimeLayout, key)
			try.RejectIf(e != nil, platform.CodeIntegrityError, false, "小时来源期键损坏")
			end = start.Add(time.Hour)
			if end.Add(5*time.Minute).After(now) || start.Before(now.AddDate(0, 0, -30)) {
				continue
			}
		} else {
			suffix := "/" + rt.CountingLocation.String()
			try.RejectIf(!strings.HasSuffix(key, suffix), platform.CodeVersionMismatch, false, "日来源期键与可信时区不同")
			period = strings.TrimSuffix(key, suffix)
			start, e := time.ParseInLocation("2006-01-02", period, rt.CountingLocation)
			try.RejectIf(e != nil, platform.CodeIntegrityError, false, "日报来源期键损坏")
			zone = rt.CountingLocation.String()
			end = start.AddDate(0, 0, 1)
			if end.Add(10*time.Minute).After(now) || start.Before(today.AddDate(0, 0, -30)) {
				continue
			}
		}
		err = ensureAggregateIntent(ctx, op, kind, key, period, zone)
		try.Check(err)
	}
	return submitAggregateIntents(ctx, op)
}

func ensureAggregateIntent(ctx context.Context, op OperationContext, kind, key, period, zone string) (caught error) {
	defer try.Return(&caught)
	work, rt, tx, cancel, err := beginWrite(ctx, op)
	try.Check(err)
	defer cancel()
	defer tx.Rollback()
	var source int64
	err = tx.QueryRowContext(work, `SELECT revision FROM beacon_period_watermarks WHERE kind=? AND period_key=?`, kind, key).Scan(&source)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	try.Map(err, storageError)
	var done int64
	err = tx.QueryRowContext(work, `SELECT source_watermark FROM aggregate_runs WHERE kind=? AND period_key=?`, kind, key).Scan(&done)
	if err == nil && done == source {
		return nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return storageError(err)
	}
	body := AggregateJobBody{SchemaVersion: 1, Kind: kind, Period: period, Timezone: zone, SourceWatermark: source, SiteID: rt.SiteID, DataEpoch: rt.Epoch}
	raw, err := platform.CanonicalJSON(body)
	try.Check(err)
	hash := platform.HashBytes(raw)
	id := "aggregate-input." + hash
	ref := platform.ObjectRef{Owner: "analytics", ObjectID: id, Version: 1, SHA256: hash, MediaType: "application/json", ByteSize: int64(len(raw))}
	refRaw, err := platform.CanonicalJSON(ref)
	try.Check(err)
	operation := "aggregate-operation." + hash
	result, err := tx.ExecContext(work, `INSERT OR IGNORE INTO aggregate_jobs(input_id,job_type,period_key,source_watermark,input_json,input_hash,input_ref,operation_id,root_operation_id,data_epoch) VALUES(?,?,?,?,?,?,?,?,?,?)`, id, "analytics.aggregate-"+kind, key, source, string(raw), hash, string(refRaw), operation, operation, rt.Epoch)
	try.Map(err, storageError)
	added, err := result.RowsAffected()
	try.Map(err, storageError)
	if added != 0 {
		_, err = advanceWatermark(work, tx, "aggregate-intents")
		try.Check(err)
	}
	return storageError(tx.Commit())
}

func submitAggregateIntents(ctx context.Context, op OperationContext) (caught error) {
	defer try.Return(&caught)
	rt := try.Value(runtimeFrom(ctx, op))
	try.RejectIf(rt.Submitter == nil || rt.ValidateCreateJob == nil, platform.CodeDependencyUnavailable, true, "任务提交端口未装配")
	rows, err := rt.DB.QueryContext(ctx, `SELECT input_id,job_type,operation_id,root_operation_id,input_ref FROM aggregate_jobs WHERE submit_receipt='' AND data_epoch=? ORDER BY input_id LIMIT 100`, rt.Epoch)
	try.Map(err, storageError)
	intents := []aggregateIntent{}
	for rows.Next() {
		var intent aggregateIntent
		var raw string
		if err = rows.Scan(&intent.ID, &intent.Kind, &intent.Operation, &intent.Root, &raw); err != nil {
			break
		}
		if json.Unmarshal([]byte(raw), &intent.Ref) != nil {
			err = platform.NewError(platform.CodeIntegrityError, false, "任务输入引用损坏")
			break
		}
		intents = append(intents, intent)
	}
	if err == nil {
		err = rows.Err()
	}
	_ = rows.Close()
	try.Map(err, storageError)
	for _, intent := range intents {
		err = admitAggregateScheduling(ctx, rt)
		try.Check(err)
		call, cancel, callOp := backgroundOperation(ctx, rt, intent.Operation, intent.Root, 30*time.Second)
		raw, e := rt.Submitter.CreateJob(platform.WithOperationContext(call, callOp), struct {
			Owner  string             `json:"owner"`
			Type   string             `json:"type"`
			Ref    platform.ObjectRef `json:"inputRef"`
			Dedupe string             `json:"dedupeKey"`
		}{"analytics", intent.Kind, intent.Ref, intent.ID}, intent.Operation)
		cancel()
		try.Check(e)
		e = rt.ValidateCreateJob(raw)
		try.RejectIf(e != nil, platform.CodeIntegrityError, false, "jobs创建响应不符合唯一生产合同")
		var result struct {
			Job struct {
				ID        string `json:"jobId"`
				Operation string `json:"operationId"`
				State     string `json:"state"`
			} `json:"job"`
		}
		try.RejectIf(json.Unmarshal(raw, &result) != nil || result.Job.Operation != intent.Operation || result.Job.State != "queued", platform.CodeIntegrityError, false, "jobs创建回执与原任务输入不符")
		work, _, tx, done, e := beginWrite(ctx, op)
		try.Check(e)
		updated, e := tx.ExecContext(work, `UPDATE aggregate_jobs SET job_id=?,submit_receipt=? WHERE input_id=? AND data_epoch=? AND (job_id='' OR job_id=?)`, result.Job.ID, string(raw), intent.ID, rt.Epoch, result.Job.ID)
		if e == nil {
			var count int64
			count, e = updated.RowsAffected()
			if e == nil && count != 1 {
				e = platform.NewError(platform.CodeConflict, false, "jobs回执与已领取任务不一致")
			}
		}
		if e == nil {
			_, e = advanceWatermark(work, tx, "aggregate-submit")
		}
		if e == nil {
			e = tx.Commit()
		}
		_ = tx.Rollback()
		done()
		try.Map(e, storageError)
	}
	return nil
}

// backgroundOperation清用户证明并为每次IO分配截止，保留精确原任务操作与根。
func backgroundOperation(ctx context.Context, rt *Runtime, operation, root string, duration time.Duration) (context.Context, context.CancelFunc, OperationContext) {
	work, cancel := context.WithTimeout(platform.WithPortalProof(ctx, ""), duration)
	deadline, _ := work.Deadline()
	if operation == "" {
		operation = platform.NewIdentifier()
	}
	if root == "" {
		root = operation
	}
	op := OperationContext{RequestID: platform.NewIdentifier(), OperationID: operation, RootOperationID: root, CallerService: "analytics", Actor: platform.AuthContext{Kind: "service", SubjectID: "analytics", SiteID: rt.SiteID, ExpiresAt: deadline.UTC().Format(time.RFC3339Nano), Grants: []string{}}, DataEpoch: rt.Epoch, Deadline: deadline.UTC().Format(time.RFC3339Nano)}
	return WithRuntime(platform.WithOperationContext(work, op), rt), cancel, op
}

func aggregateJobOperation(ctx context.Context, rt *Runtime, job platform.ClaimedJob) (_ OperationContext, caught error) {
	defer try.Return(&caught)
	var operation, root, ref, kind, epoch, id string
	err := rt.DB.QueryRowContext(ctx, `SELECT operation_id,root_operation_id,input_ref,job_type,data_epoch,job_id FROM aggregate_jobs WHERE input_id=?`, job.InputRef.ObjectID).Scan(&operation, &root, &ref, &kind, &epoch, &id)
	try.Map(err, storageError)
	expected, _ := platform.CanonicalJSON(job.InputRef)
	try.RejectIf(ref != string(expected) || epoch != rt.Epoch || job.DataEpoch != epoch || operation != job.OperationID || root != job.RootOperationID || kind != job.JobType || (id != "" && id != job.JobID), platform.CodeConflict, false, "领取任务与原不可变业务输入不同")
	_, cancel, op := backgroundOperation(ctx, rt, operation, root, 30*time.Minute)
	cancel()
	return op, nil
}

// recordAggregateLease只持久平台真实续租回执；较旧fence不能覆盖新执行权。
func recordAggregateLease(ctx context.Context, op OperationContext, job platform.ClaimedJob, info platform.HeartbeatInfo) (caught error) {
	defer try.Return(&caught)
	expires, err := time.Parse(time.RFC3339Nano, info.ExpiresAt)
	try.RejectIf(err != nil || !expires.After(time.Now()), platform.CodeLocked, false, "真实任务租约已过期")
	work, _, tx, cancel, err := beginWrite(ctx, op)
	try.Check(err)
	defer cancel()
	defer tx.Rollback()
	ref, _ := platform.CanonicalJSON(job.InputRef)
	result, err := tx.ExecContext(work, `UPDATE aggregate_jobs SET job_id=?,worker_id=?,fence=?,attempt=?,lease_expires_at=?,cancelled=0 WHERE input_id=? AND input_ref=? AND operation_id=? AND root_operation_id=? AND data_epoch=? AND (job_id='' OR job_id=?) AND (fence<? OR (fence=? AND worker_id=? AND cancelled=0))`, job.JobID, job.WorkerID, job.FencingToken, job.Attempt, expires.UTC().Format(analyticsTimeLayout), job.InputRef.ObjectID, string(ref), job.OperationID, job.RootOperationID, op.DataEpoch, job.JobID, job.FencingToken, job.FencingToken, job.WorkerID)
	try.Map(err, storageError)
	count, err := result.RowsAffected()
	try.Map(err, storageError)
	try.RejectIf(count != 1, platform.CodeLocked, false, "任务租约镜像已撤销或被新fence接管")
	return storageError(tx.Commit())
}

func cancelAggregateLease(ctx context.Context, op OperationContext, job platform.ClaimedJob) (caught error) {
	defer try.Return(&caught)
	work, _, tx, cancel, err := beginWrite(ctx, op)
	try.Check(err)
	defer cancel()
	defer tx.Rollback()
	_, err = tx.ExecContext(work, `UPDATE aggregate_jobs SET cancelled=1 WHERE input_id=? AND job_id=? AND worker_id=? AND fence=? AND data_epoch=?`, job.InputRef.ObjectID, job.JobID, job.WorkerID, job.FencingToken, op.DataEpoch)
	try.Map(err, storageError)
	return storageError(tx.Commit())
}

func checkAggregateLease(ctx context.Context, execution *platform.JobExecutionInput) error {
	if execution == nil || execution.CheckLease == nil {
		return platform.NewError(platform.CodeDependencyUnavailable, false, "聚合执行缺少真实jobs租约")
	}
	return execution.CheckLease(ctx)
}
func verifyAggregateLease(ctx context.Context, tx *sql.Tx, op OperationContext, execution *platform.JobExecutionInput) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(execution == nil, platform.CodeLocked, false, "聚合执行租约缺失")
	var expires string
	ref, _ := platform.CanonicalJSON(execution.InputRef)
	err := tx.QueryRowContext(ctx, `SELECT lease_expires_at FROM aggregate_jobs WHERE input_id=? AND input_ref=? AND job_id=? AND worker_id=? AND fence=? AND attempt=? AND data_epoch=? AND cancelled=0`, execution.InputRef.ObjectID, string(ref), execution.JobID, execution.WorkerID, execution.FencingToken, execution.Attempt, op.DataEpoch).Scan(&expires)
	try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeLocked, false, "聚合执行镜像与当前fence不同")
	try.Map(err, storageError)
	at, err := time.Parse(analyticsTimeLayout, expires)
	try.RejectIf(err != nil || !at.After(time.Now()), platform.CodeLocked, false, "聚合提交超过真实租约截止")
	return nil
}

func executePageAggregate(ctx context.Context, rt *Runtime, execution platform.JobExecutionInput) (_ platform.JobExecutionResult, caught error) {
	defer try.Return(&caught)
	op, ok := platform.OperationContextFrom(ctx)
	try.RejectIf(!ok, platform.CodeUnauthenticated, false, "任务上下文缺失")
	ctx = WithRuntime(ctx, rt)
	var raw, hash string
	try.Map(rt.DB.QueryRowContext(ctx, `SELECT input_json,input_hash FROM aggregate_jobs WHERE input_id=? AND data_epoch=?`, execution.InputRef.ObjectID, rt.Epoch).Scan(&raw, &hash), storageError)
	try.RejectIf(platform.HashBytes([]byte(raw)) != hash || hash != execution.InputRef.SHA256 || int64(len(raw)) != execution.InputRef.ByteSize, platform.CodeIntegrityError, false, "不可变任务输入哈希不一致")
	var body AggregateJobBody
	try.RejectIf(json.Unmarshal([]byte(raw), &body) != nil || body.SchemaVersion != 1 || body.SiteID != rt.SiteID || body.DataEpoch != rt.Epoch, platform.CodeIntegrityError, false, "聚合任务输入不符合原站点代次")
	var err error
	switch execution.JobType {
	case "analytics.aggregate-hourly":
		_, err = AggregateHourly(ctx, op, AggregateHourlyInput{Hour: body.Period, DataEpoch: rt.Epoch, Execution: &execution, SourceWatermark: body.SourceWatermark})
	case "analytics.aggregate-daily":
		_, err = AggregateDaily(ctx, op, AggregateDailyInput{Day: body.Period, Timezone: body.Timezone, DataEpoch: rt.Epoch, Execution: &execution, SourceWatermark: body.SourceWatermark})
	default:
		err = platform.NewError(platform.CodeValidation, false, "聚合任务类型未登记")
	}
	try.Check(err)
	return platform.JobExecutionResult{State: platform.JobSucceeded}, nil
}

// admitAggregateScheduling在每次外部提交前重读真实运行权威，屏障期间不创建新任务。
func admitAggregateScheduling(ctx context.Context, rt *Runtime) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(rt.Window == nil, platform.CodeDependencyUnavailable, true, "任务运行权威未装配")
	view := try.Value(rt.Window(ctx))
	try.RejectIf(view.DataEpoch != rt.Epoch, platform.CodeVersionMismatch, false, "任务计划所属代次已改变")
	try.RejectIf(view.Maintenance || view.Phase != platform.PhaseRunning, platform.CodeLocked, true, "维护屏障停止新统计任务")
	return nil
}

// BackgroundOperation供受信启动装配进行本域journal恢复，不携带历史用户证明。
func BackgroundOperation(ctx context.Context, rt *Runtime, duration time.Duration) (context.Context, context.CancelFunc, OperationContext) {
	return backgroundOperation(ctx, rt, "", "", duration)
}

// OperationContext 是平台可信操作上下文的本域别名。纯函数不读取它。
type OperationContext = platform.OperationContext

// BucketLatencyInput 是固定时延桶输入。ElapsedMs 为毫秒，类型用 int64。
type BucketLatencyInput struct {
	ElapsedMs int64
}

// BucketLatencyResult 是固定时延桶。失败时调用方只看错误，结果为零值。
type BucketLatencyResult struct {
	Bucket string
}

const latencyBucket0To99 = "0..99"
const latencyBucket100To499 = "100..499"
const latencyBucket500To999 = "500..999"
const latencyBucket1000To2999 = "1000..2999"
const latencyBucket3000Plus = "3000+"

// maxBucketElapsedMs 是合同允许的最大毫秒数，60000 本身仍落入 3000+。
const maxBucketElapsedMs int64 = 60000

// BucketLatency 把毫秒耗时分入固定闭区间桶。
// 0 到 99、100 到 499、500 到 999、1000 到 2999 分别对应四个有限桶。
// 3000 到 60000（含两端）为 "3000+"。小于 0 或大于 60000 返回 VALIDATION。
// 不根据 ctx 或 op 分支。
func BucketLatency(ctx context.Context, op OperationContext, in BucketLatencyInput) (BucketLatencyResult, error) {
	_ = ctx
	_ = op
	if in.ElapsedMs < 0 || in.ElapsedMs > maxBucketElapsedMs {
		return BucketLatencyResult{}, platform.NewError(platform.CodeValidation, false, "时延超出允许范围")
	}
	switch {
	case in.ElapsedMs <= 99:
		return BucketLatencyResult{Bucket: latencyBucket0To99}, nil
	case in.ElapsedMs <= 499:
		return BucketLatencyResult{Bucket: latencyBucket100To499}, nil
	case in.ElapsedMs <= 999:
		return BucketLatencyResult{Bucket: latencyBucket500To999}, nil
	case in.ElapsedMs <= 2999:
		return BucketLatencyResult{Bucket: latencyBucket1000To2999}, nil
	default:
		return BucketLatencyResult{Bucket: latencyBucket3000Plus}, nil
	}
}
