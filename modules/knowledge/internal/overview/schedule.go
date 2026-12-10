package overview

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/maintenance"
	"nice-wiki/modules/knowledge/internal/card"
	indexer "nice-wiki/modules/knowledge/internal/index"
)

const checkEvery = 30 * time.Minute

// RequestRefresh 在发布事件或管理员请求的事务里推进最新代数。
func RequestRefresh(ctx context.Context, tx *sql.Tx, op OperationContext) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO site_overview(site_id,data_epoch,input_hash,overview,overview_en,updated_at,checked_at,source_tree_hash,requested_generation)
		VALUES(?,?,'','','','','','',1) ON CONFLICT(site_id,data_epoch) DO UPDATE SET requested_generation=site_overview.requested_generation+1`,
		op.Actor.SiteID, op.DataEpoch)
	return platform.NormalizeIOError(err, platform.CodeInternal, false, "索引重算请求不可写")
}

type refreshState struct {
	requested int64
	completed int64
	checkedAt time.Time
}

func readRefreshState(ctx context.Context, db *sql.DB, op OperationContext) (refreshState, error) {
	var state refreshState
	var checked string
	err := db.QueryRowContext(ctx, `SELECT requested_generation,completed_generation,checked_at FROM site_overview WHERE site_id=? AND data_epoch=?`,
		op.Actor.SiteID, op.DataEpoch).Scan(&state.requested, &state.completed, &checked)
	if errors.Is(err, sql.ErrNoRows) {
		return state, nil
	}
	if err != nil {
		return state, platform.NormalizeIOError(err, platform.CodeInternal, false, "索引重算水位不可读")
	}
	state.checkedAt, _ = time.Parse(time.RFC3339Nano, checked)
	return state, nil
}

// checkTree 只给公开树实际变动补一个请求。已有发布任务时由它读取最新目录。
func checkTree(ctx context.Context, op OperationContext, runtime indexer.Runtime) error {
	nodes, err := card.PublishedTree(ctx, op, runtime)
	if err != nil {
		return err
	}
	hash := publicTreeHash(nodes)
	work, tx, cancel, err := indexer.BeginIndexWrite(ctx, op)
	if err != nil {
		return err
	}
	defer cancel()
	defer tx.Rollback()
	_, err = tx.ExecContext(work, `INSERT INTO site_overview(site_id,data_epoch,input_hash,overview,overview_en,updated_at,checked_at,source_tree_hash,requested_generation)
		VALUES(?,?,'','','','',?,'',1) ON CONFLICT(site_id,data_epoch) DO UPDATE SET checked_at=excluded.checked_at,
		requested_generation=site_overview.requested_generation+CASE
			WHEN site_overview.requested_generation=site_overview.completed_generation
			AND site_overview.source_tree_hash<>? AND site_overview.attempted_tree_hash<>? THEN 1 ELSE 0 END`,
		op.Actor.SiteID, op.DataEpoch, platform.Now(), hash, hash)
	if err != nil {
		return platform.NormalizeIOError(err, platform.CodeInternal, false, "索引检查水位不可写")
	}
	return platform.NormalizeIOError(tx.Commit(), platform.CodeInternal, false, "索引检查水位提交失败")
}

type refreshRun struct {
	generation int64
	cancel     context.CancelFunc
	done       chan struct{}
}

// Runner 由单个站点后台循环驱动。更新的持久请求到达时终止旧计算，等待其退出再启动最新一代。
type Runner struct{ active *refreshRun }

func (r *Runner) Tick(ctx context.Context, op OperationContext) error {
	runtime, err := indexer.RuntimeFromContext(ctx)
	if err != nil {
		return err
	}
	state, err := readRefreshState(ctx, runtime.DB, op)
	if err != nil {
		return err
	}
	if r.active != nil {
		select {
		case <-r.active.done:
			r.active = nil
		default:
			if r.active.generation != state.requested {
				r.active.cancel()
			}
			return nil
		}
	}
	if state.requested == state.completed {
		if time.Since(state.checkedAt) >= checkEvery {
			return checkTree(ctx, op, runtime)
		}
		return nil
	}
	// 短轮询窗口随本次 Tick 结束。任务的计算期限与最终写入窗口各自管理。
	work, cancel := context.WithCancel(context.WithoutCancel(ctx))
	run := &refreshRun{generation: state.requested, cancel: cancel, done: make(chan struct{})}
	r.active = run
	go func() {
		defer close(run.done)
		defer cancel()
		runRefresh(work, backgroundOperation(op), run.generation)
	}()
	return nil
}

func (r *Runner) Close() {
	if r.active != nil {
		r.active.cancel()
		<-r.active.done
	}
}

func runRefresh(ctx context.Context, op OperationContext, generation int64) {
	work, cancel := context.WithTimeout(platform.WithOperationContext(ctx, op), 30*time.Minute)
	treeHash, result, failure := refresh(work, op)
	cancel()
	if ctx.Err() != nil {
		return
	}
	finishOp := backgroundOperation(op)
	finish, stop := context.WithTimeout(platform.WithOperationContext(ctx, finishOp), 15*time.Second)
	defer stop()
	applied, err := finishRefresh(finish, finishOp, generation, treeHash, result)
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		maintenance.Report(op, maintenance.FromError("knowledge", "refresh-overview", op.Actor.SiteID, err))
	} else if applied && failure != nil {
		maintenance.Report(op, maintenance.FromError("knowledge", "refresh-overview", op.Actor.SiteID, failure))
	}
}
