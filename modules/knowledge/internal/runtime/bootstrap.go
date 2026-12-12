package runtime

import (
	"context"
	"database/sql"
	"path/filepath"
	"sync"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/apivalidate"
	"nice-wiki/libs/platform/try"
	"nice-wiki/libs/platform/worker"
	"nice-wiki/modules/knowledge/internal/gen"
	indexer "nice-wiki/modules/knowledge/internal/index"
)

type OperationContext = platform.OperationContext

type LoadRuntimeInput struct {
	DataDirectory string `json:"dataDirectory"`
	ServiceID     string `json:"serviceId"`
}
type LoadRuntimeResult struct {
	Ready            bool `json:"ready"`
	ActiveGeneration int  `json:"activeGeneration"`
}

// LoadRuntime 检查本域SQL清单与全部活动代数；损坏即关闭就绪，不重建或调用模型。
func LoadRuntime(ctx context.Context, op OperationContext, input LoadRuntimeInput) (_ LoadRuntimeResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(input.ServiceID != "knowledge" || op.CallerService != "knowledge" || op.Actor.Kind != "service" || !filepath.IsAbs(input.DataDirectory), platform.CodeValidation, false, "索引启动身份或私有目录不合法")
	runtime := try.Value(indexer.RuntimeFromContext(ctx))
	try.RejectIf(!filepath.IsAbs(runtime.DataRoot) || filepath.Clean(input.DataDirectory) != filepath.Clean(runtime.DataRoot), platform.CodeValidation, false, "索引启动目录不匹配可信装配")
	tx, err := runtime.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	try.IO(err, platform.CodeInternal, false, "索引启动快照失败")
	defer tx.Rollback()
	var site, epoch string
	err = tx.QueryRowContext(ctx, `SELECT site_id,data_epoch FROM index_identity WHERE singleton=1`).Scan(&site, &epoch)
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "索引存储身份缺失")
	try.RejectIf(site != op.Actor.SiteID || epoch != op.DataEpoch, platform.CodeStaleResult, false, "索引启动代次或站点不一致")
	var integrity string
	err = tx.QueryRowContext(ctx, `PRAGMA quick_check`).Scan(&integrity)
	try.RejectIf(err != nil || integrity != "ok", platform.CodeIntegrityError, false, "索引私有库不可用")
	rows, err := tx.QueryContext(ctx, `SELECT build_id,generation,document_id,space_id FROM active_indexes WHERE site_id=? AND data_epoch=? ORDER BY document_id,space_id`, site, epoch)
	try.IO(err, platform.CodeInternal, false, "活动清单读取失败")
	type pointer struct {
		id, document, space string
		generation          int
	}
	pointers := []pointer{}
	for rows.Next() {
		var p pointer
		if err = rows.Scan(&p.id, &p.generation, &p.document, &p.space); err != nil {
			rows.Close()
			return LoadRuntimeResult{}, platform.NormalizeIOError(err, platform.CodeInternal, false, "活动清单读取失败")
		}
		pointers = append(pointers, p)
	}
	err = rows.Err()
	rows.Close()
	try.IO(err, platform.CodeInternal, false, "活动清单读取失败")
	result := LoadRuntimeResult{Ready: true}
	for _, p := range pointers {
		record := try.Value(indexer.ReadBuildRecord(ctx, tx, op, p.id))
		try.RejectIf(string(record.Build.State) != "active" || record.Build.Generation != p.generation || record.Build.Document.DocumentId != p.document || record.Build.Space.SpaceId != p.space, platform.CodeIntegrityError, false, "活动指针来源或空间不一致，索引不可用")
		_, hash := try.Pair(indexer.ReadGeneration(ctx, tx, record))
		try.RejectIf(hash != record.ManifestHash, platform.CodeIntegrityError, false, "活动清单摘要不一致，索引不可用")
		if p.generation > result.ActiveGeneration {
			result.ActiveGeneration = p.generation
		}
	}
	return result, nil
}

type RunWorkerInput struct {
	WorkerID              string `json:"workerId"`
	MaximumConcurrentJobs int    `json:"maximumConcurrentJobs"`
}
type RunWorkerResult = platform.WorkerRunResult
type WorkerRuntime struct {
	Jobs      platform.WorkerJobsClient
	Executors platform.JobExecutorRegistry
	Runtime   func(context.Context) (platform.RuntimeView, error)
}
type workerRuntimeKey struct{}

// NewWorkerRuntime 只装配真实生成客户端和严格生产schema，不模拟jobs接口。
func NewWorkerRuntime(raw *gen.JobsClient, executors platform.JobExecutorRegistry, runtime func(context.Context) (platform.RuntimeView, error)) (_ WorkerRuntime, caught error) {
	defer try.Return(&caught)
	validators := worker.ResponseValidators{}
	for _, name := range []string{"ClaimJobResult", "StartJobResult", "HeartbeatJobResult", "CheckLeaseResult", "CompleteJobResult", "FailJobResult"} {
		validate := try.Value(apivalidate.NewPayloadValidator([]byte(gen.PayloadValidationSpec), "Jobs"+name))
		validators[name] = validate
	}
	client := try.Value(worker.NewJobsClient(raw, validators))
	return WorkerRuntime{Jobs: client, Executors: executors, Runtime: runtime}, nil
}
func WithWorkerRuntime(ctx context.Context, runtime WorkerRuntime) context.Context {
	return context.WithValue(ctx, workerRuntimeKey{}, runtime)
}

// RunWorker 原workerId仅兼容调用标签，真正租约worker由平台生成并以jobs回执验证。
func RunWorker(ctx context.Context, op OperationContext, input RunWorkerInput) (_ RunWorkerResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.CallerService != "knowledge" || op.Actor.Kind != "service", platform.CodeForbidden, false, "仅本域后台能运行知识任务")
	try.RejectIf(input.MaximumConcurrentJobs != 4, platform.CodeValidation, false, "知识worker固定一个构建槽和三个独立提取槽")
	runtime, ok := ctx.Value(workerRuntimeKey{}).(WorkerRuntime)
	try.RejectIf(!ok || runtime.Jobs == nil || runtime.Runtime == nil, platform.CodeDependencyUnavailable, false, "真实任务worker尚未装配")
	work, cancel := context.WithCancel(ctx)
	defer cancel()
	type outcome struct {
		value platform.WorkerRunResult
		err   error
	}
	results := make(chan outcome, 2)
	var waiting sync.WaitGroup
	// 构建与提取各自领取任务；模型派发使用供应方和档位的实际并发上限。
	for _, pool := range []struct {
		kind        string
		concurrency int
	}{{"knowledge.build", 8}, {"knowledge.extract", 8}} {
		waiting.Add(1)
		go func(kind string, concurrency int) {
			defer waiting.Done()
			value, err := worker.RunWorkerLoopWithResult(work, runtime.Jobs, platform.WorkerConfig{Owner: "knowledge", JobTypes: []string{kind}, MaxConcurrency: concurrency, Runtime: runtime.Runtime, OperationContext: indexer.ResolveClaimedJobOperation, OnLeaseRenewed: indexer.MirrorExecutionLease, OnCancellationObserved: indexer.RecordExecutionCancellation}, runtime.Executors)
			if err != nil {
				cancel()
			}
			results <- outcome{value, err}
		}(pool.kind, pool.concurrency)
	}
	waiting.Wait()
	close(results)
	total := RunWorkerResult{}
	var first error
	for result := range results {
		total.Claimed += result.value.Claimed
		total.Completed += result.value.Completed
		total.Failed += result.value.Failed
		total.Cancelled += result.value.Cancelled
		if first == nil {
			first = result.err
		}
	}
	return total, first
}

type CollectRetiredIndexesInput struct {
	OlderThan string `json:"olderThan"`
	Limit     int    `json:"limit"`
}
type CollectRetiredIndexesResult struct {
	Deleted  int `json:"deleted"`
	Retained int `json:"retained"`
}

// CollectRetiredIndexes 只回收24小时以前的已知退役代数；SQL快照拥有读者生命周期。
func CollectRetiredIndexes(ctx context.Context, op OperationContext, input CollectRetiredIndexesInput) (_ CollectRetiredIndexesResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.CallerService != "knowledge" || op.Actor.Kind != "service", platform.CodeForbidden, false, "只允许本域后台回收索引")
	cutoff := try.Value(platform.ParseTimestamp(input.OlderThan))
	try.RejectIf(cutoff.After(time.Now().UTC().Add(-24*time.Hour)), platform.CodeValidation, false, "退役索引至少保留24小时")
	work, tx, cancel := try.Triple(indexer.BeginIndexWrite(ctx, op))
	defer cancel()
	defer tx.Rollback()
	rows, err := tx.QueryContext(work, `SELECT build_id FROM builds WHERE site_id=? AND data_epoch=? AND generation_state='retired' AND retired_at_ns>0 AND retired_at_ns<=? ORDER BY retired_at_ns,build_id LIMIT ?`, op.Actor.SiteID, op.DataEpoch, cutoff.UnixNano(), input.Limit)
	try.IO(err, platform.CodeInternal, false, "退役索引扫描失败")
	ids := []string{}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return CollectRetiredIndexesResult{}, platform.NormalizeIOError(err, platform.CodeInternal, false, "退役索引扫描失败")
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	try.IO(err, platform.CodeInternal, false, "退役索引扫描失败")
	result := CollectRetiredIndexesResult{}
	for _, id := range ids {
		var refs int
		err = tx.QueryRowContext(work, `SELECT (SELECT COUNT(*) FROM active_indexes WHERE build_id=?)+(SELECT COUNT(*) FROM build_dispatches WHERE build_id=? AND dispatch_state NOT IN ('completed','cancelled'))+(SELECT COUNT(*) FROM model_steps WHERE owner_id=? AND state NOT IN ('completed','failed','cancelled'))`, id, id, id).Scan(&refs)
		try.IO(err, platform.CodeInternal, false, "退役索引引用检查失败")
		if refs != 0 {
			result.Retained++
			continue
		}
		// 全部索引均在本域SQL，不存在额外文件句柄；SQLite保留并发只读快照所需旧页。
		for _, table := range []string{"vectors", "terms", "chunks", "build_sources", "build_dispatches", "build_execution_plans"} {
			_, err = tx.ExecContext(work, "DELETE FROM "+table+" WHERE build_id=?", id)
			try.IO(err, platform.CodeInternal, false, "退役索引删除失败")
		}
		// 已付费完成结果独立保留，供哈希复用；回收索引不删除模型结果或费用未知引用。
		_, err = tx.ExecContext(work, `DELETE FROM builds WHERE build_id=? AND site_id=? AND data_epoch=? AND generation_state='retired'`, id, op.Actor.SiteID, op.DataEpoch)
		try.IO(err, platform.CodeInternal, false, "退役代数删除失败")
		result.Deleted++
	}
	err = tx.Commit()
	try.IO(err, platform.CodeInternal, false, "退役回收提交失败")
	return result, nil
}
