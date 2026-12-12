package internal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
)

// OwnerRecoveryChecker 必须由实际owner版本化HTTP操作装配；不能以进程存活代替持久确认。
// 该边界不执行任务或模型。未装配、不可达、pending和unknown都保留orphan。
type OwnerRecoveryChecker func(context.Context, OperationContext, OwnerRecoveryRequest) (OwnerRecoveryResult, error)

// 本域保留生成ObjectRef的精确Go类型；JSON协议与公共OwnerRecovery契约相同。
type OwnerRecoveryRequest struct {
	JobID           string    `json:"jobId"`
	Owner           string    `json:"owner"`
	Type            string    `json:"type"`
	InputRef        ObjectRef `json:"inputRef"`
	RootOperationID string    `json:"rootOperationId"`
	DataEpoch       string    `json:"dataEpoch"`
	ExpiredFence    int64     `json:"expiredFence"`
	WorkerID        string    `json:"workerId"`
	Attempt         int64     `json:"attempt"`
	CancelRequested bool      `json:"cancelRequested"`
}

type OwnerRecoveryResult struct {
	Status         string     `json:"status"`
	ResultRef      *ObjectRef `json:"resultRef,omitempty"`
	PaidResultRefs []string   `json:"paidResultRefs"`
}

type orphanCandidate struct {
	job     jobRecord
	request OwnerRecoveryRequest
}

type ReapExpiredLeasesInput struct {
	Now       time.Time
	DataEpoch platform.Identifier
}

type ReapExpiredLeasesResult struct{ Count int64 }

type ArchivePreviousRetriesInput struct {
	Now       time.Time
	BatchSize int
	DataEpoch platform.Identifier
}

type ArchivePreviousRetriesResult struct{ Count int64 }

// ReapExpiredLeases 先隔离失效执行权，再在事务外向owner确认持久阶段。
func ReapExpiredLeases(ctx context.Context, op OperationContext, in ReapExpiredLeasesInput) (_ ReapExpiredLeasesResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.CallerService != "jobs", platform.CodeForbidden, false, "仅jobs后台可以回收租约")
	candidates, count := try.Pair(collectOrphans(ctx, op, in))
	result := ReapExpiredLeasesResult{Count: int64(count)}
	store := currentStore()
	if store == nil {
		return result, platform.NewError(platform.CodeDependencyUnavailable, true, "任务存储尚未装配")
	}
	store.mu.RLock()
	checker := store.recovery
	store.mu.RUnlock()
	if checker == nil {
		return result, nil
	}
	for _, candidate := range candidates {
		recovery, err := checker(ctx, op, candidate.request)
		if err != nil {
			continue
		}
		changed, err := reconcileOrphan(ctx, op, candidate, recovery)
		if err != nil {
			return result, err
		}
		if changed {
			result.Count++
		}
	}
	return result, nil
}

func collectOrphans(ctx context.Context, op OperationContext, in ReapExpiredLeasesInput) (_ []orphanCandidate, _ int, caught error) {
	defer try.Return(&caught)
	work := try.Value(beginLeaseOperation(ctx, op, in.DataEpoch))
	defer work.close()
	rows, err := work.tx.QueryContext(ctx, `SELECT j.job_id,j.owner,j.state,j.revision,j.attempt,j.fencing_counter,COALESCE(l.worker_id,''),l.expires_at,COALESCE(l.fencing_token,j.fencing_counter),j.root_operation_id,j.cancel_requested
		FROM jobs j LEFT JOIN leases l ON l.job_id=j.job_id WHERE j.data_epoch=?
		AND ((j.root_operation_id='' AND j.state IN ('queued','leased','running','retry-wait','cancel-requested'))
		OR (j.cancel_requested=1 AND j.state IN ('queued','retry-wait'))
		OR (j.state IN ('leased','running','cancel-requested') AND julianday(l.expires_at)<=julianday(?)))
		ORDER BY COALESCE(julianday(l.expires_at),0),j.job_id LIMIT 100`, in.DataEpoch, in.Now.Format(time.RFC3339Nano))
	try.Map(err, mapQueueDBError)
	type expiredLease struct {
		job    jobRecord
		worker string
	}
	expired := []expiredLease{}
	for rows.Next() {
		item := expiredLease{}
		item.job.epoch = in.DataEpoch
		var expires sql.NullString
		var rootOperationID string
		var token int64
		if err := rows.Scan(&item.job.id, &item.job.owner, &item.job.state, &item.job.revision, &item.job.attempt, &item.job.fence, &item.worker, &expires, &token, &rootOperationID, &item.job.cancelRequested); err != nil {
			_ = rows.Close()
			return nil, 0, mapQueueDBError(err)
		}
		due := rootOperationID == "" || (item.job.cancelRequested && (item.job.state == "queued" || item.job.state == "retry-wait"))
		if expires.Valid {
			expiry, err := time.Parse(time.RFC3339Nano, expires.String)
			if err != nil {
				_ = rows.Close()
				return nil, 0, platform.NewError(platform.CodeIntegrityError, false, "任务租约截止损坏")
			}
			due = due || !expiry.After(in.Now)
		}
		if token != item.job.fence {
			_ = rows.Close()
			return nil, 0, platform.NewError(platform.CodeIntegrityError, false, "任务租约与持久fence不一致")
		}
		if due {
			expired = append(expired, item)
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, 0, mapQueueDBError(err)
	}
	_ = rows.Close()
	for _, item := range expired {
		job := item.job
		updated, err := work.tx.ExecContext(ctx, `UPDATE jobs SET state='orphan',fencing_counter=fencing_counter+1,revision=revision+1,
			cancel_requested=CASE WHEN state='cancel-requested' THEN 1 ELSE cancel_requested END,last_error_code=?,updated_at=?
			WHERE job_id=? AND data_epoch=? AND state=? AND revision=? AND fencing_counter=?`, platform.CodeDeadlineExceeded, work.now.Format(time.RFC3339Nano), job.id, job.epoch, job.state, job.revision, job.fence)
		try.Map(err, mapQueueDBError)
		if n, err := updated.RowsAffected(); err != nil || n != 1 {
			return nil, 0, leaseLost()
		}
		if _, err := work.tx.ExecContext(ctx, `DELETE FROM leases WHERE job_id=? AND fencing_token=?`, job.id, job.fence); err != nil {
			return nil, 0, mapQueueDBError(err)
		}
		if _, err := work.tx.ExecContext(ctx, `INSERT INTO job_orphans(job_id,expired_fence,worker_id,next_check_at) VALUES(?,?,?,?)`, job.id, job.fence, item.worker, work.now.Format(time.RFC3339Nano)); err != nil {
			return nil, 0, mapQueueDBError(err)
		}
		try.Check(work.enqueueState(job.id, job.owner, job.epoch, "orphan", job.revision+1))
	}
	rows, err = work.tx.QueryContext(ctx, `SELECT j.job_id,j.owner,j.type,j.immutable_input_ref,j.root_operation_id,j.revision,j.attempt,j.fencing_counter,j.cancel_requested,o.expired_fence,o.worker_id
		FROM jobs j JOIN job_orphans o ON o.job_id=j.job_id WHERE j.data_epoch=? AND j.state='orphan'
		AND julianday(o.next_check_at)<=julianday(?) ORDER BY julianday(o.next_check_at),j.job_id LIMIT 100`, in.DataEpoch, work.now.Format(time.RFC3339Nano))
	try.Map(err, mapQueueDBError)
	candidates := []orphanCandidate{}
	for rows.Next() {
		candidate := orphanCandidate{}
		var raw []byte
		if err := rows.Scan(&candidate.job.id, &candidate.job.owner, &candidate.request.Type, &raw, &candidate.request.RootOperationID,
			&candidate.job.revision, &candidate.job.attempt, &candidate.job.fence, &candidate.job.cancelRequested, &candidate.request.ExpiredFence, &candidate.request.WorkerID); err != nil {
			_ = rows.Close()
			return nil, 0, mapQueueDBError(err)
		}
		if err := json.Unmarshal(raw, &candidate.request.InputRef); err != nil {
			_ = rows.Close()
			return nil, 0, platform.NewError(platform.CodeIntegrityError, false, "任务输入引用损坏")
		}
		candidate.job.epoch, candidate.job.state = in.DataEpoch, "orphan"
		candidate.request.JobID, candidate.request.Owner, candidate.request.DataEpoch = candidate.job.id, candidate.job.owner, in.DataEpoch
		candidate.request.Attempt, candidate.request.CancelRequested = candidate.job.attempt, candidate.job.cancelRequested
		candidates = append(candidates, candidate)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, 0, mapQueueDBError(err)
	}
	_ = rows.Close()
	for _, candidate := range candidates {
		if _, err := work.tx.ExecContext(ctx, `UPDATE job_orphans SET next_check_at=? WHERE job_id=?`, work.now.Add(5*time.Second).Format(time.RFC3339Nano), candidate.job.id); err != nil {
			return nil, 0, mapQueueDBError(err)
		}
	}
	try.Map(work.tx.Commit(), mapQueueDBError)
	return candidates, len(expired), nil
}

func reconcileOrphan(ctx context.Context, op OperationContext, candidate orphanCandidate, recovery OwnerRecoveryResult) (_ bool, caught error) {
	defer try.Return(&caught)
	if recovery.Status != "completed" && recovery.Status != "safeToRetry" {
		return false, nil
	}
	work := try.Value(beginLeaseOperation(ctx, op, candidate.job.epoch))
	defer work.close()
	job := try.Value(work.readJobRecord(ctx, candidate.job.id, candidate.job.epoch))
	if job.state != "orphan" || job.fence != candidate.job.fence || job.revision != candidate.job.revision {
		return false, nil
	}
	state := "succeeded"
	var retryAt *time.Time
	errorCode := ""
	if recovery.Status == "completed" {
		try.RejectIf(recovery.ResultRef != nil && recovery.ResultRef.Owner != job.owner, platform.CodeValidation, false, "恢复结果引用不属于任务owner")
	} else {
		if candidate.request.RootOperationID == "" && !job.cancelRequested {
			return false, nil
		}
		code := platform.CodeDeadlineExceeded
		if job.cancelRequested {
			code = platform.CodeCancelled
		}
		failure := try.Value(ClassifyFailure(ctx, op, ClassifyFailureInput{ErrorCode: code, Attempt: job.attempt, CancelRequested: job.cancelRequested}))
		state, errorCode = failure.TerminalState, code

	}
	var primary *ObjectRef
	if recovery.Status == "completed" {
		primary = recovery.ResultRef
	}
	try.Check(work.mergePaidResults(ctx, job.id, recovery.PaidResultRefs, primary))
	try.Check(work.finishJob(ctx, job, state, retryAt, errorCode))
	if _, err := work.tx.ExecContext(ctx, `DELETE FROM job_orphans WHERE job_id=?`, job.id); err != nil {
		return false, mapQueueDBError(err)
	}
	try.Map(work.tx.Commit(), mapQueueDBError)
	if state == "dead-letter" {
		reportJobFailure(op, job, errorCode)
	}
	return true, nil
}

// ArchivePreviousRetries 将升级前留下的等待重试任务交给维护信箱。
func ArchivePreviousRetries(ctx context.Context, op OperationContext, in ArchivePreviousRetriesInput) (_ ArchivePreviousRetriesResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.CallerService != "jobs", platform.CodeForbidden, false, "仅任务后台可以归档任务")
	work := try.Value(beginLeaseOperation(ctx, op, in.DataEpoch))
	defer work.close()
	rows, err := work.tx.QueryContext(ctx, `SELECT job_id,owner,type,revision,attempt,last_error_code FROM jobs
		WHERE data_epoch=? AND state='retry-wait' AND cancel_requested=0 ORDER BY job_id LIMIT ?`, in.DataEpoch, min(in.BatchSize, 100))
	try.Map(err, mapQueueDBError)
	type failedJob struct {
		job  jobRecord
		code sql.NullString
	}
	var failures []failedJob
	for rows.Next() {
		failure := failedJob{job: jobRecord{epoch: in.DataEpoch}}
		job := &failure.job
		if err := rows.Scan(&job.id, &job.owner, &job.jobType, &job.revision, &job.attempt, &failure.code); err != nil {
			_ = rows.Close()
			return ArchivePreviousRetriesResult{}, mapQueueDBError(err)
		}
		failures = append(failures, failure)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return ArchivePreviousRetriesResult{}, mapQueueDBError(err)
	}
	_ = rows.Close()
	for _, failure := range failures {
		job := failure.job
		if _, err := work.tx.ExecContext(ctx, `UPDATE jobs SET state='dead-letter',revision=revision+1,updated_at=?
			WHERE job_id=? AND data_epoch=? AND state='retry-wait' AND revision=?`, work.now.Format(time.RFC3339Nano),
			job.id, job.epoch, job.revision); err != nil {
			return ArchivePreviousRetriesResult{}, mapQueueDBError(err)
		}
		try.Check(work.enqueueState(job.id, job.owner, job.epoch, "dead-letter", job.revision+1))
	}
	try.Map(work.tx.Commit(), mapQueueDBError)
	for _, failure := range failures {
		code := failure.code.String
		if _, known := platform.ProblemHTTPStatus[code]; !known {
			code = platform.CodeInternal
		}
		reportJobFailure(op, failure.job, code)
	}
	return ArchivePreviousRetriesResult{Count: int64(len(failures))}, nil
}

// TickSchedulesInput 是一次定时扫描的时刻和当前代次。
type TickSchedulesInput struct {
	Now       time.Time
	DataEpoch platform.Identifier
}

// TickSchedulesResult 只统计本次新插入的任务，去重复用不再计数。
type TickSchedulesResult struct {
	CreatedCount int64 `json:"createdCount"`
}

type dueSchedule struct {
	id       string
	owner    string
	jobType  string
	inputRef string
	cron     string
	timezone string
	revision int64
	nextAt   time.Time
}

// TickSchedules 在维护或安全点期间不生成新tick。到期项只合并最后一次，
// 去重键为scheduleId/tick/epoch，并在独立事务里推进nextAt。
// 已有租约回收和重排逻辑不在这里改动。
func TickSchedules(ctx context.Context, op OperationContext, in TickSchedulesInput) (_ TickSchedulesResult, caught error) {
	defer try.Return(&caught)
	try.Check(contextError(ctx))
	try.RejectIf(op.CallerService != "jobs", platform.CodeForbidden, false, "仅jobs后台可以触发定时")
	work := try.Value(beginLeaseOperation(ctx, op, in.DataEpoch))
	due, readErr := readDueSchedules(ctx, work, in)
	work.close()
	try.Check(readErr)
	var created int64
	var failed error
	for _, row := range due {
		try.Check(contextError(ctx))
		count, err := fireSchedule(ctx, op, in.DataEpoch, in.Now, row)
		if isScheduleLocked(err) {
			try.Check(failed)
			return TickSchedulesResult{CreatedCount: created}, nil
		}
		if err != nil {
			if failed == nil {
				failed = err
			}
			continue
		}
		created += count
	}
	try.Check(failed)
	return TickSchedulesResult{CreatedCount: created}, nil
}

// lastDueTick 计算不晚于now的最后一次匹配。nextAt尚未到期时返回false。
func lastDueTick(expression, timezone string, nextAt, now time.Time) (_ time.Time, _ bool, caught error) {
	defer try.Return(&caught)
	if nextAt.After(now) {
		return time.Time{}, false, nil
	}
	tick, ok := try.Pair(latestCronMatch(expression, timezone, nextAt, now))
	try.RejectIf(!ok, platform.CodeIntegrityError, false, "到期定时没有可证明的触发时刻")
	return tick, true, nil
}

func readDueSchedules(ctx context.Context, work *leaseOperation, in TickSchedulesInput) (_ []dueSchedule, caught error) {
	defer try.Return(&caught)
	rows, err := work.tx.QueryContext(ctx, `SELECT schedule_id, owner, job_type, input_ref, cron, timezone, revision, next_fire_at
		FROM schedules WHERE data_epoch=? AND enabled=1 ORDER BY schedule_id`, in.DataEpoch)
	try.Map(err, mapQueueDBError)
	defer rows.Close()
	due := make([]dueSchedule, 0)
	for rows.Next() {
		var row dueSchedule
		var nextText string
		try.Map(rows.Scan(&row.id, &row.owner, &row.jobType, &row.inputRef, &row.cron, &row.timezone, &row.revision, &nextText), mapQueueDBError)
		nextAt, err := time.Parse(time.RFC3339Nano, nextText)
		try.RejectIf(err != nil, platform.CodeIntegrityError, false, "定时触发时刻损坏")
		if !nextAt.After(in.Now) {
			row.nextAt = nextAt
			due = append(due, row)
		}
	}
	try.Map(rows.Err(), mapQueueDBError)
	return due, nil
}

func fireSchedule(ctx context.Context, op OperationContext, epoch platform.Identifier, now time.Time, row dueSchedule) (_ int64, caught error) {
	defer try.Return(&caught)
	tick, ok := try.Pair(lastDueTick(row.cron, row.timezone, row.nextAt, now))
	if !ok {
		return 0, nil
	}
	next := try.Value(NextFireAt(ctx, op, NextFireAtInput{Expression: row.cron, Timezone: row.timezone, After: tick}))
	var ref ObjectRef
	try.RejectIf(row.inputRef == "" || json.Unmarshal([]byte(row.inputRef), &ref) != nil || ref.Owner != row.owner, platform.CodeIntegrityError, false, "定时输入引用损坏")
	// 调度器在进程内以任务owner调用已有CreateJob，满足owner校验；这不是接受客户端声明的调用方。
	// Claim拒绝空根操作，因此本次生成的操作号同时作为根。去重键仍阻止重复任务。
	createOp := op
	createOp.CallerService = row.owner
	createOp.OperationID = platform.NewIdentifier()
	createOp.RootOperationID = createOp.OperationID
	createOp.DataEpoch = epoch
	tickUTC := tick.UTC()
	dedupeKey := row.id + "/" + tickUTC.Format(time.RFC3339Nano) + "/" + string(epoch)
	result := try.Value(CreateJob(ctx, createOp, CreateJobInput{
		Owner: row.owner, Type: row.jobType, InputRef: ref, DedupeKey: dedupeKey, DataEpoch: epoch, NotBefore: &tickUTC, Trigger: "schedule",
	}))
	created := int64(0)
	if result.Job.OperationId == createOp.OperationID {
		created = 1
	}
	try.Check(advanceSchedule(ctx, op, epoch, row, next.NextAt, tickUTC))
	return created, nil
}

func advanceSchedule(ctx context.Context, op OperationContext, epoch platform.Identifier, row dueSchedule, nextAt, tick time.Time) (caught error) {
	defer try.Return(&caught)
	work := try.Value(beginLeaseOperation(ctx, op, epoch))
	defer work.close()
	updated, err := work.tx.ExecContext(ctx, `UPDATE schedules SET next_fire_at=?, last_tick=?, revision=revision+1
		WHERE schedule_id=? AND data_epoch=? AND revision=? AND enabled=1`,
		nextAt.UTC().Format(time.RFC3339Nano), tick.UTC().Format(time.RFC3339Nano), row.id, epoch, row.revision)
	try.Map(err, mapQueueDBError)
	count, err := updated.RowsAffected()
	try.Map(err, mapQueueDBError)
	if count != 1 {
		return nil
	}
	try.Map(work.tx.Commit(), mapQueueDBError)
	return nil
}

func isScheduleLocked(err error) bool {
	var problem *platform.Error
	return errors.As(err, &problem) && problem.Code == platform.CodeLocked
}
