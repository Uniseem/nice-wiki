package model

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/modelclient"
	"nice-wiki/libs/platform/try"
)

// WithModelOwner 将本次已获准构建ID绑定到请求独立的付费结果记录；不改变root或费用类别。
func WithModelOwner(ctx context.Context, ownerID string) (context.Context, error) {
	runtime, ok := ctx.Value(modelRuntimeKey{}).(ModelRuntime)
	if !ok || ownerID == "" {
		return nil, platform.NewError(platform.CodeDependencyUnavailable, false, "模型步骤来源未装配")
	}
	runtime.OwnerID = ownerID
	return WithModelRuntime(ctx, runtime), nil
}

func beginModelWrite(ctx context.Context, op OperationContext, runtime ModelRuntime) (_ context.Context, _ *sql.Tx, _ context.CancelFunc, caught error) {
	defer try.Return(&caught)
	try.RejectIf(runtime.DB == nil || runtime.WriteWindow == nil, platform.CodeDependencyUnavailable, false, "模型步骤持久存储未装配")
	work, view, cancel := try.Triple(lifecycle.NewWriteContext(platform.WithOperationContext(ctx, op), runtime.WriteWindow))
	if view.DataEpoch != op.DataEpoch {
		cancel()
		return nil, nil, nil, platform.NewError(platform.CodeStaleResult, false, "模型步骤数据代次已变化")
	}
	tx, err := runtime.DB.BeginTx(work, nil)
	if err != nil {
		cancel()
		return nil, nil, nil, platform.NormalizeIOError(err, platform.CodeInternal, false, "模型步骤事务失败")
	}
	var site, epoch string
	if err = tx.QueryRowContext(work, `SELECT site_id,data_epoch FROM index_identity WHERE singleton=1`).Scan(&site, &epoch); err != nil || site != op.Actor.SiteID || epoch != op.DataEpoch {
		tx.Rollback()
		cancel()
		return nil, nil, nil, platform.NewError(platform.CodeStaleResult, false, "模型步骤私有存储身份不一致")
	}
	return work, tx, cancel, nil
}

// BeginModelStep 先保存不可变原请求摘要和原op/key；接受未知也只允许相同key找回原MG记录。
func BeginModelStep(ctx context.Context, op OperationContext, runtime ModelRuntime, key, semantic string, request platform.CreateInvocationInput) (_ string, _ InvokeModelResult, _ bool, caught error) {
	defer try.Return(&caught)
	request.AdmissionPermit = nil
	legacyRaw, err := platform.CanonicalJSON(struct {
		Request         platform.CreateInvocationInput
		Root, CostClass string
	}{request, op.RootOperationID, op.CostClass})
	try.Check(err)
	request.IDempotencyKey = "" // 实际RPC字段由公共网关适配改为持久原key，内部临时hash不属于请求语义。
	raw, err := platform.CanonicalJSON(struct {
		Request         platform.CreateInvocationInput
		Root, CostClass string
	}{request, op.RootOperationID, op.CostClass})
	try.Check(err)
	work, tx, cancel, err := beginModelWrite(ctx, op, runtime)
	try.Check(err)
	defer cancel()
	defer tx.Rollback()
	owner := runtime.OwnerID
	if owner == "" {
		owner = op.RootOperationID
	}
	var resolved string
	err = tx.QueryRowContext(work, `SELECT step_key FROM model_steps WHERE site_id=? AND data_epoch=? AND owner_id=? AND semantic_key=?`, op.Actor.SiteID, op.DataEpoch, owner, semantic).Scan(&resolved)
	if err == sql.ErrNoRows {
		err = tx.QueryRowContext(work, `SELECT step_key FROM model_steps WHERE site_id=? AND data_epoch=? AND owner_id=? AND semantic_key='' AND operation_id=? AND input_hash IN (?,?)`, op.Actor.SiteID, op.DataEpoch, owner, op.OperationID, platform.HashBytes(raw), platform.HashBytes(legacyRaw)).Scan(&resolved)
		if err == nil {
			_, err = tx.ExecContext(work, `UPDATE model_steps SET semantic_key=?,input_hash=? WHERE site_id=? AND data_epoch=? AND owner_id=? AND step_key=? AND semantic_key=''`, semantic, platform.HashBytes(raw), op.Actor.SiteID, op.DataEpoch, owner, resolved)
		} else if err == sql.ErrNoRows {
			var legacy int
			err = tx.QueryRowContext(work, `SELECT COUNT(*) FROM model_steps WHERE site_id=? AND data_epoch=? AND owner_id=? AND semantic_key=''`, op.Actor.SiteID, op.DataEpoch, owner).Scan(&legacy)
			try.RejectIf(err == nil && legacy > 0, platform.CodeConflict, false, "旧模型步骤语义无法证明，保留原结果不自动重建")
			if err == nil {
				resolved = key
				_, err = tx.ExecContext(work, `INSERT INTO model_steps(site_id,data_epoch,owner_id,step_key,semantic_key,input_hash,operation_id,state,created_at,dispatch_started) VALUES(?,?,?,?,?,?,?,'prepared',?,0)`, op.Actor.SiteID, op.DataEpoch, owner, resolved, semantic, platform.HashBytes(raw), op.OperationID, platform.Now())
			}
		}
	}
	try.IO(err, platform.CodeInternal, false, "模型稳定语义原意图读取或保存失败")
	var hash, operation, resultHash, state, observationHash string
	var result, observation []byte
	err = tx.QueryRowContext(work, `SELECT input_hash,operation_id,result_json,result_hash,state,observation_json,observation_hash FROM model_steps WHERE site_id=? AND data_epoch=? AND owner_id=? AND step_key=?`, op.Actor.SiteID, op.DataEpoch, owner, resolved).Scan(&hash, &operation, &result, &resultHash, &state, &observation, &observationHash)
	try.IO(err, platform.CodeInternal, false, "模型步骤原记录读取失败")
	try.RejectIf(hash != platform.HashBytes(raw) || operation != op.OperationID, platform.CodeConflict, false, "同语义模型步骤原输入或配置已变化")
	if op.CostClass == platform.CostClassBackground && runtime.OwnerID != "" {
		// 背景原文/记忆已在原任务冻结；实际key写入完整DTO，QA问题及permit始终不持久。
		durable := request
		durable.IDempotencyKey = resolved
		durable.AdmissionPermit = nil
		requestRaw, err := platform.CanonicalJSON(durable)
		try.Check(err)
		try.RejectIf(len(requestRaw) > 16<<20, platform.CodeBudgetExceeded, false, "原背景模型完整请求超过16MiB读取预算")
		_, err = tx.ExecContext(work, `UPDATE model_steps SET request_json=?,request_hash=? WHERE site_id=? AND data_epoch=? AND owner_id=? AND step_key=? AND operation_id=? AND dispatch_started=0 AND request_json IS NULL`, requestRaw, platform.HashBytes(requestRaw), op.Actor.SiteID, op.DataEpoch, owner, resolved, op.OperationID)
		try.IO(err, platform.CodeInternal, false, "原背景模型请求冻结失败")
	}
	var original InvokeModelResult
	try.RejectIf(len(result) > 0 && (resultHash != platform.HashBytes(result) || json.Unmarshal(result, &original) != nil || original.InvocationID == ""), platform.CodeIntegrityError, false, "模型付费原结果损坏")
	if len(observation) > 0 {
		var observed InvokeModelResult
		try.RejectIf(observationHash != platform.HashBytes(observation) || json.Unmarshal(observation, &observed) != nil || observed.InvocationID == "" || (original.InvocationID != "" && observed.InvocationID != original.InvocationID), platform.CodeIntegrityError, false, "原模型最新真实观察完整性损坏")
		if HasCompleteResult(observed) || !HasCompleteResult(original) {
			original = observed
		}
	}
	err = tx.Commit()
	try.IO(err, platform.CodeInternal, false, "模型步骤意图提交失败")
	return resolved, original, len(result) > 0 && (state == "failed" || state == "cancelled" || (state == "completed" && HasCompleteResult(original))), nil
}

// SaveModelProgress 每个真实MG事件先保留调用引用，再转给UI回调；不保存prompt或许可。
func SaveModelProgress(ctx context.Context, op OperationContext, runtime ModelRuntime, key string, event platform.StreamEvent) (caught error) {
	defer try.Return(&caught)
	if event.Invocation == nil {
		return nil
	}
	invocation := event.Invocation
	try.RejectIf(invocation.RootOperationID != op.RootOperationID || invocation.CostClass != op.CostClass, platform.CodeIntegrityError, false, "模型调用原根或费用类别不一致")
	work, tx, cancel, err := beginModelWrite(ctx, op, runtime)
	try.Check(err)
	defer cancel()
	defer tx.Rollback()
	owner := runtime.OwnerID
	if owner == "" {
		owner = op.RootOperationID
	}
	var stored sql.NullString
	err = tx.QueryRowContext(work, `SELECT invocation_id FROM model_steps WHERE site_id=? AND data_epoch=? AND owner_id=? AND step_key=? AND operation_id=?`, op.Actor.SiteID, op.DataEpoch, owner, key, op.OperationID).Scan(&stored)
	try.IO(err, platform.CodeInternal, false, "模型引用原意图不存在")
	try.RejectIf(stored.Valid && stored.String != "" && stored.String != invocation.InvocationID, platform.CodeIntegrityError, false, "模型步骤出现不同调用引用")
	_, err = tx.ExecContext(work, `UPDATE model_steps SET invocation_id=?,state=CASE WHEN result_json IS NULL THEN 'running' ELSE state END WHERE site_id=? AND data_epoch=? AND owner_id=? AND step_key=? AND operation_id=?`, invocation.InvocationID, op.Actor.SiteID, op.DataEpoch, owner, key, op.OperationID)
	try.IO(err, platform.CodeInternal, false, "模型调用引用保存失败")
	err = tx.Commit()
	try.IO(err, platform.CodeInternal, false, "模型调用引用提交失败")
	return nil
}

// CompleteModelStep 所有终态原样保存，失败或费用未知重放也不新建调用。
func CompleteModelStep(ctx context.Context, op OperationContext, runtime ModelRuntime, key string, outcome InvokeModelResult) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(outcome.InvocationID == "", platform.CodeDependencyUnavailable, false, "模型观察没有真实已接受调用ID")
	if outcome.Events == nil {
		outcome.Events = []platform.StreamEvent{}
	}
	raw, err := platform.CanonicalJSON(outcome)
	try.Check(err)
	observation := raw
	try.RejectIf(len(raw) > 16<<20, platform.CodeBudgetExceeded, false, "模型原结果超出私有读取预算")
	work, tx, cancel, err := beginModelWrite(ctx, op, runtime)
	try.Check(err)
	defer cancel()
	defer tx.Rollback()
	owner := runtime.OwnerID
	if owner == "" {
		owner = op.RootOperationID
	}
	var invocation sql.NullString
	var storedHash string
	var storedResult []byte
	err = tx.QueryRowContext(work, `SELECT invocation_id,result_hash,result_json FROM model_steps WHERE site_id=? AND data_epoch=? AND owner_id=? AND step_key=? AND operation_id=?`, op.Actor.SiteID, op.DataEpoch, owner, key, op.OperationID).Scan(&invocation, &storedHash, &storedResult)
	try.IO(err, platform.CodeInternal, false, "模型结果原意图不存在")
	try.RejectIf(invocation.Valid && invocation.String != "" && invocation.String != outcome.InvocationID, platform.CodeIntegrityError, false, "模型步骤调用引用冲突")
	if storedHash != "" && storedHash != platform.HashBytes(raw) {
		var prior InvokeModelResult
		try.RejectIf(storedHash != platform.HashBytes(storedResult) || json.Unmarshal(storedResult, &prior) != nil || prior.InvocationID != outcome.InvocationID, platform.CodeIntegrityError, false, "原模型观察结果损坏或调用身份变化")
		if HasCompleteResult(prior) {
			if HasCompleteResult(outcome) {
				oldSnapshot, _ := WinningModelSnapshot(prior)
				newSnapshot, err := WinningModelSnapshot(outcome)
				try.RejectIf(err != nil || oldSnapshot != newSnapshot, platform.CodeIntegrityError, false, "原调用对账改变实际结果来源")
				if prior.CurrentSnapshot != nil && prior.CurrentSnapshot.Output != nil && outcome.CurrentSnapshot != nil && outcome.CurrentSnapshot.Output != nil {
					before, _ := platform.CanonicalJSON(prior.CurrentSnapshot.Output)
					after, _ := platform.CanonicalJSON(outcome.CurrentSnapshot.Output)
					try.RejectIf(string(before) != string(after), platform.CodeIntegrityError, false, "原调用完整付费输出不可被对账改写")
				} else if outcome.CurrentSnapshot != nil && outcome.CurrentSnapshot.Output != nil {
					output := outcome.CurrentSnapshot.Output
					if output.Text != nil {
						oldText, err := CompletedText(prior, 65536)
						try.RejectIf(err != nil || oldText != *output.Text, platform.CodeIntegrityError, false, "原完整文字与当前输出不一致")
					} else {
						oldOutput := try.Value(CompletedOutput(prior, output.Capability))
						before, _ := platform.CanonicalJSON(oldOutput)
						after, _ := platform.CanonicalJSON(output)
						try.RejectIf(string(before) != string(after), platform.CodeIntegrityError, false, "原结构结果与当前输出不一致")
					}
				}
			}
			raw = storedResult // 业务结果不可变；最新真实观察与费用状态另存。
		}
	}
	projected := ModelObservationState(outcome)
	_, err = tx.ExecContext(work, `UPDATE model_steps SET invocation_id=?,state=?,result_json=?,result_hash=?,observation_json=?,observation_hash=?,not_accepted_json=NULL,not_accepted_hash='' WHERE site_id=? AND data_epoch=? AND owner_id=? AND step_key=? AND operation_id=?`, outcome.InvocationID, projected, raw, platform.HashBytes(raw), observation, platform.HashBytes(observation), op.Actor.SiteID, op.DataEpoch, owner, key, op.OperationID)
	try.IO(err, platform.CodeInternal, false, "模型原结果保存失败")
	err = tx.Commit()
	try.IO(err, platform.CodeInternal, false, "模型原结果提交失败")
	return nil
}

// MarkModelDispatch 在真实租约门禁后、外部RPC前持久标记；崩溃只能保守unknown，不能靠无ID判零费用。
func MarkModelDispatch(ctx context.Context, op OperationContext, runtime ModelRuntime, key string) (caught error) {
	defer try.Return(&caught)
	work, tx, cancel := try.Triple(beginModelWrite(ctx, op, runtime))
	defer cancel()
	defer tx.Rollback()
	owner := runtime.OwnerID
	if owner == "" {
		owner = op.RootOperationID
	}
	changed, err := tx.ExecContext(work, `UPDATE model_steps SET dispatch_started=1,state=CASE WHEN dispatch_started=0 OR state='not_accepted' THEN 'dispatching' ELSE state END,not_accepted_json=NULL,not_accepted_hash='' WHERE site_id=? AND data_epoch=? AND owner_id=? AND step_key=? AND operation_id=?`, op.Actor.SiteID, op.DataEpoch, owner, key, op.OperationID)
	try.IO(err, platform.CodeInternal, false, "原模型派发事实保存失败")
	count, err := changed.RowsAffected()
	try.IO(err, platform.CodeInternal, false, "原模型派发事实不可读")
	try.RejectIf(count != 1, platform.CodeStaleResult, false, "原模型派发意图已失效")
	err = tx.Commit()
	try.IO(err, platform.CodeInternal, false, "原模型派发事实提交失败")
	return nil
}

// RecordModelObservation 保存平台实际接受ID/当前对象，即使原请求已取消也只做短元数据写，不再调用模型。
func RecordModelObservation(ctx context.Context, op OperationContext, runtime ModelRuntime, key string, outcome InvokeModelResult) error {
	control, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	deadline, _ := control.Deadline()
	metadata := op
	metadata.Deadline = deadline.UTC().Format(time.RFC3339Nano)
	metadata.Actor.ExpiresAt = metadata.Deadline
	return CompleteModelStep(platform.WithPortalProof(control, ""), metadata, runtime, key, outcome)
}

// ObserveOwnerModelSteps 只在SQL锁外有界观察本域原调用；不调用可Create的InvokeModel，不续付费或取消模型。
func ObserveOwnerModelSteps(ctx context.Context, op OperationContext, objectID string) (caught error) {
	defer try.Return(&caught)
	runtime, ok := ctx.Value(modelRuntimeKey{}).(ModelRuntime)
	try.RejectIf(!ok || runtime.Gateway == nil || runtime.DB == nil, platform.CodeDependencyUnavailable, false, "owner模型只读观察尚未装配")
	rows, err := runtime.DB.QueryContext(ctx, `SELECT m.owner_id,m.step_key,m.operation_id,m.invocation_id,m.input_hash,m.request_json,m.request_hash,COALESCE((SELECT operation_json FROM build_dispatches WHERE build_id=m.owner_id),(SELECT operation_json FROM extraction_dispatches WHERE extraction_id=m.owner_id)) FROM model_steps m WHERE m.site_id=? AND m.data_epoch=? AND (m.owner_id=? OR m.owner_id IN (SELECT o.extraction_id FROM extraction_origins o WHERE o.build_id=? AND NOT EXISTS(SELECT 1 FROM execution_records f WHERE f.object_id=o.extraction_id AND f.job_type='knowledge.extract' AND f.state='completed' AND f.result_ref_json IS NOT NULL) AND NOT EXISTS(SELECT 1 FROM extraction_recovered_results r WHERE r.extraction_id=o.extraction_id))) AND m.dispatch_started=1 AND (m.state NOT IN ('completed','failed','cancelled') OR m.result_json IS NULL OR m.observation_json IS NULL) ORDER BY m.created_at,m.owner_id,m.step_key LIMIT 17`, op.Actor.SiteID, op.DataEpoch, objectID, objectID)
	try.IO(err, platform.CodeInternal, false, "原模型待观察事实不可读")
	type pending struct {
		owner, key, operation, inputHash, requestHash string
		invocation                                    sql.NullString
		request, metadata                             []byte
	}
	pendingSteps := []pending{}
	for rows.Next() {
		var value pending
		if err = rows.Scan(&value.owner, &value.key, &value.operation, &value.invocation, &value.inputHash, &value.request, &value.requestHash, &value.metadata); err != nil {
			rows.Close()
			return platform.NormalizeIOError(err, platform.CodeInternal, false, "原模型待观察事实不可读")
		}
		pendingSteps = append(pendingSteps, value)
	}
	err = rows.Err()
	rows.Close()
	try.IO(err, platform.CodeInternal, false, "原模型待观察事实不可读")
	if len(pendingSteps) > 16 {
		pendingSteps = pendingSteps[:16]
	} // 每次最多16项实际观察；完整SQL未决集合仍阻止错误safeToRetry。
	for _, step := range pendingSteps {
		var original OperationContext
		try.RejectIf(json.Unmarshal(step.metadata, &original) != nil || original.CostClass != platform.CostClassBackground || original.Actor.SiteID != op.Actor.SiteID || original.DataEpoch != op.DataEpoch || original.OperationID != step.operation, platform.CodeIntegrityError, false, "原模型观察缺真实背景批准来源")
		original.CallerService = "knowledge"
		original.Actor = platform.AuthContext{SubjectID: "knowledge", Kind: "service", SiteID: op.Actor.SiteID, ExpiresAt: original.Deadline, Grants: []string{}}
		var snapshot platform.GatewayInvocationSnapshot
		if step.invocation.Valid && step.invocation.String != "" {
			snapshot, err = modelclient.ObserveInvocation(ctx, runtime.Gateway, original, step.invocation.String)
		} else if len(step.request) > 0 {
			var request platform.CreateInvocationInput
			try.RejectIf(len(step.request) > 16<<20 || platform.HashBytes(step.request) != step.requestHash || json.Unmarshal(step.request, &request) != nil || request.AdmissionPermit != nil || request.IDempotencyKey != step.key, platform.CodeIntegrityError, false, "原背景模型请求完整性损坏")
			semantic := request
			semantic.IDempotencyKey = ""
			raw, hashErr := platform.CanonicalJSON(struct {
				Request         platform.CreateInvocationInput
				Root, CostClass string
			}{semantic, original.RootOperationID, original.CostClass})
			try.RejectIf(hashErr != nil || platform.HashBytes(raw) != step.inputHash, platform.CodeIntegrityError, false, "原背景请求与稳定语义摘要不一致")
			snapshot, err = modelclient.LookupModelInvocation(ctx, runtime.Gateway, original, platform.InvokeModelRequest{Request: request, IDempotencyKey: step.key})
		} else {
			continue
		} // 旧无ID/完整body不能猜，继续pending。
		if err != nil {
			var failure *platform.Error
			if errors.As(err, &failure) && failure.Code == platform.CodeInvocationNotAccepted && (!step.invocation.Valid || step.invocation.String == "") {
				local := runtime
				local.OwnerID = step.owner
				err = RecordModelNonAcceptance(ctx, original, local, step.key, step.inputHash)
				try.Check(err)
				continue
			}
			return err
		}
		try.RejectIf(snapshot.Invocation.RootOperationID != original.RootOperationID || snapshot.Invocation.CostClass != original.CostClass || (step.invocation.Valid && step.invocation.String != "" && snapshot.Invocation.InvocationID != step.invocation.String), platform.CodeIntegrityError, false, "原模型只读观察作用域不一致")
		state := snapshot.Invocation.State
		switch state {
		case platform.InvocationSucceeded:
			state = "completed"
		case platform.InvocationChargeUnknown:
			state = "charge_unknown"
		case "reconciled":
			state = "failed"
		}
		if snapshot.Output != nil {
			state = "completed"
		}
		local := runtime
		local.OwnerID = step.owner
		outcome := InvokeModelResult{InvocationID: snapshot.Invocation.InvocationID, State: state, CurrentSnapshot: &snapshot}
		err = RecordModelObservation(ctx, original, local, step.key, outcome)
		try.Check(err)
	}
	return nil
}

// ModelNonAcceptance 仅证明某次真实只读查找时该原键未接受，不表示永久无费用或允许新owner。
type ModelNonAcceptance struct {
	FormatVersion   int    `json:"formatVersion"`
	Code            string `json:"code"`
	OwnerID         string `json:"ownerId"`
	Key             string `json:"key"`
	InputHash       string `json:"inputHash"`
	OperationID     string `json:"operationId"`
	RootOperationID string `json:"rootOperationId"`
	SiteID          string `json:"siteId"`
	DataEpoch       string `json:"dataEpoch"`
	ObservedAt      string `json:"observedAt"`
}

func RecordModelNonAcceptance(ctx context.Context, op OperationContext, runtime ModelRuntime, key, inputHash string) (caught error) {
	defer try.Return(&caught)
	control, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	deadline, _ := control.Deadline()
	metadata := op
	metadata.Deadline = deadline.UTC().Format(time.RFC3339Nano)
	metadata.Actor.ExpiresAt = metadata.Deadline
	proof := ModelNonAcceptance{1, platform.CodeInvocationNotAccepted, runtime.OwnerID, key, inputHash, op.OperationID, op.RootOperationID, op.Actor.SiteID, op.DataEpoch, platform.Now()}
	raw, err := platform.CanonicalJSON(proof)
	try.Check(err)
	work, tx, closeWrite, err := beginModelWrite(platform.WithPortalProof(control, ""), metadata, runtime)
	try.Check(err)
	defer closeWrite()
	defer tx.Rollback()
	_, err = tx.ExecContext(work, `UPDATE model_steps SET state='not_accepted',not_accepted_json=?,not_accepted_hash=? WHERE site_id=? AND data_epoch=? AND owner_id=? AND step_key=? AND operation_id=? AND input_hash=? AND (invocation_id IS NULL OR invocation_id='') AND result_json IS NULL`, raw, platform.HashBytes(raw), op.Actor.SiteID, op.DataEpoch, runtime.OwnerID, key, op.OperationID, inputHash)
	try.IO(err, platform.CodeInternal, false, "原键未接受专用观察保存失败")
	err = tx.Commit()
	try.IO(err, platform.CodeInternal, false, "原键未接受专用观察提交失败")
	return nil
}

// ValidateModelNonAcceptance 只核真实保存的专用码/原scope，不从普通404、金额0或无ID推断。
func ValidateModelNonAcceptance(raw []byte, hash, site, epoch, owner, key, operation, root, inputHash string) (caught error) {
	defer try.Return(&caught)
	var proof ModelNonAcceptance
	try.RejectIf(platform.HashBytes(raw) != hash || json.Unmarshal(raw, &proof) != nil || proof.FormatVersion != 1 || proof.Code != platform.CodeInvocationNotAccepted || proof.SiteID != site || proof.DataEpoch != epoch || proof.OwnerID != owner || proof.Key != key || proof.OperationID != operation || proof.InputHash != inputHash || proof.RootOperationID != root || root == "", platform.CodeIntegrityError, false, "原键未接受专用观察完整性损坏")
	when, err := platform.ParseTimestamp(proof.ObservedAt)
	try.RejectIf(err != nil || when.After(time.Now()), platform.CodeIntegrityError, false, "原键未接受观察时刻损坏")
	return nil
}

// WinningModelSnapshot 只信MG真实resultAttemptId与opaque快照hash，不按费用状态猜winning attempt。
func WinningModelSnapshot(outcome InvokeModelResult) (_ string, caught error) {
	defer try.Return(&caught)
	var current *platform.Invocation
	if outcome.CurrentSnapshot != nil {
		current = &outcome.CurrentSnapshot.Invocation
	} else {
		for _, event := range outcome.Events {
			if event.Invocation != nil {
				current = event.Invocation
			}
		}
	}
	try.RejectIf(current == nil || current.ResultAttemptID == nil, platform.CodeDependencyUnavailable, false, "原模型结果缺实际winning来源证明")
	for _, attempt := range current.Attempts {
		if attempt.AttemptID == *current.ResultAttemptID {
			try.RejectIf(attempt.ModelSnapshotHash == "", platform.CodeDependencyUnavailable, false, "原模型结果缺实际模型快照证明")
			return attempt.ModelSnapshotHash, nil
		}
	}
	return "", platform.NewError(platform.CodeIntegrityError, false, "模型winning来源不在原调用尝试中")
}

// HasCompleteResult 分离有效输出与费用状态；unknown只有真实完整结果和来源时才可保留使用。
func HasCompleteResult(outcome InvokeModelResult) bool {
	if _, err := WinningModelSnapshot(outcome); err != nil {
		return false
	}
	if outcome.CurrentSnapshot != nil {
		return outcome.CurrentSnapshot.Output != nil
	}
	if outcome.State != "completed" && outcome.State != "charge_unknown" {
		return false
	}
	for _, event := range outcome.Events {
		if event.Event == platform.StreamCompleted {
			return true
		}
	}
	return false
}

// CompletedText 优先真实完整Output.Text，指针区分完整空文本与缺失；不把部分delta拼成当前快照。
// 没有CurrentSnapshot的旧本域已保存结果仅兼容原真实completed事件全文。
func CompletedText(outcome InvokeModelResult, maximumBytes int) (_ string, caught error) {
	defer try.Return(&caught)
	try.RejectIf(!HasCompleteResult(outcome), platform.CodeDependencyUnavailable, false, "模型文字尚无完整结果证明，保留原调用")
	if outcome.CurrentSnapshot != nil {
		output := outcome.CurrentSnapshot.Output
		try.RejectIf(output == nil || output.Text == nil, platform.CodeDependencyUnavailable, false, "当前模型快照没有完整文字证明")
		try.RejectIf(len(*output.Text) > maximumBytes || !utf8.ValidString(*output.Text), platform.CodeIntegrityError, false, "当前完整模型文字超过任务预算或编码不合法")
		return *output.Text, nil
	}
	var text strings.Builder
	for _, event := range outcome.Events {
		if event.Event == platform.StreamDelta {
			try.RejectIf(text.Len() > maximumBytes-len(event.Delta), platform.CodeIntegrityError, false, "原完整模型文字超过任务预算")
			text.WriteString(event.Delta)
		}
	}
	try.RejectIf(!utf8.ValidString(text.String()), platform.CodeIntegrityError, false, "原完整模型文字编码不合法")
	return text.String(), nil
}

// ModelObservationState 只投影真实调用及全部attempt；Outcome.completed是结果可消费，不代表费用终局。
func ModelObservationState(outcome InvokeModelResult) string {
	var current *platform.Invocation
	if outcome.CurrentSnapshot != nil {
		current = &outcome.CurrentSnapshot.Invocation
	} else {
		for _, event := range outcome.Events {
			if event.Invocation != nil {
				current = event.Invocation
			}
		}
	}
	if current == nil {
		return "pending"
	}
	for _, attempt := range current.Attempts {
		if attempt.State == platform.InvocationChargeUnknown {
			return "charge_unknown"
		}
	}
	for _, attempt := range current.Attempts {
		switch attempt.State {
		case platform.InvocationSucceeded, platform.InvocationFailed, platform.InvocationCancelled, "reconciled":
		default:
			return "pending"
		}
	}
	switch current.State {
	case platform.InvocationSucceeded:
		return "completed"
	case platform.InvocationFailed, "reconciled":
		return "failed"
	case platform.InvocationCancelled:
		return "cancelled"
	case platform.InvocationChargeUnknown:
		return "charge_unknown"
	}
	return current.State
}

// RootFeesFinal 只消费MG完整原root收费事实；缺字段/缺价/旧epoch/超预算均不推零费。
func RootFeesFinal(ctx context.Context, op OperationContext, rootID string) (_ bool, caught error) {
	defer try.Return(&caught)
	if !platform.BillingEnabled {
		return true, nil
	}
	runtime, ok := ctx.Value(modelRuntimeKey{}).(ModelRuntime)
	try.RejectIf(!ok || runtime.Raw == nil || runtime.ValidateUsage == nil, platform.CodeDependencyUnavailable, false, "原根收费权威只读未装配")
	service := op
	service.CallerService = "knowledge"
	service.RootOperationID = rootID
	service.Actor = platform.AuthContext{SubjectID: "knowledge", Kind: "service", SiteID: op.Actor.SiteID, ExpiresAt: op.Deadline, Grants: []string{}}
	until := time.Now().UTC().Format(time.RFC3339Nano)
	raw, err := runtime.Raw.QueryUsage(platform.WithOperationContext(platform.WithPortalProof(ctx, ""), service), url.Values{"rootOperationId": {rootID}, "from": {"1970-01-01T00:00:00Z"}, "until": {until}})
	try.Check(err)
	err = runtime.ValidateUsage(raw)
	try.Check(err)
	type money struct {
		Currency string `json:"currency"`
		Micros   int64  `json:"micros"`
	}
	var proof struct {
		WindowCoversRoot     *bool    `json:"windowCoversRoot"`
		AllInvocationsFinal  *bool    `json:"allInvocationsFinal"`
		HeldCost             *money   `json:"heldCost"`
		UnknownInvocationIDs []string `json:"unknownInvocationIds"`
		Entries              []struct {
			PricingKnown bool   `json:"pricingKnown"`
			Status       string `json:"status"`
			ActualCost   *money `json:"actualCost"`
		} `json:"entries"`
	}
	try.RejectIf(json.Unmarshal(raw, &proof) != nil, platform.CodeIntegrityError, false, "原根费用完整证明不可读")
	if proof.WindowCoversRoot == nil || !*proof.WindowCoversRoot || proof.AllInvocationsFinal == nil || !*proof.AllInvocationsFinal || proof.HeldCost == nil || proof.HeldCost.Currency != "USD" || proof.HeldCost.Micros != 0 || len(proof.UnknownInvocationIDs) != 0 {
		return false, nil
	}
	for _, entry := range proof.Entries {
		if !entry.PricingKnown || entry.Status == "price_unknown" || entry.ActualCost == nil {
			return false, nil
		}
	}
	return true, nil
}

// OwnerFeesFinal 仅原任务及尚未完成孩子的接受调用需要费用终局；跨根已完成付费缓存免费复用不新授费。
// 同本任务原root的已完成孩子仍由完整RootFeesFinal涵盖，paidRefs始终另完整保留。
func OwnerFeesFinal(ctx context.Context, op OperationContext, objectID, rootID string) (_ bool, caught error) {
	defer try.Return(&caught)
	if !platform.BillingEnabled {
		return true, nil
	}
	runtime, ok := ctx.Value(modelRuntimeKey{}).(ModelRuntime)
	try.RejectIf(!ok || runtime.DB == nil, platform.CodeDependencyUnavailable, false, "owner费用来源未装配")
	rows, err := runtime.DB.QueryContext(ctx, `SELECT m.owner_id,COALESCE((SELECT operation_json FROM build_dispatches WHERE build_id=m.owner_id),(SELECT operation_json FROM extraction_dispatches WHERE extraction_id=m.owner_id)),(EXISTS(SELECT 1 FROM execution_records f WHERE f.object_id=m.owner_id AND f.job_type='knowledge.extract' AND f.state='completed' AND f.result_ref_json IS NOT NULL) OR EXISTS(SELECT 1 FROM extraction_recovered_results r WHERE r.extraction_id=m.owner_id)) FROM model_steps m WHERE m.site_id=? AND m.data_epoch=? AND (m.owner_id=? OR m.owner_id IN (SELECT extraction_id FROM extraction_origins WHERE build_id=?)) AND m.invocation_id IS NOT NULL AND m.invocation_id<>''`, op.Actor.SiteID, op.DataEpoch, objectID, objectID)
	try.IO(err, platform.CodeInternal, false, "原接受调用费用来源不可读")
	roots := map[string]bool{}
	for rows.Next() {
		var owner string
		var raw []byte
		var completed bool
		if err = rows.Scan(&owner, &raw, &completed); err != nil {
			rows.Close()
			return false, platform.NormalizeIOError(err, platform.CodeInternal, false, "原接受调用费用来源不可读")
		}
		var original OperationContext
		if json.Unmarshal(raw, &original) != nil || original.RootOperationID == "" || original.Actor.SiteID != op.Actor.SiteID || original.CostClass != platform.CostClassBackground {
			rows.Close()
			return false, platform.NewError(platform.CodeIntegrityError, false, "接受调用缺真实原根来源")
		}
		if completed && owner != objectID && original.RootOperationID != rootID {
			continue
		}
		if original.DataEpoch != op.DataEpoch {
			rows.Close()
			return false, nil
		}
		roots[original.RootOperationID] = true
	}
	err = rows.Err()
	rows.Close()
	try.IO(err, platform.CodeInternal, false, "原接受调用费用来源不可读")
	for root := range roots {
		final := try.Value(RootFeesFinal(ctx, op, root))
		if !final {
			return false, nil
		}
	}
	// 无已接受调用时只承认上层已核的prepared或专用未接受观察；不在此构造零金额。
	return true, nil
}
