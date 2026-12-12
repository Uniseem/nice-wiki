package build

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/outbox"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/knowledge/internal/admin"
	"nice-wiki/modules/knowledge/internal/gen"
	indexer "nice-wiki/modules/knowledge/internal/index"
)

type CreateBuildInput = gen.CreateBuildInput
type CreateBuildResult = gen.CreateBuildResult

type BuildJobInput struct {
	BuildID  string                   `json:"buildId"`
	Document gen.PublishedRevisionRef `json:"document"`
	Config   gen.IndexConfig          `json:"config"`
}

// CreateBuild 确认当前公开修订后持久接受构建；待派发意图与原回执同事务。
func CreateBuild(ctx context.Context, op OperationContext, input CreateBuildInput) (_ CreateBuildResult, caught error) {
	defer try.Return(&caught)
	try.Check(admin.AuthorizeAdmin(op))
	runtime := try.Value(indexer.RuntimeFromContext(ctx))
	read, err := runtime.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	try.IO(err, platform.CodeInternal, false, "构建原回执读取失败")
	var original CreateBuildResult
	found, err := indexer.ReadOperationReceipt(ctx, read, op, "CreateBuild", input.IdempotencyKey, input, &original)
	_ = read.Rollback()
	try.Check(err)
	if found {
		return original, nil
	}
	try.RejectIf(runtime.Content == nil || runtime.ValidatePublicationResult == nil, platform.CodeDependencyUnavailable, false, "发布权威未装配")
	observed, visibility, err := indexer.ValidatePublication(ctx, op, runtime.Content, runtime.ValidatePublicationResult, input.Document)
	try.Check(err)
	work, tx, cancel, err := indexer.BeginIndexWrite(ctx, op)
	try.Check(err)
	defer cancel()
	defer tx.Rollback()
	found, err = indexer.ReadOperationReceipt(work, tx, op, "CreateBuild", input.IdempotencyKey, input, &original)
	try.Check(err)
	if found {
		return original, nil
	}
	try.RejectIf(time.Since(observed) > time.Second, platform.CodeStaleResult, false, "构建创建前权威证明已过期")
	config, err := indexer.ReadConfig(work, tx, op)
	try.Check(err)
	try.RejectIf(!config.Enabled, platform.CodeValidation, false, "知识入库未启用")
	var known int
	var withdrawn int
	err = tx.QueryRowContext(work, `SELECT visibility_revision,withdrawn FROM document_watermarks WHERE site_id=? AND data_epoch=? AND document_id=?`, op.Actor.SiteID, op.DataEpoch, input.Document.DocumentId).Scan(&known, &withdrawn)
	if err != nil && err != sql.ErrNoRows {
		return CreateBuildResult{}, platform.NormalizeIOError(err, platform.CodeInternal, false, "发布水位读取失败")
	}
	try.RejectIf(known > visibility || (known == visibility && withdrawn != 0), platform.CodeStaleResult, false, "发布证明已被本域撤回水位替代")
	build, err := QueueBuild(work, tx, op, config, input.Document, input.Force)
	try.Check(err)
	result := CreateBuildResult{Build: build}
	err = indexer.SaveOperationReceipt(work, tx, op, "CreateBuild", input.IdempotencyKey, input, result)
	try.Check(err)
	_, err = tx.ExecContext(work, `INSERT INTO document_watermarks(site_id,data_epoch,document_id,visibility_revision,withdrawn) VALUES(?,?,?,?,0) ON CONFLICT(site_id,data_epoch,document_id) DO UPDATE SET visibility_revision=excluded.visibility_revision,withdrawn=0 WHERE document_watermarks.visibility_revision<=excluded.visibility_revision`, op.Actor.SiteID, op.DataEpoch, input.Document.DocumentId, visibility)
	try.IO(err, platform.CodeInternal, false, "发布创建水位保存失败")
	err = tx.Commit()
	try.IO(err, platform.CodeInternal, false, "构建接受提交失败")
	// 202只表示本域持久接受；jobs不可达时意图仍在，由恢复批次继续同一去重键。
	_ = DispatchBuild(ctx, op, build.BuildId)
	return result, nil
}

// QueueBuild 只在已授权创建或已验原事件的外层事务使用，不直接调用jobs。
func QueueBuild(ctx context.Context, tx *sql.Tx, op OperationContext, config gen.IndexConfig, document gen.PublishedRevisionRef, force bool) (_ gen.IndexBuild, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.CostClass != platform.CostClassBackground, platform.CodeForbidden, false, "入库仅允许可信后台费用类别")
	documentRaw, _ := platform.CanonicalJSON(document)
	spaceRaw, _ := platform.CanonicalJSON(config.Space)
	if !force {
		// 只复用排队、进行中或已生效的构建；失败、取消、被替换的没有可复用的成果，重新排队。
		var id string
		err := tx.QueryRowContext(ctx, `SELECT build_id FROM builds WHERE site_id=? AND data_epoch=? AND document_id=? AND space_id=? AND document_json=? AND state NOT IN ('failed','cancelled','superseded') ORDER BY generation DESC LIMIT 1`, op.Actor.SiteID, op.DataEpoch, document.DocumentId, config.Space.SpaceId, documentRaw).Scan(&id)
		if err == nil {
			record := try.Value(indexer.ReadBuildRecord(ctx, tx, op, id))
			return record.Build, nil
		}
		if err != sql.ErrNoRows {
			return gen.IndexBuild{}, platform.NormalizeIOError(err, platform.CodeInternal, false, "构建去重读取失败")
		}
	}
	runtime, err := indexer.RuntimeFromContext(ctx)
	try.Check(err)
	err = indexer.EnsureBuildDiskBudget(runtime.DataRoot)
	try.Check(err)
	if _, err := tx.ExecContext(ctx, `INSERT INTO generation_watermarks(site_id,data_epoch,document_id,space_id,generation) SELECT ?,?,?,?,COALESCE(MAX(generation),0) FROM builds WHERE site_id=? AND data_epoch=? AND document_id=? AND space_id=? ON CONFLICT(site_id,data_epoch,document_id,space_id) DO NOTHING`, op.Actor.SiteID, op.DataEpoch, document.DocumentId, config.Space.SpaceId, op.Actor.SiteID, op.DataEpoch, document.DocumentId, config.Space.SpaceId); err != nil {
		return gen.IndexBuild{}, platform.NormalizeIOError(err, platform.CodeInternal, false, "构建代数高水位建立失败")
	}
	var generation int
	try.IO(tx.QueryRowContext(ctx, `SELECT generation FROM generation_watermarks WHERE site_id=? AND data_epoch=? AND document_id=? AND space_id=?`, op.Actor.SiteID, op.DataEpoch, document.DocumentId, config.Space.SpaceId).Scan(&generation), platform.CodeInternal, false, "构建代数读取失败")
	try.RejectIf(generation == 9007199254740991, platform.CodeVersionMismatch, false, "构建代数已达上限")
	generation++
	if _, err := tx.ExecContext(ctx, `UPDATE generation_watermarks SET generation=? WHERE site_id=? AND data_epoch=? AND document_id=? AND space_id=?`, generation, op.Actor.SiteID, op.DataEpoch, document.DocumentId, config.Space.SpaceId); err != nil {
		return gen.IndexBuild{}, platform.NormalizeIOError(err, platform.CodeInternal, false, "构建代数保存失败")
	}
	result := gen.IndexBuild{BuildId: platform.NewIdentifier(), Document: document, Space: config.Space, State: gen.IndexBuildState("queued"), Generation: generation, CompletedChunks: 0, TotalChunks: 0}
	configRaw, _ := platform.CanonicalJSON(config)
	_, err = tx.ExecContext(ctx, `INSERT INTO builds(build_id,site_id,data_epoch,document_id,document_json,space_json,space_id,language,embedding_profile_id,state,generation,config_json,created_at,workflow_version) VALUES(?,?,?,?,?,?,?,?,?,'queued',?,?,?,1)`, result.BuildId, op.Actor.SiteID, op.DataEpoch, document.DocumentId, documentRaw, spaceRaw, config.Space.SpaceId, config.Language, config.EmbeddingProfileId, generation, configRaw, platform.Now())
	try.IO(err, platform.CodeInternal, false, "构建记录创建失败")
	payload, _ := platform.CanonicalJSON(BuildJobInput{result.BuildId, document, config})
	ref := platform.ObjectRef{Owner: "knowledge", ObjectID: result.BuildId, Version: int64(generation), SHA256: platform.HashBytes(payload), MediaType: "application/json", ByteSize: int64(len(payload))}
	refRaw, _ := json.Marshal(ref)
	// 持久批准只存元数据，不存portal委托证明、cookie或模型凭证；worker稍后从本域事实建立服务身份。
	durable := op
	durable.LoginNetworkScopes = nil
	durable.NetworkBudgetScopes = nil
	durable.Deadline = time.Now().UTC().Add(30 * time.Minute).Format(time.RFC3339Nano)
	dedupe := "knowledge.build." + result.BuildId
	// jobs 以幂等键作为任务的操作号，持久批准里的操作号必须与之相同，领取时才对得上。
	durable.OperationID = dedupe
	operationRaw, _ := json.Marshal(durable)
	_, err = tx.ExecContext(ctx, `INSERT INTO build_dispatches(build_id,input_json,input_ref_json,operation_json,dedupe_key,created_at,updated_at) VALUES(?,?,?,?,?,?,?)`, result.BuildId, payload, refRaw, operationRaw, dedupe, platform.Now(), platform.Now())
	try.IO(err, platform.CodeInternal, false, "构建派发意图保存失败")
	return result, nil
}

// DispatchBuild 使用持久原inputRef/去重键；网络调用前后均不持有SQL事务。
func DispatchBuild(ctx context.Context, op OperationContext, buildID string) (caught error) {
	defer try.Return(&caught)
	runtime := try.Value(indexer.RuntimeFromContext(ctx))
	try.RejectIf(runtime.Jobs == nil || runtime.Validators["JobsCreateJobResult"] == nil, platform.CodeDependencyUnavailable, false, "任务生产方未装配")
	read, err := runtime.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	try.IO(err, platform.CodeInternal, false, "派发意图读取失败")
	record, err := indexer.ReadBuildRecord(ctx, read, op, buildID)
	if err != nil {
		_ = read.Rollback()
		return err
	}
	var refRaw, operationRaw, payloadRaw []byte
	var key, state string
	var cancelled int
	err = read.QueryRowContext(ctx, `SELECT input_ref_json,operation_json,input_json,dedupe_key,dispatch_state,cancel_requested FROM build_dispatches WHERE build_id=?`, buildID).Scan(&refRaw, &operationRaw, &payloadRaw, &key, &state, &cancelled)
	_ = read.Rollback()
	try.IO(err, platform.CodeInternal, false, "派发原引用读取失败")
	if (state != "pending" && state != "dispatching") || cancelled != 0 || string(record.Build.State) != "queued" {
		return nil
	}
	var ref platform.ObjectRef
	var original OperationContext
	try.RejectIf(json.Unmarshal(refRaw, &ref) != nil || json.Unmarshal(operationRaw, &original) != nil, platform.CodeIntegrityError, false, "派发原身份或引用损坏")
	var payload BuildJobInput
	try.RejectIf(json.Unmarshal(payloadRaw, &payload) != nil || ref.Owner != "knowledge" || ref.ObjectID != buildID || ref.Version != int64(record.Build.Generation) || ref.MediaType != "application/json" || ref.ByteSize != int64(len(payloadRaw)) || ref.SHA256 != platform.HashBytes(payloadRaw) || payload.BuildID != buildID || payload.Document != record.Build.Document || payload.Config.Space != record.Build.Space || original.RootOperationID == "" || original.DataEpoch != op.DataEpoch || original.Actor.SiteID != op.Actor.SiteID || original.CostClass != platform.CostClassBackground, platform.CodeIntegrityError, false, "派发原输入与完整身份不一致")
	service := original
	service.CallerService = "knowledge"
	service.Actor = platform.AuthContext{SubjectID: "knowledge", Kind: "service", SiteID: op.Actor.SiteID, ExpiresAt: original.Deadline, Grants: []string{}}
	claimWork, claim, closeClaim, err := indexer.BeginIndexWrite(ctx, op)
	try.Check(err)
	claimed, err := claim.ExecContext(claimWork, `UPDATE build_dispatches SET dispatch_state='dispatching',updated_at=? WHERE build_id=? AND dispatch_state IN ('pending','dispatching') AND cancel_requested=0`, platform.Now(), buildID)
	if err != nil {
		_ = claim.Rollback()
		closeClaim()
		return platform.NormalizeIOError(err, platform.CodeInternal, false, "派发资格保存失败")
	}
	n, err := claimed.RowsAffected()
	if err != nil {
		_ = claim.Rollback()
		closeClaim()
		return platform.NormalizeIOError(err, platform.CodeInternal, false, "派发资格检查失败")
	}
	if n == 0 {
		_ = claim.Rollback()
		closeClaim()
		return nil
	}
	if err = claim.Commit(); err != nil {
		closeClaim()
		return platform.NormalizeIOError(err, platform.CodeInternal, false, "派发资格提交失败")
	}
	closeClaim()
	raw, err := runtime.Jobs.CreateJob(platform.WithOperationContext(platform.WithPortalProof(ctx, ""), service), struct {
		Owner     string             `json:"owner"`
		Type      string             `json:"type"`
		InputRef  platform.ObjectRef `json:"inputRef"`
		DedupeKey string             `json:"dedupeKey"`
	}{"knowledge", "knowledge.build", ref, key}, key)
	try.Check(err)
	err = runtime.Validators["JobsCreateJobResult"](raw)
	try.Check(err)
	var accepted struct {
		Job struct {
			JobID       string `json:"jobId"`
			OperationID string `json:"operationId"`
			State       string `json:"state"`
		} `json:"job"`
	}
	try.RejectIf(json.Unmarshal(raw, &accepted) != nil || accepted.Job.State != "queued", platform.CodeDependencyUnavailable, false, "任务接受回执不可读")
	work, tx, cancel, err := indexer.BeginIndexWrite(ctx, op)
	try.Check(err)
	defer cancel()
	defer tx.Rollback()
	// 取消可能在RPC期间发生，仍保存真实jobId，后续取消批次能够清理，不能丢弃已创建任务引用。
	_, err = tx.ExecContext(work, `UPDATE build_dispatches SET job_id=?,jobs_operation_id=?,dispatch_state='dispatched',updated_at=? WHERE build_id=? AND dispatch_state='dispatching'`, accepted.Job.JobID, accepted.Job.OperationID, platform.Now(), buildID)
	try.IO(err, platform.CodeInternal, false, "任务接受引用保存失败")
	err = tx.Commit()
	try.IO(err, platform.CodeInternal, false, "任务派发保存失败")
	return nil
}

// ReadBuildPlan 只读原构建首次冻结的真实阶段输入，重启不重新规划模型或分组。
func ReadBuildPlan(ctx context.Context, op OperationContext, id, phase string, target any) (_ bool, caught error) {
	defer try.Return(&caught)
	runtime, err := indexer.RuntimeFromContext(ctx)
	try.Check(err)
	var raw []byte
	var hash string
	err = runtime.DB.QueryRowContext(ctx, `SELECT p.plan_json,p.plan_hash FROM build_execution_plans p JOIN builds b ON b.build_id=p.build_id WHERE p.build_id=? AND p.phase=? AND b.site_id=? AND b.data_epoch=?`, id, phase, op.Actor.SiteID, op.DataEpoch).Scan(&raw, &hash)
	if err == sql.ErrNoRows {
		return false, nil
	}
	try.IO(err, platform.CodeInternal, false, "原阶段计划不可读")
	try.RejectIf(len(raw) > 16<<20 || platform.HashBytes(raw) != hash || json.Unmarshal(raw, target) != nil, platform.CodeIntegrityError, false, "原阶段计划hash或结构损坏")
	return true, nil
}

// FreezeBuildPlan 在当前原租约内只写一次完整阶段计划；配置漂移不换分组绕过未知费用。
func FreezeBuildPlan(ctx context.Context, op OperationContext, id, leaseID, phase string, plan any) (caught error) {
	defer try.Return(&caught)
	raw := try.Value(platform.CanonicalJSON(plan))
	try.RejectIf(len(raw) > 16<<20, platform.CodeBudgetExceeded, false, "完整构建阶段计划超过16MiB运行预算")
	work, tx, _, cancel, err := indexer.BeginBuildWrite(ctx, op, id, leaseID)
	try.Check(err)
	defer cancel()
	defer tx.Rollback()
	_, err = tx.ExecContext(work, `INSERT INTO build_execution_plans(build_id,phase,plan_json,plan_hash) VALUES(?,?,?,?) ON CONFLICT DO NOTHING`, id, phase, raw, platform.HashBytes(raw))
	try.IO(err, platform.CodeInternal, false, "原阶段计划保存失败")
	var saved []byte
	var hash string
	err = tx.QueryRowContext(work, `SELECT plan_json,plan_hash FROM build_execution_plans WHERE build_id=? AND phase=?`, id, phase).Scan(&saved, &hash)
	try.IO(err, platform.CodeInternal, false, "原阶段计划确认失败")
	try.RejectIf(hash != platform.HashBytes(saved) || string(saved) != string(raw), platform.CodeConflict, false, "原构建阶段已冻结为不同计划")
	err = tx.Commit()
	try.IO(err, platform.CodeInternal, false, "原阶段计划提交失败")
	return nil
}

// SetBuildStage 只在原真实租约下记录已经进入的执行阶段，不制造新的租约或进度。
func SetBuildStage(ctx context.Context, op OperationContext, id, leaseID, stage string) (caught error) {
	defer try.Return(&caught)
	work, tx, _, cancel, err := indexer.BeginBuildWrite(ctx, op, id, leaseID)
	try.Check(err)
	defer cancel()
	defer tx.Rollback()
	_, err = tx.ExecContext(work, `UPDATE builds SET state=? WHERE build_id=?`, stage, id)
	try.IO(err, platform.CodeInternal, false, "真实构建阶段保存失败")
	err = tx.Commit()
	try.IO(err, platform.CodeInternal, false, "真实构建阶段提交失败")
	return nil
}

type ActivateBuildInput struct {
	BuildID                  string `json:"buildId"`
	ExpectedActiveGeneration int    `json:"expectedActiveGeneration"`
	LeaseID                  string `json:"leaseId"`
}
type ActivateBuildResult struct {
	Build gen.IndexBuild `json:"build"`
}

// ActivateBuild 在新鲜权威证明和本域安全窗口内 CAS 指针，旧代数保留。
func ActivateBuild(ctx context.Context, op OperationContext, input ActivateBuildInput) (_ ActivateBuildResult, caught error) {
	defer try.Return(&caught)
	runtime := try.Value(indexer.RuntimeFromContext(ctx))
	read, err := runtime.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	try.IO(err, platform.CodeInternal, false, "构建重放读取失败")
	original, err := indexer.ReadBuildRecord(ctx, read, op, input.BuildID)
	_ = read.Rollback()
	try.Check(err)
	if string(original.Build.State) == "active" {
		return ActivateBuildResult{Build: original.Build}, nil
	}
	work, tx, record, cancel, err := indexer.BeginBuildWrite(ctx, op, input.BuildID, input.LeaseID)
	try.Check(err)
	defer cancel()
	defer tx.Rollback()
	var validatedAt string
	var visibility int
	try.IO(tx.QueryRowContext(work, `SELECT validated_at,visibility_revision FROM builds WHERE build_id=?`, input.BuildID).Scan(&validatedAt, &visibility), platform.CodeInternal, false, "构建激活证明读取失败")
	observed, err := platform.ParseTimestamp(validatedAt)
	try.RejectIf(err != nil || time.Since(observed) > time.Second || observed.After(time.Now()) || record.ManifestHash == "" || string(record.Build.State) != "validating", platform.CodeStaleResult, false, "构建缺少一秒内有效的权威证明")
	_, hash, err := indexer.ReadGeneration(work, tx, record)
	try.Check(err)
	try.RejectIf(hash != record.ManifestHash, platform.CodeIntegrityError, false, "激活清单摘要不一致")
	var previousID string
	var generation int
	err = tx.QueryRowContext(work, `SELECT build_id,generation FROM active_indexes WHERE site_id=? AND data_epoch=? AND document_id=? AND space_id=?`, op.Actor.SiteID, op.DataEpoch, record.Build.Document.DocumentId, record.Build.Space.SpaceId).Scan(&previousID, &generation)
	if err != nil && err != sql.ErrNoRows {
		return ActivateBuildResult{}, platform.NormalizeIOError(err, platform.CodeInternal, false, "活动代数读取失败")
	}
	var requested int
	err = tx.QueryRowContext(work, `SELECT generation FROM generation_watermarks WHERE site_id=? AND data_epoch=? AND document_id=? AND space_id=?`, op.Actor.SiteID, op.DataEpoch, record.Build.Document.DocumentId, record.Build.Space.SpaceId).Scan(&requested)
	try.IO(err, platform.CodeInternal, false, "最新请求代数读取失败")
	if generation != input.ExpectedActiveGeneration || record.Build.Generation <= generation || record.Build.Generation != requested {
		if _, err := tx.ExecContext(work, `UPDATE builds SET state='superseded',generation_state='retired',retired_at_ns=? WHERE build_id=?`, time.Now().UTC().UnixNano(), input.BuildID); err != nil {
			return ActivateBuildResult{}, platform.NormalizeIOError(err, platform.CodeInternal, false, "过期构建写入失败")
		}
		record.Build.State = gen.IndexBuildState("superseded")
	} else {
		if _, err := tx.ExecContext(work, `INSERT INTO active_indexes(site_id,data_epoch,document_id,space_id,build_id,generation,visibility_revision) VALUES(?,?,?,?,?,?,?) ON CONFLICT(site_id,data_epoch,document_id,space_id) DO UPDATE SET build_id=excluded.build_id,generation=excluded.generation,visibility_revision=excluded.visibility_revision`, op.Actor.SiteID, op.DataEpoch, record.Build.Document.DocumentId, record.Build.Space.SpaceId, input.BuildID, record.Build.Generation, visibility); err != nil {
			return ActivateBuildResult{}, platform.NormalizeIOError(err, platform.CodeInternal, false, "活动指针写入失败")
		}
		if previousID != "" {
			if _, err := tx.ExecContext(work, `UPDATE builds SET generation_state='retired',retired_at_ns=? WHERE build_id=?`, time.Now().UTC().UnixNano(), previousID); err != nil {
				return ActivateBuildResult{}, platform.NormalizeIOError(err, platform.CodeInternal, false, "旧代数保留状态写入失败")
			}
		}
		if _, err := tx.ExecContext(work, `UPDATE builds SET state='active',generation_state='active' WHERE build_id=?`, input.BuildID); err != nil {
			return ActivateBuildResult{}, platform.NormalizeIOError(err, platform.CodeInternal, false, "活动构建写入失败")
		}
		payload, _ := json.Marshal(struct {
			BuildID  string                   `json:"buildId"`
			Document gen.PublishedRevisionRef `json:"document"`
			Space    gen.EmbeddingSpace       `json:"space"`
			Hash     string                   `json:"indexVersionHash"`
			Epoch    string                   `json:"dataEpoch"`
		}{input.BuildID, record.Build.Document, record.Build.Space, hash, op.DataEpoch})
		try.Check(outbox.EnqueueEvent(tx, platform.EventEnvelope{EventID: "index.ready." + platform.HashBytes([]byte(input.BuildID)), EventType: "index.ready", EventVersion: 1, Producer: "knowledge", SubjectID: record.Build.Document.DocumentId, Revision: int64(record.Build.Generation), OccurredAt: platform.Now(), DataEpoch: op.DataEpoch, Payload: payload}))
		record.Build.State = gen.IndexBuildState("active")
	}
	try.RejectIf(time.Since(observed) > time.Second, platform.CodeStaleResult, false, "激活提交前权威证明已到期")
	if _, err := indexer.CommitExecutionResult(work, tx, op, "knowledge.build", input.BuildID, input.LeaseID, record.Build); err != nil {
		return ActivateBuildResult{}, err
	}
	try.IO(tx.Commit(), platform.CodeInternal, false, "构建激活提交失败")
	return ActivateBuildResult{Build: record.Build}, nil
}

type CancelBuildInput = gen.CancelBuildInput
type CancelBuildResult = gen.CancelBuildResult

// CancelBuild 先持久关闭staging资格，再锁外请求jobs及MG取消；重放继续未完副作用。
func CancelBuild(ctx context.Context, op OperationContext, input CancelBuildInput) (_ CancelBuildResult, caught error) {
	defer try.Return(&caught)
	try.Check(admin.AuthorizeAdmin(op))
	work, tx, cancel, err := indexer.BeginIndexWrite(ctx, op)
	try.Check(err)
	defer cancel()
	defer tx.Rollback()
	var original CancelBuildResult
	found, err := indexer.ReadOperationReceipt(work, tx, op, "CancelBuild", input.IdempotencyKey, input, &original)
	try.Check(err)
	if found {
		_ = tx.Rollback()
		cancel()
		err = indexer.CancelBuildSideEffects(ctx, op, input.BuildId)
		try.Check(err)
		return original, nil
	}
	record, err := indexer.ReadBuildRecord(work, tx, op, input.BuildId)
	try.Check(err)
	switch string(record.Build.State) {
	case "active", "failed", "superseded", "cancelled":
	default:
		_, err = tx.ExecContext(work, `UPDATE builds SET cancelled=1,state='cancelled',generation_state='retired',retired_at_ns=?,lease_id='',lease_until='' WHERE build_id=? AND site_id=? AND data_epoch=?`, time.Now().UTC().UnixNano(), input.BuildId, op.Actor.SiteID, op.DataEpoch)
		try.IO(err, platform.CodeInternal, false, "构建取消标记保存失败")
		record.Build.State = gen.IndexBuildState("cancelled")
	}
	if string(record.Build.State) != "active" {
		_, err = tx.ExecContext(work, `UPDATE build_dispatches SET cancel_requested=1,updated_at=? WHERE build_id=?`, platform.Now(), input.BuildId)
		try.IO(err, platform.CodeInternal, false, "构建取消意图保存失败")
	}
	if string(record.Build.State) != "active" {
		err = indexer.CancelUnusedExtractions(work, tx, op, input.BuildId)
		try.Check(err)
	}
	result := CancelBuildResult{Build: record.Build}
	err = indexer.SaveOperationReceipt(work, tx, op, "CancelBuild", input.IdempotencyKey, input, result)
	try.Check(err)
	err = tx.Commit()
	try.IO(err, platform.CodeInternal, false, "构建取消决定提交失败")
	cancel()
	err = indexer.CancelBuildSideEffects(ctx, op, input.BuildId)
	try.Check(err)
	return result, nil
}

// RetryFailedBuilds 自动补建索引：文档最近一次构建失败（不是取消）、同一发布版本失败不到 3 次、失败构建已创建 2 分钟以上，
// 就为它重新排队。首次构建偶发的并发冲突、限流造成的失败不用等管理员手动点“建立索引”。
// 版本已过期的会在构建开始读正文时自行退役，不另做判断。
func RetryFailedBuilds(ctx context.Context, op OperationContext) (caught error) {
	defer try.Return(&caught)
	work, tx, cancel := try.Triple(indexer.BeginIndexWrite(ctx, op))
	defer cancel()
	defer tx.Rollback()
	config, err := indexer.ReadConfig(work, tx, op)
	var failure *platform.Error
	if errors.As(err, &failure) && failure.Code == platform.CodeNotFound || err == nil && !config.Enabled {
		return nil
	}
	try.Check(err)
	rows, err := tx.QueryContext(work, `SELECT b.document_json FROM builds b
		WHERE b.site_id=? AND b.data_epoch=? AND b.space_id=? AND b.state='failed' AND b.failure_code<>'CANCELLED' AND b.created_at<?
		AND b.generation=(SELECT MAX(x.generation) FROM builds x WHERE x.site_id=b.site_id AND x.data_epoch=b.data_epoch AND x.document_id=b.document_id AND x.space_id=b.space_id)
		AND (SELECT COUNT(*) FROM builds y WHERE y.site_id=b.site_id AND y.data_epoch=b.data_epoch AND y.space_id=b.space_id AND y.document_json=b.document_json AND y.state='failed')<3
		AND NOT EXISTS(SELECT 1 FROM document_watermarks w WHERE w.site_id=b.site_id AND w.data_epoch=b.data_epoch AND w.document_id=b.document_id AND w.withdrawn<>0)
		LIMIT 20`, op.Actor.SiteID, op.DataEpoch, config.Space.SpaceId, time.Now().UTC().Add(-2*time.Minute).Format(time.RFC3339Nano))
	try.IO(err, platform.CodeInternal, false, "失败构建读取失败")
	documents := []gen.PublishedRevisionRef{}
	for rows.Next() {
		var raw []byte
		var document gen.PublishedRevisionRef
		if rows.Scan(&raw) == nil && json.Unmarshal(raw, &document) == nil {
			documents = append(documents, document)
		}
	}
	rows.Close()
	queued := []string{}
	for _, document := range documents {
		build := try.Value(QueueBuild(work, tx, op, config, document, false))
		queued = append(queued, build.BuildId)
	}
	err = tx.Commit()
	try.IO(err, platform.CodeInternal, false, "补建索引提交失败")
	for _, id := range queued {
		_ = DispatchBuild(ctx, op, id)
	}
	return nil
}

type OperationContext = platform.OperationContext
type ValidateBuildInput struct {
	BuildID string `json:"buildId"`
	LeaseID string `json:"leaseId"`
}
type ValidateBuildResult struct {
	Valid        bool   `json:"valid"`
	ManifestHash string `json:"manifestHash"`
}

// ValidateBuild 先检查完整SQL代数，再取权威可见性并绑定不可变清单写回。
func ValidateBuild(ctx context.Context, op OperationContext, input ValidateBuildInput) (_ ValidateBuildResult, caught error) {
	defer try.Return(&caught)
	runtime := try.Value(indexer.RuntimeFromContext(ctx))
	try.RejectIf(runtime.Content == nil || runtime.ValidatePublicationResult == nil, platform.CodeDependencyUnavailable, false, "发布权威未装配")
	tx, err := runtime.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	try.IO(err, platform.CodeInternal, false, "构建校验读取失败")
	defer tx.Rollback()
	record, err := indexer.ReadBuildRecord(ctx, tx, op, input.BuildID)
	try.Check(err)
	_, hash, err := indexer.ReadGeneration(ctx, tx, record)
	try.Check(err)
	_ = tx.Rollback()
	observed, revision, err := indexer.ValidatePublication(ctx, op, runtime.Content, runtime.ValidatePublicationResult, record.Build.Document)
	try.Check(err)
	work, write, current, cancel, err := indexer.BeginBuildWrite(ctx, op, input.BuildID, input.LeaseID)
	try.Check(err)
	defer cancel()
	defer write.Rollback()
	_, currentHash, err := indexer.ReadGeneration(work, write, current)
	try.Check(err)
	try.RejectIf(currentHash != hash || current.Build.Document != record.Build.Document || time.Since(observed) > time.Second, platform.CodeStaleResult, false, "构建或可见性校验已过期")
	_, err = write.ExecContext(work, `UPDATE builds SET manifest_hash=?,validated_at=?,visibility_revision=?,state='validating' WHERE build_id=?`, hash, observed.UTC().Format(time.RFC3339Nano), revision, input.BuildID)
	try.IO(err, platform.CodeInternal, false, "构建证明写入失败")
	try.IO(write.Commit(), platform.CodeInternal, false, "构建证明提交失败")
	return ValidateBuildResult{Valid: true, ManifestHash: hash}, nil
}
