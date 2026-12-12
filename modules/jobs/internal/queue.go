// Package internal 提供 jobs 域的任务队列持久化规则。
// 任务只保存不可变对象引用，不读取或复制所属服务的对象正文。
package internal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	_ "modernc.org/sqlite" // 注册无CGO的 sqlite 驱动。

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/maintenance"
	"nice-wiki/libs/platform/outbox"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/jobs/internal/gen"
	jobsmigrations "nice-wiki/modules/jobs/migrations"
)

const (
	databaseName    = "jobs.db"
	maxDedupeRunes  = 8192
	jobStateQueued  = "queued"
	jobEventType    = "jobs.job-state-changed.v1"
	jobEventVersion = 1
)

// CreateJobInput 是内部任务提交合同；HTTP层的 dataEpoch 来自可信操作上下文，
// 不从浏览器请求正文读取。
type CreateJobInput struct {
	Trigger, TargetLanguage string
	Owner                   string
	Type                    string
	InputRef                ObjectRef
	DedupeKey               string
	DataEpoch               platform.Identifier
	NotBefore               *time.Time
}

// CreateJobResult 复用生成的成功响应类型，确保 AcceptedJob 与 OpenAPI 一致。
type CreateJobResult = gen.CreateJobResult

// SiteIDProvider 只在真实服务读取或恢复任务需要站点作用域时读取当前
// site-config 权威，不在启动阶段把未初始化站点当作已就绪。
type SiteIDProvider func(context.Context, platform.Identifier) (string, error)

// Store 是 jobs active 区数据库句柄。单连接保证短写事务串行执行；
// outbox 与任务状态使用同一个 SQLite 事务。
type Store struct {
	db               *sql.DB
	mu               sync.RWMutex
	siteID           SiteIDProvider
	closed           bool
	admission        *lifecycle.Admission
	identity         *gen.IdentityClient
	recovery         OwnerRecoveryChecker
	progressMu       sync.Mutex
	progressStreams  map[string]int
	eventMu          sync.Mutex
	eventStreams     map[string]int
	journalRecovered bool
}

var activeQueue struct {
	sync.RWMutex
	store *Store
}

// InstallStore 将启动阶段打开的本域存储安装为当前任务入口使用的存储。
// 装配完整 handler 前不会调用 CreateJob，因此不会用空存储伪造服务就绪。
func InstallStore(store *Store, admission *lifecycle.Admission, identity *gen.IdentityClient, recovery OwnerRecoveryChecker, siteID SiteIDProvider) {
	store.siteID = siteID
	store.recovery = recovery
	store.identity = identity
	store.admission = admission
	activeQueue.Lock()
	activeQueue.store = store
	activeQueue.Unlock()
}

func currentStore() *Store {
	activeQueue.RLock()
	defer activeQueue.RUnlock()
	return activeQueue.store
}

// OpenDatabase 打开 active/jobs.db，执行本域迁移并建立 platform outbox 表。
// dataRoot 只能是绝对路径；控制区不在本函数内替换或恢复。
func OpenDatabase(dataRoot string) (_ *Store, caught error) {
	defer try.Return(&caught)
	try.RejectIf(dataRoot == "" || !filepath.IsAbs(dataRoot), platform.CodeValidation, false, "数据根必须为绝对路径")
	activeRoot := filepath.Join(dataRoot, "active")
	try.RejectIf(os.MkdirAll(activeRoot, 0o700) != nil, platform.CodeInternal, false, "建立任务数据目录失败")

	dsn := "file:" + filepath.Join(activeRoot, databaseName) +
		"?_pragma=journal_mode(WAL)" +
		"&_pragma=foreign_keys(ON)" +
		"&_pragma=busy_timeout(3000)"
	db, err := sql.Open("sqlite", dsn)
	try.RejectIf(err != nil, platform.CodeInternal, false, "打开任务数据库失败")
	db.SetMaxOpenConns(1)
	store := &Store{db: db}
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, platform.NewError(platform.CodeIntegrityError, false, "任务数据库不可用")
	}
	if err := store.runMigrations(); err != nil {
		_ = db.Close()
		return nil, err
	}
	store.journalRecovered = true
	return store, nil
}

// Close 关闭数据库并清除当前全局安装，重复关闭安全。
func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.mu.Unlock()

	activeQueue.Lock()
	if activeQueue.store == s {
		activeQueue.store = nil
	}
	activeQueue.Unlock()
	if err := s.db.Close(); err != nil {
		return platform.NewError(platform.CodeInternal, false, "关闭任务数据库失败")
	}
	return nil
}

// CreateJob 按 owner、代次和去重键原子提交任务及初始状态事件。
// 同输入哈希的重复提交复用原任务；同去重键但输入不同返回 CONFLICT。
func CreateJob(ctx context.Context, op OperationContext, in CreateJobInput) (_ CreateJobResult, caught error) {
	defer try.Return(&caught)
	try.Check(contextError(ctx))
	try.Check(validateCreateJobInput(ctx, op, in))

	store := currentStore()
	try.RejectIf(store == nil, platform.CodeDependencyUnavailable, true, "任务存储尚未装配")
	result := try.Value(store.createJob(ctx, op, in))
	return result, nil
}

func validateCreateJobInput(ctx context.Context, op OperationContext, in CreateJobInput) error {
	if !platform.ValidIdentifier(op.OperationID) {
		return invalidJob()
	}
	if !utf8.ValidString(in.DedupeKey) || utf8.RuneCountInString(in.DedupeKey) < 1 || utf8.RuneCountInString(in.DedupeKey) > maxDedupeRunes {
		return invalidJob()
	}
	_, err := ValidateJobSpec(ctx, op, ValidateJobSpecInput{
		Owner:     in.Owner,
		Type:      in.Type,
		InputRef:  in.InputRef,
		DataEpoch: in.DataEpoch,
	})
	return err
}

func (s *Store) createJob(ctx context.Context, op OperationContext, in CreateJobInput) (_ CreateJobResult, caught error) {
	defer try.Return(&caught)
	inputHash, inputRefJSON := try.Pair(hashCreateJobInput(in))
	work := try.Value(beginLeaseOperation(ctx, op, in.DataEpoch))
	defer work.close()
	tx := work.tx
	rollback := func(cause error) (CreateJobResult, error) {
		_ = tx.Rollback()
		return CreateJobResult{}, cause
	}

	existing, found, err := findByDedupe(ctx, tx, in.Owner, in.DataEpoch, in.DedupeKey)
	if err != nil {
		return rollback(mapQueueDBError(err))
	}
	if found {
		if existing.InputHash != inputHash {
			return rollback(platform.NewError(platform.CodeConflict, false, "任务去重键已绑定不同输入"))
		}
		// 展示上下文不改变不可变业务输入的幂等身份；旧任务可补充确知的来源。
		if in.Trigger != "" {
			if _, err := tx.ExecContext(ctx, `UPDATE jobs SET trigger_event=CASE WHEN trigger_event='' THEN ? ELSE trigger_event END,target_language=CASE WHEN target_language='' THEN ? ELSE target_language END WHERE job_id=?`, in.Trigger, in.TargetLanguage, existing.JobID); err != nil {
				return rollback(mapQueueDBError(err))
			}
		}
		try.Map(tx.Commit(), mapQueueDBError)
		return acceptedJob(existing.JobID, existing.OperationID), nil
	}

	jobID := platform.NewIdentifier()
	jobRevision := int64(1)
	operationID := op.OperationID
	now := platform.Now()
	notBefore := now
	if in.NotBefore != nil {
		notBefore = in.NotBefore.UTC().Format(time.RFC3339Nano)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO jobs (
			job_id, operation_id, root_operation_id, owner, type, immutable_input_ref, input_hash,
			dedupe_key, state, attempt, not_before, data_epoch, revision,
			created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?, ?, ?, ?)`,
		jobID, operationID, op.RootOperationID, in.Owner, in.Type, inputRefJSON, inputHash,
		in.DedupeKey, jobStateQueued, notBefore, in.DataEpoch, jobRevision, now, now); err != nil {
		if isUniqueConstraint(err) {
			existing, found, lookupErr := findByDedupe(ctx, tx, in.Owner, in.DataEpoch, in.DedupeKey)
			if lookupErr != nil {
				return rollback(mapQueueDBError(lookupErr))
			}
			if found && existing.InputHash == inputHash {
				try.Map(tx.Commit(), mapQueueDBError)
				return acceptedJob(existing.JobID, existing.OperationID), nil
			}
			return rollback(platform.NewError(platform.CodeConflict, false, "任务去重键已绑定不同输入"))
		}
		return rollback(mapQueueDBError(err))
	}

	if _, err := tx.ExecContext(ctx, `UPDATE jobs SET trigger_event=?,target_language=? WHERE job_id=?`, in.Trigger, in.TargetLanguage, jobID); err != nil {
		return rollback(mapQueueDBError(err))
	}
	payload, err := json.Marshal(jobStateChangedPayload{
		JobID:       jobID,
		State:       jobStateQueued,
		JobRevision: jobRevision,
		Owner:       in.Owner,
	})
	if err != nil {
		return rollback(platform.NewError(platform.CodeInternal, false, "任务状态事件编码失败"))
	}
	event := platform.EventEnvelope{
		EventID:      platform.NewIdentifier(),
		EventType:    jobEventType,
		EventVersion: jobEventVersion,
		Producer:     "jobs",
		SubjectID:    jobID,
		Revision:     jobRevision,
		OccurredAt:   now,
		DataEpoch:    in.DataEpoch,
		Payload:      payload,
	}
	if err := outbox.EnqueueEvent(tx, event); err != nil {
		return rollback(err)
	}
	try.Map(tx.Commit(), mapQueueDBError)
	return acceptedJob(jobID, operationID), nil
}

type storedJob struct {
	JobID       platform.Identifier
	OperationID platform.Identifier
	InputHash   platform.Hash
}

func findByDedupe(ctx context.Context, tx *sql.Tx, owner, epoch, dedupeKey string) (storedJob, bool, error) {
	var job storedJob
	err := tx.QueryRowContext(ctx, `
		SELECT job_id, operation_id, input_hash
		FROM jobs
		WHERE owner = ? AND data_epoch = ? AND dedupe_key = ?`,
		owner, epoch, dedupeKey).Scan(&job.JobID, &job.OperationID, &job.InputHash)
	if errors.Is(err, sql.ErrNoRows) {
		return storedJob{}, false, nil
	}
	if err != nil {
		return storedJob{}, false, err
	}
	return job, true, nil
}

func hashCreateJobInput(in CreateJobInput) (_ platform.Hash, _ []byte, caught error) {
	defer try.Return(&caught)
	inputRefJSON, err := json.Marshal(in.InputRef)
	try.RejectIf(err != nil, platform.CodeValidation, false, "任务引用不可编码")
	var notBefore *string
	if in.NotBefore != nil {
		value := in.NotBefore.UTC().Format(time.RFC3339Nano)
		notBefore = &value
	}
	canonical, err := json.Marshal(struct {
		Owner     string    `json:"owner"`
		Type      string    `json:"type"`
		InputRef  ObjectRef `json:"inputRef"`
		DedupeKey string    `json:"dedupeKey"`
		DataEpoch string    `json:"dataEpoch"`
		NotBefore *string   `json:"notBefore,omitempty"`
	}{in.Owner, in.Type, in.InputRef, in.DedupeKey, in.DataEpoch, notBefore})
	try.RejectIf(err != nil, platform.CodeValidation, false, "任务输入不可编码")
	return platform.HashBytes(canonical), inputRefJSON, nil
}

// NewQueueHandlers只做已通过统一边界的请求绑定，不以本组映射冒充完整服务。
func NewQueueHandlers() map[string]http.Handler {
	return map[string]http.Handler{
		"readJob": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			op, _ := platform.OperationContextFrom(r.Context())
			result, err := ReadJob(r.Context(), op, ReadJobInput{JobID: r.PathValue("jobId"), Actor: op.Actor, DataEpoch: op.DataEpoch})
			writeEventResponse(w, op.RequestID, result, err, http.StatusOK)
		}),
		"createJob": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			op, _ := platform.OperationContextFrom(r.Context())
			var input gen.CreateJobRequestBody
			if json.NewDecoder(r.Body).Decode(&input) != nil {
				writeEventResponse(w, op.RequestID, nil, platform.NewError(platform.CodeValidation, false, "任务提交请求绑定失败"), 0)
				return
			}
			result, err := CreateJob(r.Context(), op, CreateJobInput{
				Owner: input.Owner, Type: input.Type, InputRef: input.InputRef,
				DedupeKey: input.DedupeKey, DataEpoch: op.DataEpoch, NotBefore: input.NotBefore, Trigger: jobMetadataText(input.Trigger), TargetLanguage: jobMetadataText(input.TargetLanguage),
			})
			writeEventResponse(w, op.RequestID, result, err, http.StatusAccepted)
		}),
	}
}

type jobStateChangedPayload struct {
	JobID       platform.Identifier `json:"jobId"`
	State       string              `json:"state"`
	JobRevision platform.Revision   `json:"jobRevision"`
	Owner       string              `json:"owner"`
}

func acceptedJob(jobID, operationID platform.Identifier) CreateJobResult {
	return CreateJobResult{Job: gen.AcceptedJob{
		JobId:       jobID,
		OperationId: operationID,
		State:       jobStateQueued,
	}}
}

// runMigrations 按编号升序执行 migrations/ 内嵌的只追加迁移。首个迁移自建
// schema_migrations；数据库出现迁移集之外或名称不符的版本时拒绝启动。
func (s *Store) runMigrations() (caught error) {
	defer try.Return(&caught)
	all, err := jobsmigrations.All()
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "任务迁移集不合法")
	applied := map[int64]string{}
	rows, err := s.db.Query(`SELECT version, name FROM schema_migrations`)
	if err != nil {
		try.RejectIf(!strings.Contains(err.Error(), "no such table"), platform.CodeIntegrityError, false, "读取任务迁移记录失败")
	} else {
		for rows.Next() {
			var version int64
			var name string
			if err := rows.Scan(&version, &name); err != nil {
				_ = rows.Close()
				return platform.NewError(platform.CodeIntegrityError, false, "任务迁移记录损坏")
			}
			applied[version] = name
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return platform.NewError(platform.CodeIntegrityError, false, "读取任务迁移记录失败")
		}
		_ = rows.Close()
	}
	for version, name := range applied {
		try.RejectIf(version < 1 || version > int64(len(all)) || all[version-1].Name != name, platform.CodeIntegrityError, false, "任务迁移版本未知")
	}
	try.Check(outbox.EnsureSchema(context.Background(), s.db))
	for _, migration := range all {
		if _, ok := applied[migration.Version]; ok {
			continue
		}
		tx, err := s.db.Begin()
		try.RejectIf(err != nil, platform.CodeInternal, true, "开始任务迁移事务失败")
		if _, err := tx.Exec(migration.SQL); err != nil {
			_ = tx.Rollback()
			return platform.NewError(platform.CodeIntegrityError, false, "执行任务迁移失败")
		}
		if _, err := tx.Exec(`INSERT INTO schema_migrations (version, name, applied_at) VALUES (?, ?, ?)`,
			migration.Version, migration.Name, platform.Now()); err != nil {
			_ = tx.Rollback()
			return platform.NewError(platform.CodeInternal, false, "登记任务迁移失败")
		}
		try.RejectIf(tx.Commit() != nil, platform.CodeInternal, false, "提交任务迁移失败")
	}
	return nil
}

func mapQueueDBError(err error) (caught error) {
	defer try.Return(&caught)
	if err == nil {
		return nil
	}
	try.RejectIf(errors.Is(err, context.Canceled), platform.CodeCancelled, true, "任务提交已取消")
	try.RejectIf(errors.Is(err, context.DeadlineExceeded), platform.CodeDeadlineExceeded, true, "任务提交已超过截止时间")
	try.RejectIf(isBusyError(err), platform.CodeLocked, true, "任务数据库暂时被占用")
	return platform.NewError(platform.CodeInternal, true, "任务持久化失败")
}

func isUniqueConstraint(err error) bool {
	return err != nil && strings.Contains(strings.ToUpper(err.Error()), "UNIQUE CONSTRAINT")
}

func isBusyError(err error) bool {
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "database is locked") || strings.Contains(message, "busy")
}

// FailJob 在owner已经落到持久安全点后确认失败；不把超时等同没有费用。
type FailJobInput struct {
	JobID          platform.Identifier `json:"jobId"`
	WorkerID       string              `json:"workerId"`
	FencingToken   int64               `json:"fencingToken"`
	ErrorCode      string              `json:"errorCode"`
	PaidResultRefs []string            `json:"paidResultRefs,omitempty"`
	DataEpoch      platform.Identifier `json:"dataEpoch"`
}

type FailJobResult struct {
	State   string     `json:"state"`
	RetryAt *time.Time `json:"retryAt,omitempty"`
}

func FailJob(ctx context.Context, op OperationContext, in FailJobInput) (_ FailJobResult, caught error) {
	defer try.Return(&caught)
	work := try.Value(beginLeaseOperation(ctx, op, in.DataEpoch))
	defer work.close()
	job := try.Value(work.readJobRecord(ctx, in.JobID, in.DataEpoch))
	leaseInput := StartJobInput{JobID: in.JobID, WorkerID: in.WorkerID, FencingToken: in.FencingToken, DataEpoch: in.DataEpoch}
	request, _ := json.Marshal(in)
	var result FailJobResult
	found := try.Value(work.terminalReplay(ctx, op, job, leaseInput, "fail", request, &result))
	if found {
		return result, nil
	}
	lease := try.Value(work.readLease(ctx, op, leaseInput))
	if lease.state != "running" && lease.state != "cancel-requested" {
		return FailJobResult{}, leaseLost()
	}
	failure := try.Value(ClassifyFailure(ctx, op, ClassifyFailureInput{ErrorCode: in.ErrorCode, Attempt: job.attempt, CancelRequested: job.cancelRequested}))
	result.State = failure.TerminalState
	if failure.TerminalState == "cancelled" {
		_, err := ConfirmCancelled(ctx, op, work, ConfirmCancelledInput{JobID: in.JobID, WorkerID: in.WorkerID, FencingToken: in.FencingToken, ResultRefs: in.PaidResultRefs, DataEpoch: in.DataEpoch})
		try.Check(err)
	} else {
		try.Check(work.mergePaidResults(ctx, in.JobID, in.PaidResultRefs, nil))
		try.Check(work.finishJob(ctx, job, result.State, result.RetryAt, in.ErrorCode))
		if result.State == "orphan" {
			if _, err := work.tx.ExecContext(ctx, `INSERT INTO job_orphans(job_id,expired_fence,worker_id,next_check_at) VALUES(?,?,?,?)`,
				job.id, in.FencingToken, in.WorkerID, work.now.Format(time.RFC3339Nano)); err != nil {
				return FailJobResult{}, mapQueueDBError(err)
			}
		}
	}
	try.Check(work.saveTerminal(ctx, op, leaseInput, "fail", request, result))
	try.Map(work.tx.Commit(), mapQueueDBError)
	if result.State == "dead-letter" {
		reportJobFailure(op, job, in.ErrorCode)
	}
	return result, nil
}

func reportJobFailure(op OperationContext, job jobRecord, code string) {
	details, _ := json.Marshal(map[string]any{"jobId": job.id, "owner": job.owner, "jobType": job.jobType, "attempt": job.attempt})
	maintenance.Report(op, maintenance.Fault{Module: job.owner, Operation: job.jobType, Subject: job.id,
		Code: code, Summary: "后台任务执行失败", Details: details})
}

func jobMetadataText(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func (s *Store) ReadReadinessEvidence(runtime platform.RuntimeView, initialized bool) (_ bool, _ bool, _ bool, caught error) {
	defer try.Return(&caught)
	try.RejectIf(s == nil, platform.CodeDependencyUnavailable, true, "本域journal尚未完成恢复")
	s.mu.RLock()
	closed, recovered := s.closed, s.journalRecovered
	s.mu.RUnlock()
	try.RejectIf(closed || !recovered, platform.CodeDependencyUnavailable, true, "本域journal尚未完成恢复")
	try.RejectIf(runtime.Phase != platform.PhaseRunning || runtime.Maintenance || runtime.BarrierID != "", platform.CodeLocked, true, "站点维护中，任务服务未就绪")
	return true, false, initialized, nil
}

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
