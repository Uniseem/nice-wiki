package analytics

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/try"
	"nice-wiki/libs/platform/worker"
)

// RunPageBackground只装配本域回调；周期、worker、订阅机制分别复用公共库。
func RunPageBackground(ctx context.Context, rt *Runtime) error {
	work, cancel := context.WithCancel(ctx)
	defer cancel()
	var group sync.WaitGroup
	errors := make(chan error, 4)
	launchPageLoop := func(run func(context.Context) error) {
		group.Add(1)
		go func() {
			defer group.Done()
			if err := run(work); err != nil {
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
	launchPageLoop(func(ctx context.Context) error { return RunRetentionBackground(ctx, rt) })
	err := runAnalyticsPeriodic(work, rt, 5000, "访问信标落库", func(ctx context.Context, op platform.OperationContext) error {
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
func runAnalyticsPeriodic(ctx context.Context, rt *Runtime, millis int, label string, run func(context.Context, platform.OperationContext) error) error {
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
	return runAnalyticsPeriodic(ctx, rt, 60000, "保留清理", func(call context.Context, op platform.OperationContext) (caught error) {
		defer try.Return(&caught)
		now := time.Now().UTC()
		try.Check(PruneDaySalts(call, rt, now))
		for batch := 0; batch < 50; batch++ {
			result := try.Value(PurgeBeacons(call, op, PurgeBeaconsInput{Now: now.Format(analyticsTimeLayout), BatchSize: 500}))
			if result.Deleted < 500 {
				break
			}
		}
		if hour := now.Format("2006-01-02T15"); lastHour != hour {
			try.Value(PurgeExports(call, op, PurgeExportsInput{Now: now.Format(analyticsTimeLayout)}))
			lastHour = hour
		}
		if day := now.Format("2006-01-02"); lastAudit != day {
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
func RunWorker(ctx context.Context, op platform.OperationContext, input WorkerLoopInput) (_ WorkerLoopResult, caught error) {
	defer try.Return(&caught)
	rt := try.Value(runtimeFrom(ctx, op))
	try.RejectIf(rt.Jobs == nil, platform.CodeDependencyUnavailable, true, "任务控制客户端未装配")
	execute := func(ctx context.Context, in platform.JobExecutionInput) (platform.JobExecutionResult, error) {
		return executePageAggregate(ctx, rt, in)
	}
	counts, err := worker.RunWorkerLoopWithResult(ctx, rt.Jobs, platform.WorkerConfig{Owner: "analytics", JobTypes: []string{"analytics.aggregate-hourly", "analytics.aggregate-daily"}, MaxConcurrency: input.MaxConcurrency, Runtime: rt.Window, OperationContext: func(ctx context.Context, job platform.ClaimedJob) (platform.OperationContext, error) {
		return aggregateJobOperation(ctx, rt, job)
	}, OnLeaseRenewed: recordAggregateLease, OnCancellationObserved: cancelAggregateLease}, platform.JobExecutorRegistry{"analytics.aggregate-hourly": execute, "analytics.aggregate-daily": execute})
	return WorkerLoopResult{Completed: counts.Completed, Failed: counts.Failed + counts.Cancelled}, err
}

type ReadJobRecoveryInput = platform.OwnerRecoveryRequest
type ReadJobRecoveryResult = platform.OwnerRecoveryResult

// ReadJobRecovery 只给 jobs 证明原聚合任务能否重排：聚合按水位重算整段、不调模型，本地租约镜像过期即可安全重排。
func ReadJobRecovery(ctx context.Context, op platform.OperationContext, input ReadJobRecoveryInput) (result ReadJobRecoveryResult, caught error) {
	defer try.Return(&caught)
	result = ReadJobRecoveryResult{Status: "unknown", PaidResultRefs: []string{}}
	try.RejectIf(op.CallerService != "jobs" || op.Actor.Kind != "service" || input.Owner != "analytics", platform.CodeForbidden, false, "恢复证明只允许jobs读取本域原任务")
	try.RejectIf(input.DataEpoch != op.DataEpoch, platform.CodeStaleResult, false, "恢复请求不是当前数据代次")
	rt := try.Value(runtimeFrom(ctx, op))
	var ref, root, kind, jobID, expires string
	err := rt.DB.QueryRowContext(ctx, `SELECT input_ref,root_operation_id,job_type,job_id,lease_expires_at FROM aggregate_jobs WHERE input_id=? AND data_epoch=?`, input.InputRef.ObjectID, op.DataEpoch).Scan(&ref, &root, &kind, &jobID, &expires)
	try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeIntegrityError, false, "恢复请求的原聚合任务不存在")
	try.Map(err, storageError)
	expected, _ := platform.CanonicalJSON(input.InputRef)
	try.RejectIf(ref != string(expected) || root != input.RootOperationID || kind != input.Type || (jobID != "" && jobID != input.JobID), platform.CodeIntegrityError, false, "恢复请求与原聚合任务输入不一致")
	if at, err := time.Parse(analyticsTimeLayout, expires); err == nil && at.After(time.Now()) {
		result.Status = "pending"
		return result, nil
	}
	result.Status = "safeToRetry"
	return result, nil
}
