package media

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/modules/media/internal/gen"
)

var errCleanupBlocked = errors.New("清理计划出现新的保护")

type cleanupMark struct {
	DeletionFence       int
	ReferenceGeneration int
	DeleteBytes         bool
	Decided             bool
}

type cleanupDecision struct {
	Asset       gen.Asset
	Mark        cleanupMark
	DeleteBytes bool
}

type planSite struct {
	id, site Identifier
}

// RunCleanup 执行保护期已结束的人工计划，只处理本域持久授权。
func RunCleanup(ctx context.Context, op platform.OperationContext) error {
	s, err := cleanupStore(op, false)
	if err != nil {
		return err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT plan_id,site_id FROM manual_cleanup_plans WHERE data_epoch=? AND state='waiting' AND julianday(json_extract(plan_json,'$.notBefore'))<=julianday(?) ORDER BY created_at LIMIT 10`, op.DataEpoch, time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		return mapMediaDBError(err, "读取到期清理计划失败")
	}
	plans := []planSite{}
	for rows.Next() {
		var plan planSite
		if err := rows.Scan(&plan.id, &plan.site); err != nil {
			rows.Close()
			return mapMediaDBError(err, "读取清理计划站点失败")
		}
		plans = append(plans, plan)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return mapMediaDBError(err, "遍历到期清理计划失败")
	}
	for _, plan := range plans {
		if err := ctx.Err(); err != nil {
			return err
		}
		planOp := op
		planOp.Actor.SiteID = plan.site
		if err := s.executeCleanupPlan(ctx, planOp, plan.id); err != nil && !errors.Is(err, errCleanupBlocked) {
			return err
		}
	}
	return nil
}

func (s *localBlobStore) executeCleanupPlan(ctx context.Context, op platform.OperationContext, planID Identifier) error {
	plan, err := s.readCleanupPlan(ctx, s.db, op, planID)
	if err != nil {
		return err
	}
	if plan.State != gen.CleanupPlanState("waiting") || time.Now().UTC().Before(plan.NotBefore) {
		return nil
	}
	marks, err := s.readCleanupMarks(ctx, s.db, planID)
	if err != nil {
		return err
	}
	if len(marks) != len(plan.Assets) {
		return platform.NewError(platform.CodeIntegrityError, false, "清理计划缺完整标记")
	}
	allDecided := len(marks) == len(plan.Assets)
	for _, expected := range plan.Assets {
		mark, found := marks[expected.AssetId]
		if !found || (!mark.Decided && allDecided) {
			allDecided = false
		} else if mark.Decided != allDecided {
			return platform.NewError(platform.CodeIntegrityError, false, "清理计划删除决定不完整")
		}
	}
	if allDecided {
		decisions := make([]cleanupDecision, 0, len(plan.Assets))
		for _, expected := range plan.Assets {
			mark := marks[expected.AssetId]
			asset, fence, generation, err := s.readCleanupAsset(ctx, s.db, op.Actor.SiteID, expected.AssetId)
			if err != nil {
				return err
			}
			if fence != mark.DeletionFence || generation != mark.ReferenceGeneration {
				return platform.NewError(platform.CodeIntegrityError, false, "已决定清理的资源水位改变")
			}
			decisions = append(decisions, cleanupDecision{Asset: asset, Mark: mark, DeleteBytes: mark.DeleteBytes})
		}
		return s.finishCleanup(ctx, op, plan, decisions)
	}
	for _, expected := range plan.Assets {
		mark := marks[expected.AssetId]
		generation := gen.Revision(mark.ReferenceGeneration)
		scan, err := ValidateCleanupSources(ctx, op, ValidateCleanupSourcesInput{AssetId: expected.AssetId, ExpectedGeneration: &generation})
		if err != nil {
			return err
		}
		original, err := s.readCleanupSnapshot(ctx, s.db, planID, expected.AssetId)
		if err != nil {
			return err
		}
		if !scan.SafeToDelete || !sameCleanupHistory(original.HistoryReferences, scan.Snapshot.HistoryReferences) {
			return s.blockCleanupPlan(ctx, op, plan)
		}
	}
	decisions, err := s.decideCleanup(ctx, op, plan, marks)
	if errors.Is(err, errCleanupBlocked) {
		return s.blockCleanupPlan(ctx, op, plan)
	}
	if err != nil {
		return err
	}
	return s.finishCleanup(ctx, op, plan, decisions)
}

func sameCleanupHistory(left, right []gen.AssetReference) bool {
	a, errA := platform.CanonicalJSON(left)
	b, errB := platform.CanonicalJSON(right)
	return errA == nil && errB == nil && string(a) == string(b)
}

func (s *localBlobStore) readCleanupMarks(ctx context.Context, q sqlExecer, planID Identifier) (map[Identifier]cleanupMark, error) {
	rows, err := q.QueryContext(ctx, `SELECT asset_id,deletion_fence,reference_generation,delete_bytes,decided_at FROM manual_cleanup_marks WHERE plan_id=?`, planID)
	if err != nil {
		return nil, mapMediaDBError(err, "读取清理标记失败")
	}
	defer rows.Close()
	marks := map[Identifier]cleanupMark{}
	for rows.Next() {
		var id Identifier
		var mark cleanupMark
		var deleteBytes sql.NullInt64
		var decidedAt sql.NullString
		if err := rows.Scan(&id, &mark.DeletionFence, &mark.ReferenceGeneration, &deleteBytes, &decidedAt); err != nil {
			return nil, mapMediaDBError(err, "读取清理标记失败")
		}
		mark.Decided = decidedAt.Valid
		if deleteBytes.Valid {
			mark.DeleteBytes = deleteBytes.Int64 == 1
		}
		marks[id] = mark
	}
	return marks, mapMediaDBError(rows.Err(), "遍历清理标记失败")
}

func (s *localBlobStore) readCleanupSnapshot(ctx context.Context, q sqlExecer, planID, assetID Identifier) (gen.ReferenceSnapshot, error) {
	var raw, digest string
	var snapshot gen.ReferenceSnapshot
	err := q.QueryRowContext(ctx, `SELECT CASE WHEN length(CAST(snapshot_json AS BLOB))<=16777216 THEN snapshot_json ELSE NULL END,snapshot_hash FROM manual_cleanup_assets WHERE plan_id=? AND asset_id=?`, planID, assetID).Scan(&raw, &digest)
	if err != nil {
		return snapshot, mapMediaDBError(err, "读取清理原扫描失败")
	}
	if raw == "" || platform.HashBytes([]byte(raw)) != digest || json.Unmarshal([]byte(raw), &snapshot) != nil || snapshot.AssetId != assetID {
		return snapshot, platform.NewError(platform.CodeIntegrityError, false, "清理原扫描材料损坏")
	}
	return snapshot, nil
}

func (s *localBlobStore) decideCleanup(ctx context.Context, op platform.OperationContext, plan gen.CleanupPlan, marks map[Identifier]cleanupMark) ([]cleanupDecision, error) {
	work, cancel, err := s.mediaWriteContext(ctx, op)
	if err != nil {
		return nil, err
	}
	defer cancel()
	release := s.lockReferenceAssets(plan.Assets)
	defer release()
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(work, nil)
	if err != nil {
		return nil, mapMediaDBError(err, "开始清理决定事务失败")
	}
	defer tx.Rollback()
	current, err := s.readCleanupPlan(work, tx, op, plan.PlanId)
	if err != nil {
		return nil, err
	}
	if current.Revision != plan.Revision || current.State != plan.State || !current.NotBefore.Equal(plan.NotBefore) || !slices.Equal(current.Assets, plan.Assets) {
		return nil, platform.NewError(platform.CodeConflict, false, "清理计划在决定前已变化")
	}
	if time.Now().UTC().Before(current.NotBefore) {
		return nil, platform.NewError(platform.CodeLocked, false, "清理保护期尚未结束")
	}
	byteOwners := map[Hash]bool{}
	ownersBySHA := map[Hash]int{}
	for _, asset := range current.Assets {
		ownersBySHA[asset.Sha256]++
	}
	decisions := make([]cleanupDecision, 0, len(current.Assets))
	for _, expected := range current.Assets {
		mark := marks[expected.AssetId]
		asset, fence, generation, err := s.readCleanupAsset(work, tx, op.Actor.SiteID, expected.AssetId)
		if err != nil {
			return nil, err
		}
		var protections, readers, existing int
		err = tx.QueryRowContext(work, `SELECT (SELECT COUNT(*) FROM asset_current_references WHERE asset_id=?)+(SELECT COUNT(*) FROM reference_pin_assets p JOIN reference_sources s ON s.pin_id=p.pin_id WHERE p.asset_id=? AND s.state='pending'),(SELECT COUNT(*) FROM asset_reader_leases WHERE asset_id=? AND expires_at_ns>?),(SELECT COUNT(*) FROM blob_journal WHERE asset_id=? AND event='DELETING')`, expected.AssetId, expected.AssetId, expected.AssetId, time.Now().UnixNano(), expected.AssetId).Scan(&protections, &readers, &existing)
		if err != nil {
			return nil, mapMediaDBError(err, "核对清理保护失败")
		}
		if asset.Ref != expected || asset.State != gen.AssetState("delete_pending") || fence != mark.DeletionFence || generation != mark.ReferenceGeneration || protections != 0 || readers != 0 || existing != 0 {
			return nil, errCleanupBlocked
		}
		var shared int
		if err := tx.QueryRowContext(work, `SELECT COUNT(*) FROM assets WHERE site_id=? AND sha256=? AND state<>'deleted'`, op.Actor.SiteID, expected.Sha256).Scan(&shared); err != nil {
			return nil, mapMediaDBError(err, "核对共享资源文件失败")
		}
		deleteBytes := shared == ownersBySHA[expected.Sha256] && !byteOwners[expected.Sha256]
		if deleteBytes {
			byteOwners[expected.Sha256] = true
		}
		changed, err := tx.ExecContext(work, `UPDATE manual_cleanup_marks SET delete_bytes=?,decided_at=? WHERE asset_id=? AND plan_id=? AND deletion_fence=? AND reference_generation=? AND delete_bytes IS NULL`, deleteBytes, platform.Now(), expected.AssetId, current.PlanId, mark.DeletionFence, mark.ReferenceGeneration)
		if err != nil {
			return nil, mapMediaDBError(err, "保存清理决定失败")
		}
		count, err := changed.RowsAffected()
		if err != nil || count != 1 {
			return nil, platform.NewError(platform.CodeConflict, false, "清理标记已存在其他决定")
		}
		if err := appendJournal(work, tx, blobJournalDeleting, op.Actor.SiteID, current.PlanId, expected.Sha256, expected.AssetId); err != nil {
			return nil, err
		}
		decisions = append(decisions, cleanupDecision{Asset: asset, Mark: cleanupMark{DeletionFence: mark.DeletionFence, ReferenceGeneration: mark.ReferenceGeneration, DeleteBytes: deleteBytes, Decided: true}, DeleteBytes: deleteBytes})
	}
	for _, decision := range decisions {
		if !decision.DeleteBytes {
			continue
		}
		var shared int
		if err := tx.QueryRowContext(work, `SELECT COUNT(*) FROM assets WHERE site_id=? AND sha256=? AND state<>'deleted' AND asset_id NOT IN (SELECT asset_id FROM manual_cleanup_marks WHERE plan_id=?)`, op.Actor.SiteID, decision.Asset.Ref.Sha256, current.PlanId).Scan(&shared); err != nil {
			return nil, mapMediaDBError(err, "复核共享资源文件失败")
		}
		if shared != 0 {
			return nil, platform.NewError(platform.CodeIntegrityError, false, "清理计划包含不同SHA的共享资源")
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, mapMediaDBError(err, "提交清理决定失败")
	}
	return decisions, nil
}

func (s *localBlobStore) blockCleanupPlan(ctx context.Context, op platform.OperationContext, plan gen.CleanupPlan) error {
	work, cancel, err := s.mediaWriteContext(ctx, op)
	if err != nil {
		return err
	}
	defer cancel()
	release := s.lockReferenceAssets(plan.Assets)
	defer release()
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(work, nil)
	if err != nil {
		return mapMediaDBError(err, "开始阻断清理计划失败")
	}
	defer tx.Rollback()
	current, err := s.readCleanupPlan(work, tx, op, plan.PlanId)
	if err != nil {
		return err
	}
	if current.Revision != plan.Revision || current.State != plan.State {
		return nil
	}
	if err := s.transitionCleanupPlan(work, tx, op, current, gen.CleanupPlanState("blocked")); err != nil {
		return err
	}
	return mapMediaDBError(tx.Commit(), "提交阻断清理计划失败")
}

func (s *localBlobStore) finishCleanup(ctx context.Context, op platform.OperationContext, plan gen.CleanupPlan, decisions []cleanupDecision) error {
	work, cancel, err := s.mediaWriteContext(ctx, op)
	if err != nil {
		return err
	}
	defer cancel()
	release := s.lockReferenceAssets(plan.Assets)
	defer release()
	s.mu.Lock()
	defer s.mu.Unlock()
	current, err := s.readCleanupPlan(ctx, s.db, op, plan.PlanId)
	if err != nil {
		return err
	}
	if current.State != gen.CleanupPlanState("waiting") || current.Revision != plan.Revision {
		return platform.NewError(platform.CodeConflict, false, "清理计划在完成前已变化")
	}
	for _, decision := range decisions {
		asset, fence, generation, err := s.readCleanupAsset(ctx, s.db, op.Actor.SiteID, decision.Asset.Ref.AssetId)
		if err != nil {
			return err
		}
		if asset.Ref != decision.Asset.Ref || fence != decision.Mark.DeletionFence || generation != decision.Mark.ReferenceGeneration {
			return platform.NewError(platform.CodeIntegrityError, false, "待完成清理的资源或水位改变")
		}
		if decision.DeleteBytes {
			if err := s.removeCleanupBlob(ctx, decision.Asset); err != nil {
				return err
			}
		}
	}
	tx, err := s.db.BeginTx(work, nil)
	if err != nil {
		return mapMediaDBError(err, "开始完成清理事务失败")
	}
	defer tx.Rollback()
	currentPlan, err := s.readCleanupPlan(work, tx, op, plan.PlanId)
	if err != nil {
		return err
	}
	if currentPlan.State == gen.CleanupPlanState("deleted") {
		return mapMediaDBError(tx.Commit(), "确认旧版清理已完成")
	}
	for _, decision := range decisions {
		asset := decision.Asset
		asset.State = gen.AssetState("deleted")
		asset.Revision++
		raw, err := platform.CanonicalJSON(asset)
		if err != nil {
			return platform.NewError(platform.CodeIntegrityError, false, "已删除资源无法编码")
		}
		changed, err := tx.ExecContext(work, `UPDATE assets SET state='deleted',asset_json=?,updated_at=? WHERE asset_id=? AND site_id=? AND state='delete_pending'`, string(raw), platform.Now(), asset.Ref.AssetId, op.Actor.SiteID)
		if err != nil {
			return mapMediaDBError(err, "提交资源删除状态失败")
		}
		count, err := changed.RowsAffected()
		if err != nil || count != 1 {
			return platform.NewError(platform.CodeIntegrityError, false, "已决定删除的资源状态竞争")
		}
		changed, err = tx.ExecContext(work, `DELETE FROM manual_cleanup_marks WHERE asset_id=? AND plan_id=? AND deletion_fence=? AND reference_generation=?`, asset.Ref.AssetId, plan.PlanId, decision.Mark.DeletionFence, decision.Mark.ReferenceGeneration)
		if err != nil {
			return mapMediaDBError(err, "移除清理标记失败")
		}
		count, err = changed.RowsAffected()
		if err != nil || count != 1 {
			return platform.NewError(platform.CodeIntegrityError, false, "清理完成缺精确标记")
		}
		if err := PublishAssetEvent(work, op, PublishAssetEventInput{Tx: tx, Asset: asset, EventID: platform.NewIdentifier(), OccurredAt: platform.Now(), ReferenceGeneration: decision.Mark.ReferenceGeneration}); err != nil {
			return err
		}
	}
	if err := s.transitionCleanupPlan(work, tx, op, current, gen.CleanupPlanState("deleted")); err != nil {
		return err
	}
	return mapMediaDBError(tx.Commit(), "提交清理完成状态失败")
}

func (s *localBlobStore) removeCleanupBlob(ctx context.Context, asset gen.Asset) error {
	ref := asset.Ref
	root, err := s.openMediaRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	name := "blobs/" + asset.SiteId + "/" + ref.Sha256[:2] + "/" + s.libraryFileName(asset.SiteId, ref.Sha256)
	if _, err := root.Lstat(name); errors.Is(err, os.ErrNotExist) {
		return syncDirectory(filepath.Dir(s.blobPath(asset.SiteId, ref.Sha256)))
	} else if err != nil {
		return platform.NewError(platform.CodeDependencyUnavailable, true, "读取待删除资源失败")
	}
	file, err := openMediaRegular(root, s.root, name, os.O_RDONLY)
	if err != nil {
		return err
	}
	digest := sha256.New()
	size, readErr := io.CopyBuffer(digest, chunkContextReader{ctx, file}, make([]byte, hashBufferSize))
	after, statErr := file.Stat()
	file.Close()
	if readErr != nil || statErr != nil {
		return mapMediaDBError(readErr, "核对待删除资源失败")
	}
	actual, err := root.Lstat(name)
	if err != nil || !os.SameFile(after, actual) || size != int64(ref.ByteSize) || hex.EncodeToString(digest.Sum(nil)) != ref.Sha256 {
		return platform.NewError(platform.CodeIntegrityError, false, "待删除资源摘要或长度不符")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := root.Remove(name); err != nil {
		return platform.NewError(platform.CodeDependencyUnavailable, true, "删除资源文件失败")
	}
	return syncDirectory(filepath.Dir(s.blobPath(asset.SiteId, ref.Sha256)))
}

// RecoverCleanup 在启动入口开放前收敛已持久删除决定。
func RecoverCleanup(ctx context.Context, op platform.OperationContext) error {
	s, err := cleanupStore(op, false)
	if err != nil {
		return err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT p.plan_id,p.site_id FROM manual_cleanup_plans p WHERE p.data_epoch=? AND (p.state='confirmed' OR (p.state='waiting' AND EXISTS(SELECT 1 FROM manual_cleanup_marks m WHERE m.plan_id=p.plan_id AND m.decided_at IS NOT NULL)))`, op.DataEpoch)
	if err != nil {
		return mapMediaDBError(err, "读取待恢复清理计划失败")
	}
	plans := []planSite{}
	for rows.Next() {
		var plan planSite
		if err := rows.Scan(&plan.id, &plan.site); err != nil {
			rows.Close()
			return mapMediaDBError(err, "读取清理恢复站点失败")
		}
		plans = append(plans, plan)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return mapMediaDBError(err, "遍历清理恢复计划失败")
	}
	for _, plan := range plans {
		planOp := op
		planOp.Actor.SiteID = plan.site
		current, err := s.readCleanupPlan(ctx, s.db, planOp, plan.id)
		if err != nil {
			return err
		}
		marks, err := s.readCleanupMarks(ctx, s.db, plan.id)
		if err != nil {
			return err
		}
		if len(marks) != len(current.Assets) {
			return platform.NewError(platform.CodeIntegrityError, false, "清理恢复计划缺完整标记")
		}
		if current.State == gen.CleanupPlanState("confirmed") {
			work, cancel, err := s.mediaWriteContext(ctx, planOp)
			if err != nil {
				return err
			}
			release := s.lockReferenceAssets(current.Assets)
			s.mu.Lock()
			tx, beginErr := s.db.BeginTx(work, nil)
			err = beginErr
			if beginErr == nil {
				defer tx.Rollback()
				err = s.transitionCleanupPlan(work, tx, planOp, current, gen.CleanupPlanState("waiting"))
				if err == nil {
					err = tx.Commit()
				}
			}
			s.mu.Unlock()
			release()
			cancel()
			if err != nil {
				return mapMediaDBError(err, "迁移旧版已确认清理计划失败")
			}
			current, err = s.readCleanupPlan(ctx, s.db, planOp, plan.id)
			if err != nil {
				return err
			}
		}
		decisions := make([]cleanupDecision, 0, len(current.Assets))
		allDecided := true
		for _, asset := range current.Assets {
			mark := marks[asset.AssetId]
			if _, found := marks[asset.AssetId]; !found {
				return platform.NewError(platform.CodeIntegrityError, false, "清理恢复计划缺完整标记")
			}
			allDecided = allDecided && mark.Decided
			if !mark.Decided {
				continue
			}
			value, _, _, err := s.readCleanupAsset(ctx, s.db, plan.site, asset.AssetId)
			if err != nil {
				return err
			}
			decisions = append(decisions, cleanupDecision{Asset: value, Mark: mark, DeleteBytes: mark.DeleteBytes})
		}
		if allDecided {
			if err := s.finishCleanup(ctx, planOp, current, decisions); err != nil {
				return err
			}
		}
	}
	return s.recoverLegacyCleanup(ctx, op)
}

func (s *localBlobStore) recoverLegacyCleanup(ctx context.Context, op platform.OperationContext) error {
	rows, err := s.db.QueryContext(ctx, `SELECT p.plan_id,p.site_id FROM manual_cleanup_plans p JOIN manual_cleanup_executions e ON e.plan_id=p.plan_id WHERE p.data_epoch=? AND p.state='waiting'`, op.DataEpoch)
	if err != nil {
		return mapMediaDBError(err, "读取旧版清理决定失败")
	}
	type planSite struct {
		id, site Identifier
	}
	plans := []planSite{}
	for rows.Next() {
		var plan planSite
		if err := rows.Scan(&plan.id, &plan.site); err != nil {
			rows.Close()
			return mapMediaDBError(err, "读取旧版清理站点失败")
		}
		plans = append(plans, plan)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return mapMediaDBError(err, "遍历旧版清理决定失败")
	}
	for _, plan := range plans {
		planOp := op
		planOp.Actor.SiteID = plan.site
		current, err := s.readCleanupPlan(ctx, s.db, planOp, plan.id)
		if err != nil {
			return err
		}
		if err := s.finishLegacyCleanup(ctx, planOp, current); err != nil {
			return err
		}
	}
	return nil
}

func (s *localBlobStore) finishLegacyCleanup(ctx context.Context, op platform.OperationContext, plan gen.CleanupPlan) error {
	work, cancel, err := s.mediaWriteContext(ctx, op)
	if err != nil {
		return err
	}
	defer cancel()
	var resultRaw, resultHash sql.NullString
	err = s.db.QueryRowContext(ctx, `SELECT result_json,result_hash FROM manual_cleanup_executions WHERE plan_id=?`, plan.PlanId).Scan(&resultRaw, &resultHash)
	if err != nil {
		return mapMediaDBError(err, "读取旧版清理结果失败")
	}
	if resultRaw.Valid != resultHash.Valid || (resultRaw.Valid && platform.HashBytes([]byte(resultRaw.String)) != resultHash.String) {
		return platform.NewError(platform.CodeIntegrityError, false, "旧版清理结果损坏")
	}
	decisions := make([]cleanupDecision, 0, len(plan.Assets))
	for _, expected := range plan.Assets {
		var raw, digest, markPlan string
		var fence, generation int
		if err := s.db.QueryRowContext(ctx, `SELECT d.decision_json,d.decision_hash,m.plan_id,m.deletion_fence,m.reference_generation FROM manual_cleanup_deletions d JOIN manual_cleanup_marks m ON m.asset_id=d.asset_id WHERE d.plan_id=? AND d.asset_id=?`, plan.PlanId, expected.AssetId).Scan(&raw, &digest, &markPlan, &fence, &generation); err != nil {
			return mapMediaDBError(err, "读取旧版逐资源决定失败")
		}
		var decision struct {
			PlanID      Identifier `json:"planId"`
			Asset       gen.Asset  `json:"asset"`
			Mark        cleanupMark
			DeleteBytes bool `json:"deleteBytes"`
		}
		if platform.HashBytes([]byte(raw)) != digest || json.Unmarshal([]byte(raw), &decision) != nil || decision.PlanID != plan.PlanId || decision.Asset.Ref != expected || decision.Asset.SiteId != op.Actor.SiteID || decision.Asset.State != gen.AssetState("delete_pending") || markPlan != plan.PlanId || decision.Mark.DeletionFence != fence || decision.Mark.ReferenceGeneration != generation {
			return platform.NewError(platform.CodeIntegrityError, false, "旧版逐资源删除决定损坏")
		}
		decision.Mark.Decided = true
		decisions = append(decisions, cleanupDecision{Asset: decision.Asset, Mark: decision.Mark, DeleteBytes: decision.DeleteBytes})
	}
	var count int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM manual_cleanup_deletions WHERE plan_id=?`, plan.PlanId).Scan(&count); err != nil || count != len(plan.Assets) {
		return platform.NewError(platform.CodeIntegrityError, false, "旧版删除决定资产集合不完整")
	}
	byteOwners := map[Hash]bool{}
	for _, decision := range decisions {
		if decision.DeleteBytes {
			if byteOwners[decision.Asset.Ref.Sha256] {
				return platform.NewError(platform.CodeIntegrityError, false, "旧版共享资源删除决定重复")
			}
			byteOwners[decision.Asset.Ref.Sha256] = true
		}
	}
	result := struct {
		DeletedAssetIds []Identifier `json:"deletedAssetIds"`
		BlockedAssetIds []Identifier `json:"blockedAssetIds"`
	}{DeletedAssetIds: make([]Identifier, 0, len(plan.Assets)), BlockedAssetIds: []Identifier{}}
	for _, asset := range plan.Assets {
		result.DeletedAssetIds = append(result.DeletedAssetIds, asset.AssetId)
	}
	resultJSON, err := platform.CanonicalJSON(result)
	if err != nil {
		return platform.NewError(platform.CodeIntegrityError, false, "旧版清理结果无法编码")
	}
	if resultRaw.Valid && resultRaw.String != string(resultJSON) {
		return platform.NewError(platform.CodeIntegrityError, false, "旧版清理结果损坏")
	} else {
		resultRaw.String, resultHash.String = string(resultJSON), platform.HashBytes(resultJSON)
	}
	release := s.lockReferenceAssets(plan.Assets)
	defer release()
	s.mu.Lock()
	defer s.mu.Unlock()
	if plan.State == gen.CleanupPlanState("waiting") {
		for _, decision := range decisions {
			if decision.DeleteBytes {
				if err := s.removeCleanupBlob(ctx, decision.Asset); err != nil {
					return err
				}
			}
		}
	}
	tx, err := s.db.BeginTx(work, nil)
	if err != nil {
		return mapMediaDBError(err, "开始旧版清理完成事务失败")
	}
	defer tx.Rollback()
	for _, decision := range decisions {
		asset := decision.Asset
		asset.State = gen.AssetState("deleted")
		asset.Revision++
		raw, err := platform.CanonicalJSON(asset)
		if err != nil {
			return platform.NewError(platform.CodeIntegrityError, false, "旧版已删除资源无法编码")
		}
		expected := decision.Asset
		expected.State = gen.AssetState("deleted")
		expected.Revision++
		expectedRaw, err := platform.CanonicalJSON(expected)
		if err != nil {
			return platform.NewError(platform.CodeIntegrityError, false, "旧版删除终态无法编码")
		}
		current, _, _, err := s.readCleanupAsset(ctx, tx, op.Actor.SiteID, asset.Ref.AssetId)
		if err != nil {
			var failure *platform.Error
			if !errors.As(err, &failure) || failure.Code != platform.CodeLocked {
				return err
			}
			var currentRaw string
			if err := tx.QueryRowContext(ctx, `SELECT asset_json FROM assets WHERE asset_id=?`, asset.Ref.AssetId).Scan(&currentRaw); err != nil {
				return mapMediaDBError(err, "读取旧版已删除资源失败")
			}
			if string(expectedRaw) != currentRaw {
				return platform.NewError(platform.CodeIntegrityError, false, "旧版清理终态与原决定不符")
			}
			continue
		}
		if current.State != gen.AssetState("delete_pending") || current.Ref != decision.Asset.Ref || current.Revision != decision.Asset.Revision {
			return platform.NewError(platform.CodeIntegrityError, false, "旧版清理资源与原决定不符")
		}
		if _, err := tx.ExecContext(work, `UPDATE assets SET state='deleted',asset_json=?,updated_at=? WHERE asset_id=? AND site_id=? AND state='delete_pending'`, string(raw), platform.Now(), asset.Ref.AssetId, op.Actor.SiteID); err != nil {
			return mapMediaDBError(err, "提交旧版资源删除状态失败")
		}
		changed, err := tx.ExecContext(work, `DELETE FROM manual_cleanup_marks WHERE asset_id=? AND plan_id=? AND deletion_fence=? AND reference_generation=?`, asset.Ref.AssetId, plan.PlanId, decision.Mark.DeletionFence, decision.Mark.ReferenceGeneration)
		if err != nil {
			return mapMediaDBError(err, "移除旧版清理标记失败")
		}
		count, err := changed.RowsAffected()
		if err != nil || count != 1 {
			return platform.NewError(platform.CodeIntegrityError, false, "旧版清理完成缺精确标记")
		}
		if err := PublishAssetEvent(work, op, PublishAssetEventInput{Tx: tx, Asset: asset, EventID: platform.NewIdentifier(), OccurredAt: platform.Now(), ReferenceGeneration: decision.Mark.ReferenceGeneration}); err != nil {
			return err
		}
	}
	if err := s.transitionCleanupPlan(work, tx, op, plan, gen.CleanupPlanState("deleted")); err != nil {
		return err
	}
	if _, err := tx.ExecContext(work, `UPDATE manual_cleanup_executions SET result_json=?,result_hash=? WHERE plan_id=?`, resultRaw.String, resultHash.String, plan.PlanId); err != nil {
		return mapMediaDBError(err, "保存旧版清理结果失败")
	}
	return mapMediaDBError(tx.Commit(), "提交旧版清理完成状态失败")
}
