package internal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/apivalidate"
	"nice-wiki/libs/platform/outbox"
	"nice-wiki/libs/platform/try"
)

type StreamProgressInput struct {
	JobID         string `json:"jobId"`
	AfterSequence int64  `json:"afterSequence"`
}
type StreamProgressResult struct{ Stream platform.JSONEventStream }
type progressRow struct {
	seq       int64
	phase     string
	completed int64
	total     int64
	created   sql.NullString
}
type progressRead struct {
	store    *Store
	frame    platform.SSEFrame
	after    int64
	found    bool
	terminal bool
	more     bool
}
type progressStream struct {
	store    *Store
	op       OperationContext
	jobID    string
	actorKey string
	ctx      context.Context
	cancel   context.CancelFunc
	mu       sync.Mutex
	after    int64
	initial  bool
	closed   bool
}

// StreamProgress 打开前核当前具体业务权限和续接范围；不把有限数组伪装成SSE。
func StreamProgress(ctx context.Context, op OperationContext, in StreamProgressInput) (_ StreamProgressResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.Actor.Kind != "admin", platform.CodeForbidden, false, "任务进度仅接受当前后台主体")
	snapshot := try.Value(readProgressFrame(ctx, op, in.JobID, in.AfterSequence, in.AfterSequence == 0))
	store := snapshot.store
	identity, _ := json.Marshal(struct{ Site, Subject string }{op.Actor.SiteID, op.Actor.SubjectID})
	key := platform.HashBytes(identity)
	store.mu.RLock()
	if store.closed {
		store.mu.RUnlock()
		return StreamProgressResult{}, platform.NewError(platform.CodeDependencyUnavailable, true, "任务进度存储已关闭")
	}
	store.progressMu.Lock()
	if store.progressStreams == nil {
		store.progressStreams = make(map[string]int)
	}
	if store.progressStreams[key] >= 10 {
		store.progressMu.Unlock()
		store.mu.RUnlock()
		return StreamProgressResult{}, platform.NewError(platform.CodeRateLimited, false, "当前主体进度连接已满")
	}
	store.progressStreams[key]++
	store.progressMu.Unlock()
	store.mu.RUnlock()
	life, cancel := context.WithCancel(ctx)
	return StreamProgressResult{Stream: &progressStream{store: store, op: op, jobID: in.JobID, actorKey: key, ctx: life, cancel: cancel, after: in.AfterSequence, initial: in.AfterSequence == 0}}, nil
}

// Next 不持SQL事务等待，逐次核当前权限；单帧背压和网络写超时由公共pump负责。
func (stream *progressStream) Next(ctx context.Context) (platform.SSEFrame, error) {
	readCtx, cancel := context.WithCancel(ctx)
	unlink := context.AfterFunc(stream.ctx, cancel)
	defer unlink()
	defer cancel()
	for {
		stream.mu.Lock()
		closed, after, initial := stream.closed, stream.after, stream.initial
		stream.mu.Unlock()
		if closed {
			return platform.SSEFrame{}, io.EOF
		}
		if currentStore() != stream.store {
			_ = stream.Close()
			return platform.SSEFrame{}, platform.NewError(platform.CodeVersionMismatch, false, "任务进度活动句柄已变化")
		}
		snapshot, err := readProgressFrame(readCtx, stream.op, stream.jobID, after, initial)
		if err != nil {
			_ = stream.Close()
			return platform.SSEFrame{}, err
		}
		stream.mu.Lock()
		if stream.closed {
			stream.mu.Unlock()
			return platform.SSEFrame{}, io.EOF
		}
		stream.after = snapshot.after
		if snapshot.found {
			stream.initial = false
		}
		stream.mu.Unlock()
		if snapshot.found {
			return snapshot.frame, nil
		}
		if snapshot.more {
			continue
		}
		if snapshot.terminal {
			_ = stream.Close()
			return platform.SSEFrame{}, io.EOF
		}
		timer := time.NewTimer(time.Second)
		select {
		case <-readCtx.Done():
			timer.Stop()
			_ = stream.Close()
			return platform.SSEFrame{}, readCtx.Err()
		case <-timer.C:
		}
	}
}

func (stream *progressStream) Close() error {
	stream.mu.Lock()
	if stream.closed {
		stream.mu.Unlock()
		return nil
	}
	stream.closed = true
	stream.cancel()
	stream.mu.Unlock()
	stream.store.progressMu.Lock()
	stream.store.progressStreams[stream.actorKey]--
	if stream.store.progressStreams[stream.actorKey] == 0 {
		delete(stream.store.progressStreams, stream.actorKey)
	}
	stream.store.progressMu.Unlock()
	return nil
}

// readProgressFrame 每次最多暂存64行；首次跳过已过保留期的历史，正游标不越过缺失/过期段。
func readProgressFrame(ctx context.Context, op OperationContext, jobID string, after int64, initial bool) (_ progressRead, caught error) {
	defer try.Return(&caught)
	authorized := try.Value(authorizeJobManagement(ctx, op, jobID))
	work := try.Value(beginLeaseOperation(ctx, op, op.DataEpoch))
	defer work.close()
	job := try.Value(work.readJobRecord(ctx, jobID, op.DataEpoch))
	try.RejectIf(job.owner != authorized.owner || job.jobType != authorized.jobType || job.epoch != authorized.epoch, platform.CodeConflict, false, "任务进度授权作用域已变化")
	var latest int64
	try.Map(work.tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq),0) FROM progress WHERE job_id=?`, jobID).Scan(&latest), mapQueueDBError)
	try.RejectIf(after > latest, platform.CodeValidation, false, "进度游标超过已登记水位")
	result := progressRead{store: work.store, after: after, terminal: job.state == "succeeded" || job.state == "cancelled" || job.state == "dead-letter"}
	cutoff := work.now.Add(-7 * 24 * time.Hour)
	rows, err := work.tx.QueryContext(ctx, `SELECT seq,phase,completed_units,total_units,created_at FROM progress WHERE job_id=? AND seq>? ORDER BY seq LIMIT 64`, jobID, result.after)
	try.Map(err, mapQueueDBError)
	batch := make([]progressRow, 0, 64)
	for rows.Next() {
		var row progressRow
		if err := rows.Scan(&row.seq, &row.phase, &row.completed, &row.total, &row.created); err != nil {
			rows.Close()
			return progressRead{}, mapQueueDBError(err)
		}
		batch = append(batch, row)
	}
	err = rows.Err()
	rows.Close()
	try.Map(err, mapQueueDBError)
	if len(batch) == 0 {
		return result, nil
	}
	for _, row := range batch {
		try.RejectIf(!row.created.Valid, platform.CodeIntegrityError, false, "历史进度发生时刻未知")
		created, err := time.Parse(time.RFC3339Nano, row.created.String)
		try.RejectIf(err != nil, platform.CodeIntegrityError, false, "进度发生时刻损坏")
		expired := created.Before(cutoff)
		try.RejectIf(!initial && (row.seq != result.after+1 || expired), platform.CodeValidation, false, "进度续接范围缺失或已超过7天")
		result.after = row.seq
		if expired {
			continue
		}
		payload, _ := json.Marshal(struct {
			JobID          string `json:"jobId"`
			Seq            int64  `json:"seq"`
			Phase          string `json:"phase"`
			CompletedUnits int64  `json:"completedUnits"`
			TotalUnits     int64  `json:"totalUnits"`
		}{jobID, row.seq, row.phase, row.completed, row.total})
		result.frame = platform.SSEFrame{ID: strconv.FormatInt(row.seq, 10), Event: "progress", Data: payload}
		result.found = true
		return result, nil
	}
	result.more = result.after < latest
	return result, nil
}

// NewProgressHandlers 只供统一服务边界装配；pump开始后不再写JSON Problem。
func NewProgressHandlers() map[string]http.Handler {
	return map[string]http.Handler{"streamProgress": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		op, _ := platform.OperationContextFrom(r.Context())
		after, err := bindProgressCursor(r)
		if err != nil {
			writeEventResponse(w, op.RequestID, nil, err, 0)
			return
		}
		result, err := StreamProgress(r.Context(), op, StreamProgressInput{JobID: r.PathValue("jobId"), AfterSequence: after})
		if err != nil {
			writeEventResponse(w, op.RequestID, nil, err, 0)
			return
		}
		_ = apivalidate.ServeJSONEventStream(r.Context(), w, result.Stream)
	})}
}

func bindProgressCursor(r *http.Request) (int64, error) {
	var after int64
	present := false
	values := []string{}
	for _, name := range []string{"afterSequence", "lastEventId"} {
		if entries, ok := r.URL.Query()[name]; ok {
			values = append(values, entries...)
		}
	}
	values = append(values, r.Header.Values("Last-Event-ID")...)
	for _, value := range values {
		parsed, err := strconv.ParseInt(value, 10, 64)
		if err != nil || parsed < 0 || (present && parsed != after) {
			return 0, platform.NewError(platform.CodeValidation, false, "进度续接游标无效或别名冲突")
		}
		after, present = parsed, true
	}
	return after, nil
}

// ProgressTransaction 是HeartbeatJob已经核对owner、epoch与fence的业务事务。
type ProgressTransaction = sql.Tx

// ProgressCheckpoint 只允许安全阶段代码和计数，不能携带正文或模型输出。
type ProgressCheckpoint struct {
	CheckpointKey  platform.Identifier `json:"checkpointKey"`
	Phase          string              `json:"phase"`
	CompletedUnits int64               `json:"completedUnits"`
	TotalUnits     int64               `json:"totalUnits"`
}

type AppendProgressInput struct {
	JobID platform.Identifier
	ProgressCheckpoint
}

type AppendProgressResult struct{ Seq platform.Revision }

// AppendProgress 在调用方已验租约的同一事务内分配seq并保存安全进度与outbox。
func AppendProgress(ctx context.Context, op OperationContext, tx *ProgressTransaction, in AppendProgressInput) (_ AppendProgressResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(in.CompletedUnits > in.TotalUnits, platform.CodeValidation, false, "进度完成数量不能超过总数量")
	request, _ := json.Marshal(in.ProgressCheckpoint)
	hash := platform.HashBytes(request)
	var existingHash string
	var seq int64
	err := tx.QueryRowContext(ctx, `SELECT input_hash,seq FROM progress WHERE job_id=? AND checkpoint_key=?`, in.JobID, in.CheckpointKey).Scan(&existingHash, &seq)
	if err == nil {
		try.RejectIf(existingHash != hash, platform.CodeConflict, false, "进度检查点已绑定不同输入")
		return AppendProgressResult{Seq: seq}, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return AppendProgressResult{}, mapQueueDBError(err)
	}
	var completed int64
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq),0),COALESCE(MAX(CASE WHEN phase=? THEN completed_units END),0)
		FROM progress WHERE job_id=?`, in.Phase, in.JobID).Scan(&seq, &completed)
	try.Map(err, mapQueueDBError)
	try.RejectIf(in.CompletedUnits < completed, platform.CodeConflict, false, "同阶段进度不能倒退")
	seq++
	at := platform.Now()
	_, err = tx.ExecContext(ctx, `INSERT INTO progress(job_id,seq,phase,completed_units,total_units,safe_message_code,checkpoint_key,input_hash,created_at)
		VALUES(?,?,?,?,?,?,?,?,?)`, in.JobID, seq, in.Phase, in.CompletedUnits, in.TotalUnits, in.Phase, in.CheckpointKey, hash, at)
	try.Map(err, mapQueueDBError)
	payload, err := json.Marshal(struct {
		JobID          platform.Identifier `json:"jobId"`
		Seq            int64               `json:"seq"`
		Phase          string              `json:"phase"`
		CompletedUnits int64               `json:"completedUnits"`
		TotalUnits     int64               `json:"totalUnits"`
	}{in.JobID, seq, in.Phase, in.CompletedUnits, in.TotalUnits})
	try.RejectIf(err != nil, platform.CodeInternal, false, "任务进度事件编码失败")
	try.Check(outbox.EnqueueEvent(tx, platform.EventEnvelope{EventID: platform.NewIdentifier(), EventType: "jobs.job-progress.v1", EventVersion: 1,
		Producer: "jobs", SubjectID: in.JobID, Revision: seq, OccurredAt: at, DataEpoch: op.DataEpoch, Payload: payload}))
	return AppendProgressResult{Seq: seq}, nil
}
