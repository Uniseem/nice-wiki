package internal

import (
	"context"
	"encoding/json"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/jobs/internal/gen"
)

type RequestCancelInput struct {
	JobID     platform.Identifier  `json:"jobId"`
	Actor     platform.AuthContext `json:"-"`
	DataEpoch platform.Identifier  `json:"dataEpoch"`
}

type RequestCancelResult = gen.RequestCancelResult

type ConfirmCancelledInput struct {
	JobID        platform.Identifier
	WorkerID     string
	FencingToken int64
	ResultRefs   []string
	DataEpoch    platform.Identifier
}

type ConfirmCancelledResult struct{ State string }

// RequestCancel 只记录取消意图；owner负责停止模型、结算及确认持久安全点。
func RequestCancel(ctx context.Context, op OperationContext, in RequestCancelInput) (_ RequestCancelResult, caught error) {
	defer try.Return(&caught)
	authorized := try.Value(authorizeJobManagement(ctx, op, in.JobID))
	work := try.Value(beginLeaseOperation(ctx, op, in.DataEpoch))
	defer work.close()
	job := try.Value(work.readJobRecord(ctx, in.JobID, in.DataEpoch))
	try.RejectIf(job.owner != authorized.owner || job.jobType != authorized.jobType || job.epoch != authorized.epoch, platform.CodeConflict, false, "任务授权作用域已变化")
	request, _ := json.Marshal(in)
	prior := try.Value(work.receipt(ctx, op, "cancel", request))
	if prior != nil {
		var result RequestCancelResult
		try.RejectIf(json.Unmarshal(prior, &result) != nil, platform.CodeIntegrityError, false, "任务取消回执损坏")
		return result, nil
	}
	state := job.state
	switch job.state {
	case "queued", "retry-wait":
		state = "cancelled"
	case "leased", "running":
		state = "cancel-requested"
	}
	if state != job.state {
		updated, err := work.tx.ExecContext(ctx, `UPDATE jobs SET state=?,revision=revision+1,cancel_requested=1,updated_at=? WHERE job_id=? AND data_epoch=? AND revision=? AND state=?`,
			state, work.now.Format(time.RFC3339Nano), job.id, job.epoch, job.revision, job.state)
		try.Map(err, mapQueueDBError)
		if n, err := updated.RowsAffected(); err != nil || n != 1 {
			return RequestCancelResult{}, platform.NewError(platform.CodeConflict, false, "任务状态已变化")
		}
		try.Check(work.enqueueState(job.id, job.owner, job.epoch, state, job.revision+1))
	} else if state == "orphan" && !job.cancelRequested {
		updated, err := work.tx.ExecContext(ctx, `UPDATE jobs SET revision=revision+1,cancel_requested=1,updated_at=? WHERE job_id=? AND data_epoch=? AND revision=? AND state='orphan'`, work.now.Format(time.RFC3339Nano), job.id, job.epoch, job.revision)
		try.Map(err, mapQueueDBError)
		if n, err := updated.RowsAffected(); err != nil || n != 1 {
			return RequestCancelResult{}, platform.NewError(platform.CodeConflict, false, "任务状态已变化")
		}
		try.Check(work.enqueueState(job.id, job.owner, job.epoch, state, job.revision+1))
	}
	result := RequestCancelResult{State: state}
	try.Check(work.saveReceipt(ctx, op, "cancel", request, result))
	try.Map(work.tx.Commit(), mapQueueDBError)
	return result, nil
}

// ConfirmCancelled 只复用FailJob已经验证的事务、租约和owner安全取消确认。
func ConfirmCancelled(ctx context.Context, op OperationContext, work *leaseOperation, in ConfirmCancelledInput) (_ ConfirmCancelledResult, caught error) {
	defer try.Return(&caught)
	job := try.Value(work.readJobRecord(ctx, in.JobID, in.DataEpoch))
	try.Check(work.mergePaidResults(ctx, in.JobID, in.ResultRefs, nil))
	try.Check(work.finishJob(ctx, job, "cancelled", nil, platform.CodeCancelled))
	return ConfirmCancelledResult{State: "cancelled"}, nil
}
