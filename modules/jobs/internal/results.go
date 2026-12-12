package internal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/jobs/internal/gen"
)

type CompleteJobInput struct {
	JobID          platform.Identifier `json:"jobId"`
	WorkerID       string              `json:"workerId"`
	FencingToken   int64               `json:"fencingToken"`
	ResultRef      *ObjectRef          `json:"resultRef,omitempty"`
	PaidResultRefs []string            `json:"paidResultRefs,omitempty"`
	DataEpoch      platform.Identifier `json:"dataEpoch"`
}

type CompleteJobResult = gen.CompleteJobResult

type jobRecord struct {
	id              string
	owner           string
	jobType         string
	epoch           string
	state           string
	revision        int64
	attempt         int64
	fence           int64
	cancelRequested bool
}

// CompleteJob 只提交owner已经持久的不可变引用，不运行或重新计算领域任务。
func CompleteJob(ctx context.Context, op OperationContext, in CompleteJobInput) (_ CompleteJobResult, caught error) {
	defer try.Return(&caught)
	work := try.Value(beginLeaseOperation(ctx, op, in.DataEpoch))
	defer work.close()
	job := try.Value(work.readJobRecord(ctx, in.JobID, in.DataEpoch))
	leaseInput := StartJobInput{JobID: in.JobID, WorkerID: in.WorkerID, FencingToken: in.FencingToken, DataEpoch: in.DataEpoch}
	request, _ := json.Marshal(in)
	var result CompleteJobResult
	found := try.Value(work.terminalReplay(ctx, op, job, leaseInput, "complete", request, &result))
	if found {
		return result, nil
	}
	lease := try.Value(work.readLease(ctx, op, leaseInput))
	if lease.state != "running" && lease.state != "cancel-requested" {
		return CompleteJobResult{}, leaseLost()
	}
	try.RejectIf(in.ResultRef != nil && in.ResultRef.Owner != op.CallerService, platform.CodeValidation, false, "结果引用必须属于任务owner")
	try.Check(work.mergePaidResults(ctx, in.JobID, in.PaidResultRefs, in.ResultRef))
	try.Check(work.finishJob(ctx, job, "succeeded", nil, ""))
	result = CompleteJobResult{State: "succeeded", Revision: int(job.revision + 1)}
	try.Check(work.saveTerminal(ctx, op, leaseInput, "complete", request, result))
	try.Map(work.tx.Commit(), mapQueueDBError)
	return result, nil
}

func (work *leaseOperation) readJobRecord(ctx context.Context, jobID string, epoch platform.Identifier) (_ jobRecord, caught error) {
	defer try.Return(&caught)
	job := jobRecord{id: jobID}
	err := work.tx.QueryRowContext(ctx, `SELECT owner,type,data_epoch,state,revision,attempt,fencing_counter,cancel_requested FROM jobs WHERE job_id=?`, jobID).
		Scan(&job.owner, &job.jobType, &job.epoch, &job.state, &job.revision, &job.attempt, &job.fence, &job.cancelRequested)
	try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeNotFound, false, "任务不存在")
	try.Map(err, mapQueueDBError)
	if job.epoch != epoch {
		return jobRecord{}, epochMismatch()
	}
	return job, nil
}

// terminalReplay 在失去租约后只允许重放已经提交的同一结果，不能恢复旧执行权。
func (work *leaseOperation) terminalReplay(ctx context.Context, op OperationContext, job jobRecord, in StartJobInput, kind string, request []byte, result any) (_ bool, caught error) {
	defer try.Return(&caught)
	try.RejectIf(job.owner != op.CallerService, platform.CodeForbidden, false, "只能写回本服务的任务")
	if job.fence != in.FencingToken {
		return false, leaseLost()
	}
	prior, err := work.receipt(ctx, op, kind, request)
	try.Check(err)
	var storedKind, workerID, hash string
	var outcome []byte
	err = work.tx.QueryRowContext(ctx, `SELECT operation_kind,worker_id,request_hash,result_json FROM job_outcomes WHERE job_id=? AND fencing_token=?`, in.JobID, in.FencingToken).
		Scan(&storedKind, &workerID, &hash, &outcome)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, mapQueueDBError(err)
	}
	if err == nil {
		if workerID != in.WorkerID {
			return false, leaseLost()
		}
		try.RejectIf(storedKind != kind || hash != platform.HashBytes(request), platform.CodeConflict, false, "该租约已提交不同终局结果")
		if prior == nil {
			try.RejectIf(json.Unmarshal(outcome, result) != nil, platform.CodeIntegrityError, false, "任务终局回执损坏")
			try.Check(work.saveReceipt(ctx, op, kind, request, json.RawMessage(outcome)))
			try.Map(work.tx.Commit(), mapQueueDBError)
		}
		prior = outcome
	}
	if prior == nil {
		return false, nil
	}
	try.RejectIf(json.Unmarshal(prior, result) != nil, platform.CodeIntegrityError, false, "任务终局回执损坏")
	return true, nil
}

func (work *leaseOperation) saveTerminal(ctx context.Context, op OperationContext, in StartJobInput, kind string, request []byte, result any) error {
	encoded, err := json.Marshal(result)
	if err != nil {
		return platform.NewError(platform.CodeInternal, false, "任务终局回执编码失败")
	}
	if _, err := work.tx.ExecContext(ctx, `INSERT INTO job_outcomes(job_id,fencing_token,operation_kind,worker_id,request_hash,result_json) VALUES(?,?,?,?,?,?)`,
		in.JobID, in.FencingToken, kind, in.WorkerID, platform.HashBytes(request), encoded); err != nil {
		return mapQueueDBError(err)
	}
	return work.saveReceipt(ctx, op, kind, request, result)
}

func (work *leaseOperation) mergePaidResults(ctx context.Context, jobID string, refs []string, result *ObjectRef) (caught error) {
	defer try.Return(&caught)
	var resultRef, resultHash string
	var storedRefs []byte
	err := work.tx.QueryRowContext(ctx, `SELECT result_ref,paid_result_refs_json,result_hash FROM job_results WHERE job_id=?`, jobID).
		Scan(&resultRef, &storedRefs, &resultHash)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return mapQueueDBError(err)
	}
	merged := []string{}
	if err == nil {
		try.RejectIf(json.Unmarshal(storedRefs, &merged) != nil, platform.CodeIntegrityError, false, "任务付费结果引用损坏")
	}
	seen := make(map[string]bool, len(merged)+len(refs))
	for _, ref := range merged {
		seen[ref] = true
	}
	for _, ref := range refs {
		if !seen[ref] {
			merged = append(merged, ref)
			seen[ref] = true
		}
	}
	if result != nil {
		encoded, err := json.Marshal(result)
		try.RejectIf(err != nil, platform.CodeInternal, false, "任务结果引用编码失败")
		resultRef, resultHash = string(encoded), result.Sha256
	}
	encoded, err := json.Marshal(merged)
	try.RejectIf(err != nil, platform.CodeInternal, false, "任务付费结果引用编码失败")
	_, err = work.tx.ExecContext(ctx, `INSERT INTO job_results(job_id,result_ref,paid_result_refs_json,result_hash) VALUES(?,?,?,?)
		ON CONFLICT(job_id) DO UPDATE SET result_ref=excluded.result_ref,paid_result_refs_json=excluded.paid_result_refs_json,result_hash=excluded.result_hash`, jobID, resultRef, encoded, resultHash)
	return mapQueueDBError(err)
}

func (work *leaseOperation) finishJob(ctx context.Context, job jobRecord, state string, retryAt *time.Time, errorCode string) error {
	notBefore := work.now
	if retryAt != nil {
		notBefore = *retryAt
	}
	updated, err := work.tx.ExecContext(ctx, `UPDATE jobs SET state=?,revision=revision+1,not_before=?,updated_at=?,last_error_code=?
		WHERE job_id=? AND data_epoch=? AND state=? AND revision=? AND fencing_counter=?`, state, notBefore.Format(time.RFC3339Nano),
		work.now.Format(time.RFC3339Nano), errorCode, job.id, job.epoch, job.state, job.revision, job.fence)
	if err != nil {
		return mapQueueDBError(err)
	}
	if n, err := updated.RowsAffected(); err != nil || n != 1 {
		return leaseLost()
	}
	if _, err := work.tx.ExecContext(ctx, `DELETE FROM leases WHERE job_id=? AND fencing_token=?`, job.id, job.fence); err != nil {
		return mapQueueDBError(err)
	}
	return work.enqueueState(job.id, job.owner, job.epoch, state, job.revision+1)
}
