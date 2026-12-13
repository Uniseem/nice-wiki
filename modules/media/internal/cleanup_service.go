package media

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/media/internal/gen"
)

type ProposeManualCleanupInput = gen.ProposeManualCleanupInput
type ProposeManualCleanupResult = gen.ProposeManualCleanupResult
type ConfirmManualCleanupInput struct {
	PlanId                 Identifier   `json:"planId"`
	ConfirmationHash       Hash         `json:"confirmationHash"`
	AcknowledgeHistoryLoss bool         `json:"acknowledgeHistoryLoss"`
	ExpectedRevision       gen.Revision `json:"expectedRevision"`
}
type ConfirmManualCleanupResult = gen.ConfirmManualCleanupResult
type CancelManualCleanupInput struct {
	PlanId Identifier `json:"planId" path:"planId"`
}
type CancelManualCleanupResult = gen.CancelManualCleanupResult
type ListCleanupPlansInput struct{}
type ListCleanupPlansResult = gen.ListCleanupPlansResult

func cleanupStore(op platform.OperationContext, requireAdmin bool) (_ *localBlobStore, caught error) {
	defer try.Return(&caught)
	admin := op.Actor.Kind == "admin" && op.Actor.SessionID != "" && (slices.Contains(op.Actor.Grants, "media.manage") || slices.Contains(op.Actor.Grants, "superadmin"))
	worker := !requireAdmin && op.CallerService == "media" && op.Actor.Kind == "service" && op.Actor.SubjectID == "media"
	try.RejectIf(!admin && !worker, platform.CodeForbidden, false, "没有管理媒体资源的权限")
	s, ok := currentBlobStore().(*localBlobStore)
	try.RejectIf(!ok, platform.CodeDependencyUnavailable, true, "媒体清理存储未装配")
	try.RejectIf(op.DataEpoch != s.openedEpoch, platform.CodeVersionMismatch, false, "清理不属于已打开数据代次")
	return s, nil
}

func cleanupRequestHash(op platform.OperationContext, kind string, input any) (_ Hash, caught error) {
	defer try.Return(&caught)
	raw := try.Value(platform.CanonicalJSON(struct {
		Kind   string     `json:"kind"`
		Caller string     `json:"caller"`
		Actor  string     `json:"actor"`
		Site   Identifier `json:"siteId"`
		Epoch  Identifier `json:"dataEpoch"`
		Input  any        `json:"input"`
	}{kind, op.CallerService, op.Actor.SubjectID, op.Actor.SiteID, op.DataEpoch, input}))
	return platform.HashBytes(raw), nil
}

func (s *localBlobStore) readCleanupReceipt(ctx context.Context, q sqlExecer, op platform.OperationContext, requestHash Hash, kind string, target any) (_ bool, caught error) {
	defer try.Return(&caught)
	var storedHash, storedKind, rawHash string
	var raw sql.NullString
	err := q.QueryRowContext(ctx, `SELECT request_hash,kind,CASE WHEN length(CAST(result_json AS BLOB))<=16777216 THEN result_json ELSE NULL END,result_hash FROM manual_cleanup_receipts WHERE operation_id=?`, op.OperationID).Scan(&storedHash, &storedKind, &raw, &rawHash)
	if errors.Is(err, sql.ErrNoRows) {
		var count int
		try.Detail(q.QueryRowContext(ctx, `SELECT COUNT(*) FROM manual_cleanup_approvals WHERE operation_id=?`, op.OperationID).Scan(&count), mapMediaDBError, "核对清理操作归属失败")
		try.RejectIf(count != 0, platform.CodeConflict, false, "操作已绑定人工清理批准")
		return false, nil
	}
	try.Detail(err, mapMediaDBError, "读取人工清理原回执失败")
	try.RejectIf(storedHash != requestHash || storedKind != kind, platform.CodeConflict, false, "清理操作已绑定其他材料")
	try.RejectIf(!raw.Valid || platform.HashBytes([]byte(raw.String)) != rawHash || json.Unmarshal([]byte(raw.String), target) != nil, platform.CodeIntegrityError, false, "清理原回执损坏")
	canonical, err := platform.CanonicalJSON(target)
	try.RejectIf(err != nil || string(canonical) != raw.String, platform.CodeIntegrityError, false, "清理原回执不是原规范结果")
	if kind == "propose" {
		result := target.(*ProposeManualCleanupResult)
		try.RejectIf(string(result.Plan.State) != "proposed" || result.Plan.Revision != 0, platform.CodeIntegrityError, false, "原提案计划状态不符")
	} else if kind == "confirm" {
		try.RejectIf(string(target.(*ConfirmManualCleanupResult).Plan.State) != "waiting", platform.CodeIntegrityError, false, "原确认回执不是等待状态")
	} else if !target.(*CancelManualCleanupResult).Cancelled {
		return true, platform.NewError(platform.CodeIntegrityError, false, "原取消回执不是成功结果")
	}
	return true, nil
}

func writeCleanupReceipt(ctx context.Context, tx *sql.Tx, op platform.OperationContext, requestHash Hash, kind string, planID Identifier, value any) (caught error) {
	defer try.Return(&caught)
	raw := try.Value(platform.CanonicalJSON(value))
	try.Detail(platform.Exec(ctx, tx, `INSERT INTO manual_cleanup_receipts(operation_id,request_hash,kind,plan_id,result_json,result_hash,created_at) VALUES(?,?,?,?,?,?,?)`, op.OperationID, requestHash, kind, planID, string(raw), platform.HashBytes(raw), platform.Now()), mapMediaDBError, "写入人工清理原回执失败")
	return nil
}

type cleanupScan struct {
	Asset    gen.AssetVersionRef   `json:"asset"`
	Fence    int                   `json:"deletionFence"`
	Snapshot gen.ReferenceSnapshot `json:"snapshot"`
}

// ProposeManualCleanup 先完成权威扫描，再按本地水位固定精确风险材料。
func ProposeManualCleanup(ctx context.Context, op platform.OperationContext, input ProposeManualCleanupInput) (_ ProposeManualCleanupResult, caught error) {
	defer try.Return(&caught)
	s := try.Value(cleanupStore(op, true))
	requestHash := try.Value(cleanupRequestHash(op, "propose", input))
	var original ProposeManualCleanupResult
	if found, err := s.readCleanupReceipt(ctx, s.db, op, requestHash, "propose", &original); found || err != nil {
		return original, err
	}
	assets := append([]gen.AssetVersionRef{}, input.Assets...)
	slices.SortFunc(assets, func(a, b gen.AssetVersionRef) int { return strings.Compare(a.AssetId, b.AssetId) })
	scans := make([]cleanupScan, 0, len(assets))
	history := make(map[string]bool)
	maxGeneration, totalScanBytes := 0, 0
	for i, expected := range assets {
		try.RejectIf(i > 0 && assets[i-1].AssetId == expected.AssetId, platform.CodeValidation, false, "人工选择的资源不得重复")
		asset, fence, generation := try.Triple(s.readCleanupAsset(ctx, s.db, op.Actor.SiteID, expected.AssetId))
		try.RejectIf(asset.Ref != expected || asset.State != gen.AssetStateReady, platform.CodeConflict, false, "选择资源已变化或非ready")
		read := try.Value(ValidateCleanupSources(ctx, op, ValidateCleanupSourcesInput{AssetId: expected.AssetId, ExpectedGeneration: &generation}))
		try.RejectIf(!read.SafeToDelete, platform.CodeLocked, false, "资源仍有当前引用或待提交保护")
		for _, ref := range read.Snapshot.HistoryReferences {
			if ref.SourceService == gen.Content {
				history[ref.SourceObjectId] = true
			}
		}
		totalScanBytes += len(try.Value(platform.CanonicalJSON(read.Snapshot)))
		try.RejectIf(totalScanBytes > 16<<20, platform.CodeValidation, false, "完整扫描材料超过16MiB，请分批选择")
		maxGeneration = max(maxGeneration, generation)
		scans = append(scans, cleanupScan{expected, fence, read.Snapshot})
	}
	historyIDs := make([]Identifier, 0, len(history))
	for id := range history {
		historyIDs = append(historyIDs, id)
	}
	slices.Sort(historyIDs)
	material := try.Value(platform.CanonicalJSON(struct {
		Site    Identifier    `json:"siteId"`
		Epoch   Identifier    `json:"dataEpoch"`
		Scans   []cleanupScan `json:"scans"`
		History []Identifier  `json:"historyAffectedDocumentIds"`
	}{op.Actor.SiteID, op.DataEpoch, scans, historyIDs}))
	work, cancel := try.Pair(s.mediaWriteContext(ctx, op))
	defer cancel()
	releaseAssets := s.lockReferenceAssets(assets)
	defer releaseAssets()
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(work, nil)
	try.Detail(err, mapMediaDBError, "开始人工计划事务失败")
	defer tx.Rollback()
	if found, err := s.readCleanupReceipt(work, tx, op, requestHash, "propose", &original); found || err != nil {
		return original, err
	}
	for _, scan := range scans {
		asset, fence, generation := try.Triple(s.readCleanupAsset(work, tx, op.Actor.SiteID, scan.Asset.AssetId))
		try.RejectIf(asset.Ref != scan.Asset || asset.State != gen.AssetStateReady || fence != scan.Fence || generation != scan.Snapshot.ReferenceGeneration, platform.CodeVersionMismatch, false, "扫描后资源水位变化")
		var protections, marks int
		try.Detail(tx.QueryRowContext(work, `SELECT (SELECT COUNT(*) FROM asset_current_references WHERE asset_id=?)+(SELECT COUNT(*) FROM reference_pin_assets p JOIN reference_sources s ON s.pin_id=p.pin_id WHERE p.asset_id=? AND s.state='pending'),(SELECT COUNT(*) FROM manual_cleanup_marks WHERE asset_id=?)`, scan.Asset.AssetId, scan.Asset.AssetId, scan.Asset.AssetId).Scan(&protections, &marks), mapMediaDBError, "核对计划保护失败")
		try.RejectIf(protections != 0 || marks != 0, platform.CodeLocked, false, "人工计划存在新引用或删除标记")
	}
	now := time.Now().UTC()
	plan := gen.CleanupPlan{PlanId: platform.NewIdentifier(), Assets: assets, HistoryAffectedDocumentIds: historyIDs, ReferenceGeneration: maxGeneration, ConfirmationHash: platform.HashBytes(material), NotBefore: now.Add(24 * time.Hour), State: gen.CleanupPlanState("proposed")}
	rawPlan := try.Value(platform.CanonicalJSON(plan))
	try.Detail(platform.Exec(work, tx, `INSERT INTO manual_cleanup_plans(plan_id,data_epoch,site_id,created_by,revision,state,confirmation_hash,plan_json,plan_hash,created_at,updated_at) VALUES(?,?,?,?,0,'proposed',?,?,?,?,?)`, plan.PlanId, op.DataEpoch, op.Actor.SiteID, op.Actor.SubjectID, plan.ConfirmationHash, string(rawPlan), platform.HashBytes(rawPlan), now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano)), mapMediaDBError, "保存人工清理计划失败")
	for _, scan := range scans {
		raw := try.Value(platform.CanonicalJSON(scan.Snapshot))
		try.Detail(platform.Exec(work, tx, `INSERT INTO manual_cleanup_assets(plan_id,asset_id,deletion_fence,reference_generation,snapshot_json,snapshot_hash) VALUES(?,?,?,?,?,?)`, plan.PlanId, scan.Asset.AssetId, scan.Fence, scan.Snapshot.ReferenceGeneration, string(raw), platform.HashBytes(raw)), mapMediaDBError, "保存计划扫描材料失败")
	}
	result := ProposeManualCleanupResult{Plan: plan}
	try.Check(writeCleanupReceipt(work, tx, op, requestHash, "propose", plan.PlanId, result))
	try.Detail(tx.Commit(), mapMediaDBError, "提交人工清理计划失败")
	return result, nil
}

func (s *localBlobStore) readCleanupPlan(ctx context.Context, q sqlExecer, op platform.OperationContext, planID Identifier) (_ gen.CleanupPlan, caught error) {
	defer try.Return(&caught)
	var raw sql.NullString
	var epoch, site, state, confirmationHash, digest string
	var revision int
	err := q.QueryRowContext(ctx, `SELECT data_epoch,site_id,revision,state,confirmation_hash,plan_json,plan_hash FROM manual_cleanup_plans WHERE plan_id=?`, planID).Scan(&epoch, &site, &revision, &state, &confirmationHash, &raw, &digest)
	try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeNotFound, false, "人工清理计划不存在")
	try.Detail(err, mapMediaDBError, "读取人工计划失败")
	try.RejectIf(site != op.Actor.SiteID, platform.CodeForbidden, false, "人工计划不属于当前站点")
	try.RejectIf(epoch != op.DataEpoch, platform.CodeVersionMismatch, false, "人工计划不属于活动代次")
	var plan gen.CleanupPlan
	try.RejectIf(!raw.Valid || platform.HashBytes([]byte(raw.String)) != digest || json.Unmarshal([]byte(raw.String), &plan) != nil || plan.PlanId != planID || plan.Revision != revision || string(plan.State) != state || plan.ConfirmationHash != confirmationHash, platform.CodeIntegrityError, false, "人工计划原材料或索引损坏")
	return plan, nil
}

func (s *localBlobStore) saveCleanupPlan(ctx context.Context, tx *sql.Tx, op platform.OperationContext, plan gen.CleanupPlan, previousRevision gen.Revision, previousState gen.CleanupPlanState) (caught error) {
	defer try.Return(&caught)
	raw := try.Value(platform.CanonicalJSON(plan))
	changed, err := tx.ExecContext(ctx, `UPDATE manual_cleanup_plans SET state=?,revision=?,plan_json=?,plan_hash=?,updated_at=? WHERE plan_id=? AND data_epoch=? AND site_id=? AND revision=? AND state=?`, plan.State, plan.Revision, string(raw), platform.HashBytes(raw), platform.Now(), plan.PlanId, op.DataEpoch, op.Actor.SiteID, previousRevision, previousState)
	try.Detail(err, mapMediaDBError, "保存人工清理计划状态失败")
	count, err := changed.RowsAffected()
	try.RejectIf(err != nil || count != 1, platform.CodeConflict, false, "人工清理计划修订竞争")
	return nil
}

func (s *localBlobStore) transitionCleanupPlan(ctx context.Context, tx *sql.Tx, op platform.OperationContext, plan gen.CleanupPlan, state gen.CleanupPlanState) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(plan.Revision == 9007199254740991, platform.CodeLocked, false, "计划修订已耗尽")
	previousRevision, previousState := plan.Revision, plan.State
	plan.Revision++
	plan.State = state
	return s.saveCleanupPlan(ctx, tx, op, plan, previousRevision, previousState)
}

// ConfirmManualCleanup 重新检查完整引用后，在同一事务中固定删除标记和24小时期限。
func ConfirmManualCleanup(ctx context.Context, op platform.OperationContext, input ConfirmManualCleanupInput) (_ ConfirmManualCleanupResult, caught error) {
	defer try.Return(&caught)
	s := try.Value(cleanupStore(op, true))
	hash := try.Value(cleanupRequestHash(op, "confirm", input))
	var original ConfirmManualCleanupResult
	if found, err := s.readCleanupReceipt(ctx, s.db, op, hash, "confirm", &original); found || err != nil {
		return original, err
	}
	plan := try.Value(s.readCleanupPlan(ctx, s.db, op, input.PlanId))
	try.RejectIf(plan.State != gen.CleanupPlanState("proposed") || plan.Revision != input.ExpectedRevision || plan.ConfirmationHash != input.ConfirmationHash, platform.CodeVersionMismatch, false, "原提案修订或精确摘要不符")
	try.RejectIf(len(plan.HistoryAffectedDocumentIds) > 0 && !input.AcknowledgeHistoryLoss, platform.CodeForbidden, false, "必须明确接受历史资源缺失风险")
	scans := make([]cleanupScan, 0, len(plan.Assets))
	for _, expected := range plan.Assets {
		var originalRaw sql.NullString
		var digest string
		var fence, generation int
		try.Detail(s.db.QueryRowContext(ctx, `SELECT deletion_fence,reference_generation,CASE WHEN length(CAST(snapshot_json AS BLOB))<=16777216 THEN snapshot_json ELSE NULL END,snapshot_hash FROM manual_cleanup_assets WHERE plan_id=? AND asset_id=?`, plan.PlanId, expected.AssetId).Scan(&fence, &generation, &originalRaw, &digest), mapMediaDBError, "读取原扫描失败")
		read := try.Value(ValidateCleanupSources(ctx, op, ValidateCleanupSourcesInput{AssetId: expected.AssetId, ExpectedGeneration: &generation}))
		try.RejectIf(!read.SafeToDelete, platform.CodeLocked, false, "出现当前引用或待提交保护，原提案已失效")
		raw := try.Value(platform.CanonicalJSON(read.Snapshot))
		try.RejectIf(!originalRaw.Valid || platform.HashBytes([]byte(originalRaw.String)) != digest || string(raw) != originalRaw.String, platform.CodeVersionMismatch, false, "完整权威引用快照已变化，请重新生成提案")
		scans = append(scans, cleanupScan{expected, fence, read.Snapshot})
	}
	work, cancel := try.Pair(s.mediaWriteContext(ctx, op))
	defer cancel()
	release := s.lockReferenceAssets(plan.Assets)
	defer release()
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(work, nil)
	try.Detail(err, mapMediaDBError, "开始人工确认事务失败")
	defer tx.Rollback()
	if found, err := s.readCleanupReceipt(work, tx, op, hash, "confirm", &original); found || err != nil {
		return original, err
	}
	current := try.Value(s.readCleanupPlan(work, tx, op, input.PlanId))
	try.RejectIf(current.Revision != plan.Revision || current.State != plan.State || current.ConfirmationHash != plan.ConfirmationHash || !slices.Equal(current.Assets, plan.Assets), platform.CodeVersionMismatch, false, "确认期间原计划已变化")
	now := time.Now().UTC()
	current.NotBefore = now.Add(24 * time.Hour)
	for _, scan := range scans {
		asset, fence, generation := try.Triple(s.readCleanupAsset(work, tx, op.Actor.SiteID, scan.Asset.AssetId))
		try.RejectIf(asset.Ref != scan.Asset || asset.State != gen.AssetStateReady || fence != scan.Fence || generation != scan.Snapshot.ReferenceGeneration, platform.CodeVersionMismatch, false, "批准前资源或引用水位已变化")
		var protections int
		try.Detail(tx.QueryRowContext(work, `SELECT (SELECT COUNT(*) FROM asset_current_references WHERE asset_id=?)+(SELECT COUNT(*) FROM reference_pin_assets p JOIN reference_sources s ON s.pin_id=p.pin_id WHERE p.asset_id=? AND s.state='pending')+(SELECT COUNT(*) FROM manual_cleanup_marks WHERE asset_id=?)+(SELECT COUNT(*) FROM blob_journal WHERE asset_id=? AND event='DELETING')`, scan.Asset.AssetId, scan.Asset.AssetId, scan.Asset.AssetId, scan.Asset.AssetId).Scan(&protections), mapMediaDBError, "核对批准前保护失败")
		try.RejectIf(protections != 0, platform.CodeLocked, false, "批准前出现引用或删除保护")
		try.Check(advanceReferenceGeneration(work, tx, scan.Asset.AssetId, true))
		asset.State = gen.AssetState("delete_pending")
		raw := try.Value(platform.CanonicalJSON(asset))
		changed, err := tx.ExecContext(work, `UPDATE assets SET state='delete_pending',asset_json=?,updated_at=? WHERE asset_id=? AND site_id=? AND state='ready'`, string(raw), platform.Now(), scan.Asset.AssetId, op.Actor.SiteID)
		try.Detail(err, mapMediaDBError, "标记待删除资源失败")
		count, err := changed.RowsAffected()
		try.RejectIf(err != nil || count != 1, platform.CodeConflict, false, "标记待删除资源发生竞争")
		try.Detail(platform.Exec(work, tx, `INSERT INTO manual_cleanup_marks(asset_id,plan_id,deletion_fence,reference_generation) VALUES(?,?,?,?)`, scan.Asset.AssetId, plan.PlanId, fence+1, generation+1), mapMediaDBError, "写入人工批准标记失败")
	}
	try.Check(s.transitionCleanupPlan(work, tx, op, current, gen.CleanupPlanState("waiting")))
	result := ConfirmManualCleanupResult{Plan: current}
	try.Check(writeCleanupReceipt(work, tx, op, hash, "confirm", current.PlanId, result))
	try.Detail(tx.Commit(), mapMediaDBError, "提交人工确认失败")
	return result, nil
}

func (s *localBlobStore) cancelCleanupPlan(ctx context.Context, tx *sql.Tx, op platform.OperationContext, plan gen.CleanupPlan) (caught error) {
	defer try.Return(&caught)
	if plan.State == gen.CleanupPlanState("cancelled") {
		var marks int
		try.Detail(tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM manual_cleanup_marks WHERE plan_id=?`, plan.PlanId).Scan(&marks), mapMediaDBError, "核对已取消计划标记失败")
		try.RejectIf(marks != 0, platform.CodeIntegrityError, false, "已取消计划残留删除标记")
		return nil
	}
	try.RejectIf(plan.State == gen.CleanupPlanState("deleted"), platform.CodeConflict, false, "计划已经完成删除，不能取消")
	for _, expected := range plan.Assets {
		var decisions int
		var markPlan string
		var markFence, markGeneration int
		try.Detail(tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM blob_journal WHERE asset_id=? AND event='DELETING'`, expected.AssetId).Scan(&decisions), mapMediaDBError, "读取删除决定失败")
		try.RejectIf(decisions != 0, platform.CodeConflict, false, "资源已有持久删除决定，不能取消")
		err := tx.QueryRowContext(ctx, `SELECT plan_id,deletion_fence,reference_generation FROM manual_cleanup_marks WHERE asset_id=?`, expected.AssetId).Scan(&markPlan, &markFence, &markGeneration)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return mapMediaDBError(err, "读取计划标记失败")
		}
		ownMark := err == nil && markPlan == plan.PlanId
		try.RejectIf(plan.State == gen.CleanupPlanState("waiting") && !ownMark, platform.CodeIntegrityError, false, "待删除计划缺精确标记")
		try.RejectIf(plan.State == gen.CleanupPlanState("proposed") && ownMark, platform.CodeIntegrityError, false, "未确认计划出现删除标记")
		if ownMark {
			var markDeleteBytes sql.NullInt64
			var markDecidedAt sql.NullString
			try.Detail(tx.QueryRowContext(ctx, `SELECT delete_bytes,decided_at FROM manual_cleanup_marks WHERE asset_id=? AND plan_id=?`, expected.AssetId, plan.PlanId).Scan(&markDeleteBytes, &markDecidedAt), mapMediaDBError, "读取计划删除决定失败")
			try.RejectIf(markDeleteBytes.Valid || markDecidedAt.Valid, platform.CodeConflict, false, "资源已有持久删除决定，不能取消")
		}
		if !ownMark {
			asset, fence, generation := try.Triple(s.readCleanupAsset(ctx, tx, op.Actor.SiteID, expected.AssetId))
			try.RejectIf(asset.Ref != expected, platform.CodeIntegrityError, false, "未标记计划项的资产改变")
			if markPlan == "" {
				try.RejectIf(asset.State != gen.AssetStateReady, platform.CodeIntegrityError, false, "未标记计划项出现未知删除状态")
			} else {
				other := try.Value(s.readCleanupPlan(ctx, tx, op, markPlan))
				try.RejectIf((other.State != gen.CleanupPlanState("confirmed") && other.State != gen.CleanupPlanState("waiting") && other.State != gen.CleanupPlanState("blocked")) || !slices.Contains(other.Assets, expected) || string(asset.State) != "delete_pending" || fence != markFence || generation != markGeneration, platform.CodeIntegrityError, false, "其他计划标记缺精确保护")
			}
			continue
		}
		asset, fence, generation := try.Triple(s.readCleanupAsset(ctx, tx, op.Actor.SiteID, expected.AssetId))
		try.RejectIf(asset.Ref != expected || string(asset.State) != "delete_pending" || fence != markFence || generation != markGeneration, platform.CodeIntegrityError, false, "计划标记与资源水位不符")
		try.Check(advanceReferenceGeneration(ctx, tx, expected.AssetId, true))
		asset.State = gen.AssetStateReady
		raw := try.Value(platform.CanonicalJSON(asset))
		changed, err := tx.ExecContext(ctx, `UPDATE assets SET state='ready',asset_json=?,updated_at=? WHERE asset_id=? AND site_id=? AND state='delete_pending'`, string(raw), platform.Now(), expected.AssetId, op.Actor.SiteID)
		try.Detail(err, mapMediaDBError, "解除删除状态失败")
		count, err := changed.RowsAffected()
		try.RejectIf(err != nil || count != 1, platform.CodeConflict, false, "解除删除状态发生竞争")
		changed, err = tx.ExecContext(ctx, `DELETE FROM manual_cleanup_marks WHERE asset_id=? AND plan_id=? AND deletion_fence=? AND reference_generation=?`, expected.AssetId, plan.PlanId, markFence, markGeneration)
		try.Detail(err, mapMediaDBError, "解除人工删除标记失败")
		count, err = changed.RowsAffected()
		try.RejectIf(err != nil || count != 1, platform.CodeConflict, false, "解除人工删除标记发生竞争")
	}
	return s.transitionCleanupPlan(ctx, tx, op, plan, gen.CleanupPlanState("cancelled"))
}

func CancelManualCleanup(ctx context.Context, op platform.OperationContext, input CancelManualCleanupInput) (_ CancelManualCleanupResult, caught error) {
	defer try.Return(&caught)
	s := try.Value(cleanupStore(op, true))
	hash := try.Value(cleanupRequestHash(op, "cancel", input))
	var original CancelManualCleanupResult
	if found, err := s.readCleanupReceipt(ctx, s.db, op, hash, "cancel", &original); found || err != nil {
		return original, err
	}
	plan := try.Value(s.readCleanupPlan(ctx, s.db, op, input.PlanId))
	work, cancel := try.Pair(s.mediaWriteContext(ctx, op))
	defer cancel()
	release := s.lockReferenceAssets(plan.Assets)
	defer release()
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(work, nil)
	try.Detail(err, mapMediaDBError, "开始取消计划事务失败")
	defer tx.Rollback()
	if found, err := s.readCleanupReceipt(work, tx, op, hash, "cancel", &original); found || err != nil {
		return original, err
	}
	current := try.Value(s.readCleanupPlan(work, tx, op, input.PlanId))
	try.Check(s.cancelCleanupPlan(work, tx, op, current))
	result := CancelManualCleanupResult{Cancelled: true}
	try.Check(writeCleanupReceipt(work, tx, op, hash, "cancel", input.PlanId, result))
	try.Detail(tx.Commit(), mapMediaDBError, "提交取消计划失败")
	return result, nil
}

func (s *localBlobStore) referenceCleanupAssets(ctx context.Context, op platform.OperationContext, siteID Identifier, requested, base []gen.AssetVersionRef) (_ []gen.AssetVersionRef, _ []Identifier, caught error) {
	defer try.Return(&caught)
	byID := make(map[string]gen.AssetVersionRef)
	for _, asset := range base {
		byID[asset.AssetId] = asset
	}
	planSet := make(map[string]bool)
	for _, asset := range requested {
		for _, id := range try.Value(s.assetCleanupPlans(ctx, s.db, asset.AssetId)) {
			planSet[id] = true
		}
	}
	planIDs := make([]Identifier, 0, len(planSet))
	for id := range planSet {
		planIDs = append(planIDs, id)
	}
	slices.Sort(planIDs)
	planOp := op
	planOp.Actor.SiteID = siteID
	for _, id := range planIDs {
		for _, asset := range try.Value(s.readCleanupPlan(ctx, s.db, planOp, id)).Assets {
			if existing, found := byID[asset.AssetId]; found && existing != asset {
				return nil, nil, platform.NewError(platform.CodeIntegrityError, false, "相交计划不可变资产材料冲突")
			}
			byID[asset.AssetId] = asset
		}
	}
	assets := make([]gen.AssetVersionRef, 0, len(byID))
	for _, asset := range byID {
		assets = append(assets, asset)
	}
	slices.SortFunc(assets, func(a, b gen.AssetVersionRef) int { return strings.Compare(a.AssetId, b.AssetId) })
	return assets, planIDs, nil
}

func (s *localBlobStore) assetCleanupPlans(ctx context.Context, q sqlExecer, assetID Identifier) (_ []Identifier, caught error) {
	defer try.Return(&caught)
	rows, err := q.QueryContext(ctx, `SELECT p.plan_id FROM manual_cleanup_plans p JOIN manual_cleanup_assets a ON a.plan_id=p.plan_id WHERE a.asset_id=? AND p.state IN ('proposed','confirmed','waiting','blocked') ORDER BY p.plan_id`, assetID)
	try.Detail(err, mapMediaDBError, "读取相交人工计划失败")
	defer rows.Close()
	ids := []Identifier{}
	for rows.Next() {
		var id string
		try.Detail(rows.Scan(&id), mapMediaDBError, "读取人工计划身份失败")
		ids = append(ids, id)
	}
	try.Detail(rows.Err(), mapMediaDBError, "遍历相交人工计划失败")
	return ids, nil
}

func (s *localBlobStore) cancelReferenceCleanupPlans(ctx context.Context, tx *sql.Tx, op platform.OperationContext, siteID Identifier, requested, locked []gen.AssetVersionRef, planIDs []Identifier) (caught error) {
	defer try.Return(&caught)
	allowed := make(map[string]bool)
	for _, id := range planIDs {
		allowed[id] = true
	}
	lockedByID := make(map[string]gen.AssetVersionRef)
	for _, asset := range locked {
		lockedByID[asset.AssetId] = asset
	}
	for _, asset := range requested {
		for _, id := range try.Value(s.assetCleanupPlans(ctx, tx, asset.AssetId)) {
			try.RejectIf(!allowed[id], platform.CodeLocked, false, "锁定后出现新的相交人工计划")
		}
	}
	planOp := op
	planOp.Actor.SiteID = siteID
	for _, id := range planIDs {
		plan := try.Value(s.readCleanupPlan(ctx, tx, planOp, id))
		for _, asset := range plan.Assets {
			try.RejectIf(lockedByID[asset.AssetId] != asset, platform.CodeLocked, false, "人工计划完整资产不在已持有锁集合")
		}
		try.Check(s.cancelCleanupPlan(ctx, tx, planOp, plan))
	}
	return nil
}

func ListCleanupPlans(ctx context.Context, op platform.OperationContext, _ ListCleanupPlansInput) (_ ListCleanupPlansResult, caught error) {
	defer try.Return(&caught)
	s := try.Value(cleanupStore(op, true))
	result := ListCleanupPlansResult{Plans: []gen.CleanupPlan{}}
	for rows, queryErr := range platform.Rows(s.db.QueryContext(ctx, `SELECT CASE WHEN length(CAST(plan_json AS BLOB))<=16777216 THEN plan_json ELSE NULL END,plan_hash FROM manual_cleanup_plans WHERE site_id=? AND data_epoch=? AND state IN ('proposed','confirmed','waiting','blocked') ORDER BY created_at DESC LIMIT 100`, op.Actor.SiteID, op.DataEpoch)) {
		try.Detail(queryErr, mapMediaDBError, "读取人工计划列表失败")
		var raw sql.NullString
		var digest string
		try.Detail(rows.Scan(&raw, &digest), mapMediaDBError, "读取人工计划列表失败")
		var plan gen.CleanupPlan
		try.RejectIf(!raw.Valid || platform.HashBytes([]byte(raw.String)) != digest || json.Unmarshal([]byte(raw.String), &plan) != nil, platform.CodeIntegrityError, false, "人工计划原材料损坏")
		result.Plans = append(result.Plans, plan)
	}
	return result, nil
}

type ListUnusedAssetsInput = ListAssetsInput
type ListUnusedAssetsResult = gen.ListUnusedAssetsResult

func (s *localBlobStore) recheckAssetListingPage(ctx context.Context, op platform.OperationContext, page assetListingPage) (caught error) {
	defer try.Return(&caught)
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	try.Detail(err, mapMediaDBError, "开始未引用列表最终快照失败")
	defer tx.Rollback()
	try.RejectIf(try.Value(readAssetListingRevision(ctx, tx)) != page.Revision, platform.CodeVersionMismatch, true, "回源期间资源列表水位改变，请重新分页")
	for _, listed := range page.Assets {
		asset, fence, generation := try.Triple(s.readCleanupAsset(ctx, tx, op.Actor.SiteID, listed.Asset.Ref.AssetId))
		try.RejectIf(asset.Ref != listed.Asset.Ref || asset.State != gen.AssetStateReady || asset.Revision != listed.Asset.Revision || fence != listed.Fence || generation != listed.Generation, platform.CodeVersionMismatch, true, "回源期间资源水位变化")
	}
	try.Detail(tx.Rollback(), mapMediaDBError, "结束未引用列表最终快照失败")
	return nil
}

// ListUnusedAssets 按候选前进分页，空匹配页仍保留下一页。
func ListUnusedAssets(ctx context.Context, op platform.OperationContext, input ListUnusedAssetsInput) (_ ListUnusedAssetsResult, caught error) {
	defer try.Return(&caught)
	s, err := assetListingStore(op)
	try.Check(err)
	if input.Page.Limit == 0 {
		input.Page.Limit = 20
	}
	position, scope := try.Pair(s.readAssetListingCursor(op, input, true))
	page := try.Value(s.readAssetListingPage(ctx, op, input, position, true))
	result := ListUnusedAssetsResult{Assets: make([]gen.Asset, 0, len(page.Assets)), HistoryAffectedDocumentIds: []Identifier{}}
	history := make(map[Identifier]bool)
	for _, listed := range page.Assets {
		generation := gen.Revision(listed.Generation)
		scan := try.Value(ValidateCleanupSources(ctx, op, ValidateCleanupSourcesInput{AssetId: listed.Asset.Ref.AssetId, ExpectedGeneration: &generation}))
		sources := assetListingSources{Content: scan.Snapshot.SourceWatermarks[0].Watermark, Config: scan.Snapshot.SourceWatermarks[1].Watermark}
		if position.Sources == nil {
			position.Sources = &sources
		} else if *position.Sources != sources {
			return ListUnusedAssetsResult{}, platform.NewError(platform.CodeVersionMismatch, true, "权威引用源水位改变，请从第一页重新读取")
		}
		if !scan.SafeToDelete {
			continue
		}
		result.Assets = append(result.Assets, listed.Asset)
		for _, ref := range scan.Snapshot.HistoryReferences {
			if ref.SourceService == gen.Content {
				history[ref.SourceObjectId] = true
			}
		}
		try.RejectIf(len(history) > 10000, platform.CodeDependencyUnavailable, true, "本页历史风险超出响应预算")
	}
	try.Check(s.recheckAssetListingPage(ctx, op, page))
	for id := range history {
		result.HistoryAffectedDocumentIds = append(result.HistoryAffectedDocumentIds, id)
	}
	slices.Sort(result.HistoryAffectedDocumentIds)
	result.PageInfo, err = s.assetListingPageInfo(scope, position, page)
	try.Check(err)
	return result, nil
}
