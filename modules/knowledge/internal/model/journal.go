package model

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/lifecycle"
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

func beginModelWrite(ctx context.Context, op platform.OperationContext, runtime ModelRuntime) (_ context.Context, _ *sql.Tx, _ context.CancelFunc, caught error) {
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
func BeginModelStep(ctx context.Context, op platform.OperationContext, runtime ModelRuntime, key, semantic string, request platform.CreateInvocationInput) (_ string, _ InvokeModelResult, _ bool, caught error) {
	defer try.Return(&caught)
	request.AdmissionPermit = nil
	legacyRaw := try.Value(platform.CanonicalJSON(struct {
		Request         platform.CreateInvocationInput
		Root, CostClass string
	}{request, op.RootOperationID, op.CostClass}))
	request.IDempotencyKey = "" // 实际RPC字段由公共网关适配改为持久原key，内部临时hash不属于请求语义。
	raw := try.Value(platform.CanonicalJSON(struct {
		Request         platform.CreateInvocationInput
		Root, CostClass string
	}{request, op.RootOperationID, op.CostClass}))
	work, tx, cancel := try.Triple(beginModelWrite(ctx, op, runtime))
	defer cancel()
	defer tx.Rollback()
	owner := runtime.OwnerID
	if owner == "" {
		owner = op.RootOperationID
	}
	var resolved string
	err := tx.QueryRowContext(work, `SELECT step_key FROM model_steps WHERE site_id=? AND data_epoch=? AND owner_id=? AND semantic_key=?`, op.Actor.SiteID, op.DataEpoch, owner, semantic).Scan(&resolved)
	if err == sql.ErrNoRows {
		err = tx.QueryRowContext(work, `SELECT step_key FROM model_steps WHERE site_id=? AND data_epoch=? AND owner_id=? AND semantic_key='' AND operation_id=? AND input_hash IN (?,?)`, op.Actor.SiteID, op.DataEpoch, owner, op.OperationID, platform.HashBytes(raw), platform.HashBytes(legacyRaw)).Scan(&resolved)
		if err == nil {
			err = platform.Exec(work, tx, `UPDATE model_steps SET semantic_key=?,input_hash=? WHERE site_id=? AND data_epoch=? AND owner_id=? AND step_key=? AND semantic_key=''`, semantic, platform.HashBytes(raw), op.Actor.SiteID, op.DataEpoch, owner, resolved)
		} else if err == sql.ErrNoRows {
			var legacy int
			err = tx.QueryRowContext(work, `SELECT COUNT(*) FROM model_steps WHERE site_id=? AND data_epoch=? AND owner_id=? AND semantic_key=''`, op.Actor.SiteID, op.DataEpoch, owner).Scan(&legacy)
			try.RejectIf(err == nil && legacy > 0, platform.CodeConflict, false, "旧模型步骤语义无法证明，保留原结果不自动重建")
			if err == nil {
				resolved = key
				err = platform.Exec(work, tx, `INSERT INTO model_steps(site_id,data_epoch,owner_id,step_key,semantic_key,input_hash,operation_id,state,created_at,dispatch_started) VALUES(?,?,?,?,?,?,?,'prepared',?,0)`, op.Actor.SiteID, op.DataEpoch, owner, resolved, semantic, platform.HashBytes(raw), op.OperationID, platform.Now())
			}
		}
	}
	try.IO(err, platform.CodeInternal, false, "模型稳定语义原意图读取或保存失败")
	var hash, operation, resultHash, state string
	var result []byte
	try.IO(tx.QueryRowContext(work, `SELECT input_hash,operation_id,result_json,result_hash,state FROM model_steps WHERE site_id=? AND data_epoch=? AND owner_id=? AND step_key=?`, op.Actor.SiteID, op.DataEpoch, owner, resolved).Scan(&hash, &operation, &result, &resultHash, &state), platform.CodeInternal, false, "模型步骤原记录读取失败")
	var original InvokeModelResult
	try.RejectIf(len(result) > 0 && (resultHash != platform.HashBytes(result) || json.Unmarshal(result, &original) != nil || original.InvocationID == ""), platform.CodeIntegrityError, false, "模型付费原结果损坏")
	reused := semantic != "" && state == "completed" && HasCompleteResult(original)
	// 同一提示（语义键）别的操作已付费成功时直接复用；没有成功结果（供应方出错、被取消、进程中断）时交给本次操作重新执行。
	if semantic != "" && !reused && (operation != op.OperationID || hash != platform.HashBytes(raw)) {
		resolved = key
		try.IO(platform.Exec(work, tx, `UPDATE model_steps SET step_key=?,input_hash=?,operation_id=?,invocation_id=NULL,state='prepared',result_json=NULL,result_hash='',created_at=?,dispatch_started=0,request_json=NULL,request_hash='' WHERE site_id=? AND data_epoch=? AND owner_id=? AND semantic_key=? AND state<>'completed'`, resolved, platform.HashBytes(raw), op.OperationID, platform.Now(), op.Actor.SiteID, op.DataEpoch, owner, semantic), platform.CodeInternal, false, "模型步骤重新执行登记失败")
		hash, operation, state, result, original = platform.HashBytes(raw), op.OperationID, "prepared", nil, InvokeModelResult{}
	}
	if reused {
		try.IO(tx.Commit(), platform.CodeInternal, false, "模型步骤意图提交失败")
		return resolved, original, true, nil
	}
	try.RejectIf(hash != platform.HashBytes(raw) || operation != op.OperationID, platform.CodeConflict, false, "同语义模型步骤原输入或配置已变化")
	if op.CostClass == platform.CostClassBackground && runtime.OwnerID != "" {
		// 背景原文/记忆已在原任务冻结；实际key写入完整DTO，QA问题及permit始终不持久。
		durable := request
		durable.IDempotencyKey = resolved
		durable.AdmissionPermit = nil
		requestRaw := try.Value(platform.CanonicalJSON(durable))
		try.RejectIf(len(requestRaw) > 16<<20, platform.CodeBudgetExceeded, false, "原背景模型完整请求超过16MiB读取预算")
		try.IO(platform.Exec(work, tx, `UPDATE model_steps SET request_json=?,request_hash=? WHERE site_id=? AND data_epoch=? AND owner_id=? AND step_key=? AND operation_id=? AND dispatch_started=0 AND request_json IS NULL`, requestRaw, platform.HashBytes(requestRaw), op.Actor.SiteID, op.DataEpoch, owner, resolved, op.OperationID), platform.CodeInternal, false, "原背景模型请求冻结失败")
	}
	try.IO(tx.Commit(), platform.CodeInternal, false, "模型步骤意图提交失败")
	return resolved, original, len(result) > 0 && (state == "failed" || state == "cancelled" || (state == "completed" && HasCompleteResult(original))), nil
}

// SaveModelProgress 每个真实MG事件先保留调用引用，再转给UI回调；不保存prompt或许可。
func SaveModelProgress(ctx context.Context, op platform.OperationContext, runtime ModelRuntime, key string, event platform.StreamEvent) (caught error) {
	defer try.Return(&caught)
	if event.Invocation == nil {
		return nil
	}
	invocation := event.Invocation
	try.RejectIf(invocation.RootOperationID != op.RootOperationID || invocation.CostClass != op.CostClass, platform.CodeIntegrityError, false, "模型调用原根或费用类别不一致")
	work, tx, cancel := try.Triple(beginModelWrite(ctx, op, runtime))
	defer cancel()
	defer tx.Rollback()
	owner := runtime.OwnerID
	if owner == "" {
		owner = op.RootOperationID
	}
	var stored sql.NullString
	try.IO(tx.QueryRowContext(work, `SELECT invocation_id FROM model_steps WHERE site_id=? AND data_epoch=? AND owner_id=? AND step_key=? AND operation_id=?`, op.Actor.SiteID, op.DataEpoch, owner, key, op.OperationID).Scan(&stored), platform.CodeInternal, false, "模型引用原意图不存在")
	try.RejectIf(stored.Valid && stored.String != "" && stored.String != invocation.InvocationID, platform.CodeIntegrityError, false, "模型步骤出现不同调用引用")
	try.IO(platform.Exec(work, tx, `UPDATE model_steps SET invocation_id=?,state=CASE WHEN result_json IS NULL THEN 'running' ELSE state END WHERE site_id=? AND data_epoch=? AND owner_id=? AND step_key=? AND operation_id=?`, invocation.InvocationID, op.Actor.SiteID, op.DataEpoch, owner, key, op.OperationID), platform.CodeInternal, false, "模型调用引用保存失败")
	try.IO(tx.Commit(), platform.CodeInternal, false, "模型调用引用提交失败")
	return nil
}

// CompleteModelStep 保存终态调用和结果，重放沿用同一原结果。
func CompleteModelStep(ctx context.Context, op platform.OperationContext, runtime ModelRuntime, key string, outcome InvokeModelResult) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(outcome.InvocationID == "", platform.CodeDependencyUnavailable, false, "模型观察没有真实已接受调用ID")
	if outcome.Events == nil {
		outcome.Events = []platform.StreamEvent{}
	}
	raw := try.Value(platform.CanonicalJSON(outcome))
	try.RejectIf(len(raw) > 16<<20, platform.CodeBudgetExceeded, false, "模型原结果超出私有读取预算")
	work, tx, cancel := try.Triple(beginModelWrite(ctx, op, runtime))
	defer cancel()
	defer tx.Rollback()
	owner := runtime.OwnerID
	if owner == "" {
		owner = op.RootOperationID
	}
	var invocation, resultHash sql.NullString
	var result []byte
	try.IO(tx.QueryRowContext(work, `SELECT invocation_id,result_hash,result_json FROM model_steps WHERE site_id=? AND data_epoch=? AND owner_id=? AND step_key=? AND operation_id=?`, op.Actor.SiteID, op.DataEpoch, owner, key, op.OperationID).Scan(&invocation, &resultHash, &result), platform.CodeInternal, false, "模型结果原意图不存在")
	try.RejectIf(invocation.Valid && invocation.String != "" && invocation.String != outcome.InvocationID, platform.CodeIntegrityError, false, "模型步骤调用引用冲突")
	state := ModelObservationState(outcome)
	if state == "pending" && outcome.CurrentSnapshot != nil && outcome.CurrentSnapshot.Output != nil {
		state = "completed"
	}
	var previous InvokeModelResult
	completed := resultHash.Valid && resultHash.String != "" && json.Unmarshal(result, &previous) == nil && HasCompleteResult(previous)
	try.RejectIf(resultHash.Valid && resultHash.String != "" && (len(result) == 0 || platform.HashBytes(result) != resultHash.String || json.Unmarshal(result, &previous) != nil), platform.CodeIntegrityError, false, "原模型结果损坏")
	try.RejectIf(completed && previous.InvocationID != outcome.InvocationID, platform.CodeIntegrityError, false, "原模型结果调用引用冲突")
	if completed {
		raw, state = result, ModelObservationState(previous)
	}
	try.IO(platform.Exec(work, tx, `UPDATE model_steps SET invocation_id=?,state=?,result_json=?,result_hash=? WHERE site_id=? AND data_epoch=? AND owner_id=? AND step_key=? AND operation_id=?`, outcome.InvocationID, state, raw, platform.HashBytes(raw), op.Actor.SiteID, op.DataEpoch, owner, key, op.OperationID), platform.CodeInternal, false, "模型原结果保存失败")
	try.IO(tx.Commit(), platform.CodeInternal, false, "模型原结果提交失败")
	return nil
}

// MarkModelDispatch 在真实租约门禁后、外部RPC前持久标记；崩溃只能保守unknown，不能靠无ID判零费用。
func MarkModelDispatch(ctx context.Context, op platform.OperationContext, runtime ModelRuntime, key string) (caught error) {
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
	try.IO(tx.Commit(), platform.CodeInternal, false, "原模型派发事实提交失败")
	return nil
}

// RecordModelObservation 保存平台实际接受ID/当前对象，即使原请求已取消也只做短元数据写，不再调用模型。
func RecordModelObservation(ctx context.Context, op platform.OperationContext, runtime ModelRuntime, key string, outcome InvokeModelResult) error {
	control, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	deadline, _ := control.Deadline()
	metadata := op
	metadata.Deadline = deadline.UTC().Format(time.RFC3339Nano)
	metadata.Actor.ExpiresAt = metadata.Deadline
	return CompleteModelStep(platform.WithPortalProof(control, ""), metadata, runtime, key, outcome)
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
