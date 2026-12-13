package media

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/media/internal/gen"
)

// RecoverBlobJournalInput 是启动恢复blob journal的输入；恢复参数由受信启动
// 装配注入，不接受请求字段。
type RecoverBlobJournalInput struct{}

// RecoverBlobJournalResult 是启动恢复blob journal的结果。
type RecoverBlobJournalResult struct {
	ConfirmedCount int `json:"confirmedCount"`
	IsolatedCount  int `json:"isolatedCount"`
}

type blobJournalRecoverer interface {
	RecoverBlobJournal(ctx context.Context) (RecoverBlobJournalResult, error)
}

// RecoverBlobJournal 在接受业务请求前独占检查本域 blob journal。
// PREPARED 且没有有效 COMMITTED 元数据的文件只进入 isolated；本函数不
// 扫描 ready 文件，也不凭文件年龄产生删除授权。
func RecoverBlobJournal(ctx context.Context, op platform.OperationContext, input RecoverBlobJournalInput) (_ RecoverBlobJournalResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(ctx == nil, platform.CodeValidation, false, "操作上下文缺失")
	try.Map(ctx.Err(), contextError)
	try.RejectIf(op.CallerService != "media", platform.CodeForbidden, false, "恢复操作调用方不合法")
	store := currentBlobStore()
	try.RejectIf(store == nil, platform.CodeDependencyUnavailable, true, "媒体私有存储尚未装配")
	recoverer, ok := store.(blobJournalRecoverer)
	try.RejectIf(!ok, platform.CodeDependencyUnavailable, true, "媒体blob恢复能力尚未装配")
	return recoverer.RecoverBlobJournal(ctx)
}

type blobJournalEvent struct {
	Event            string
	SiteID, UploadID Identifier
	SHA256           Hash
	AssetID          Identifier
}

type journalAggregate struct {
	prepared, committed   bool
	event, committedEvent blobJournalEvent
}

func (s *localBlobStore) RecoverBlobJournal(ctx context.Context) (_ RecoverBlobJournalResult, caught error) {
	defer try.Return(&caught)
	s.mu.Lock()
	defer s.mu.Unlock()
	aggregates := make(map[string]journalAggregate)
	deletions := []blobJournalEvent{}
	for rows, queryErr := range platform.Rows(s.db.QueryContext(ctx, `
		SELECT event, site_id, upload_id, sha256, asset_id FROM blob_journal ORDER BY seq`)) {
		try.Detail(queryErr, mapMediaDBError, "读取媒体journal失败")
		var event blobJournalEvent
		var assetID sql.NullString
		try.RejectIf(rows.Scan(&event.Event, &event.SiteID, &event.UploadID, &event.SHA256, &assetID) != nil, platform.CodeIntegrityError, false, "媒体journal内容不合法")
		event.AssetID = Identifier(assetID.String)
		if !validJournalEvent(event) {
			return RecoverBlobJournalResult{}, platform.NewError(platform.CodeIntegrityError, false, "媒体journal内容不合法")
		}
		key := string(event.SiteID) + "\x00" + string(event.UploadID) + "\x00" + string(event.SHA256)
		aggregate := aggregates[key]
		switch event.Event {
		case blobJournalPrepared:
			aggregate.prepared = true
			aggregate.event = event
		case blobJournalCommitted:
			if !validIdentifier(event.AssetID) {
				return RecoverBlobJournalResult{}, platform.NewError(platform.CodeIntegrityError, false, "媒体COMMITTED journal缺少资源标识")
			}
			aggregate.committed = true
			aggregate.committedEvent = event
		case blobJournalDeleting:
			deletions = append(deletions, event)
		}
		aggregates[key] = aggregate
	}

	for _, event := range deletions {
		try.Check(s.confirmCleanupDeletionLocked(ctx, event))
	}
	var result RecoverBlobJournalResult
	for _, event := range aggregates {
		if event.committed {
			if asset, ok, assetErr := s.deletedJournalAsset(ctx, event.committedEvent.AssetID); assetErr != nil {
				return RecoverBlobJournalResult{}, assetErr
			} else if ok {
				try.Check(s.confirmDeletedAssetLocked(ctx, asset))
			} else {
				try.Check(s.confirmCommittedLocked(ctx, event.committedEvent))
			}
			result.ConfirmedCount++
		} else if event.prepared {
			if isolated := try.Value(s.isolatePreparedLocked(ctx, event.event)); isolated {
				result.IsolatedCount++
			}
		}
	}
	s.blobRecovered = true
	return result, nil
}

func validJournalEvent(event blobJournalEvent) bool {
	return (event.Event == blobJournalPrepared || event.Event == blobJournalCommitted || event.Event == blobJournalDeleting) &&
		validIdentifier(event.SiteID) && validIdentifier(event.UploadID) && validHash(event.SHA256) &&
		(event.AssetID == "" || validIdentifier(event.AssetID))
}

// confirmCommittedLocked 核对 COMMITTED 记录对应的资源元数据与不可变文件。
// COMMITTED 与资源元数据同事务提交；后续deleted必须有原人工终局决定。
func (s *localBlobStore) confirmCommittedLocked(ctx context.Context, event blobJournalEvent) (caught error) {
	defer try.Return(&caught)
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT asset_json FROM assets WHERE asset_id = ?`, string(event.AssetID)).Scan(&raw)
	try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeIntegrityError, false, "COMMITTED资源元数据缺失或不一致")
	try.Detail(err, mapMediaDBError, "读取资源元数据失败")
	var asset gen.Asset
	if err := json.Unmarshal([]byte(raw), &asset); err != nil ||
		asset.SiteId != event.SiteID || asset.Ref.Sha256 != event.SHA256 || asset.Ref.AssetId != event.AssetID {
		return platform.NewError(platform.CodeIntegrityError, false, "COMMITTED资源元数据缺失或不一致")
	}
	if asset.State == gen.AssetStateDeleted {
		try.Check(s.confirmCleanupDeletionLocked(ctx, blobJournalEvent{UploadID: event.UploadID, AssetID: event.AssetID, SiteID: event.SiteID, SHA256: event.SHA256}))
		return nil
	}
	try.RejectIf(asset.State != gen.AssetStateReady, platform.CodeIntegrityError, false, "COMMITTED资源生命周期不合法")
	actualHash, _, err := hashFile(s.blobPath(event.SiteID, event.SHA256))
	try.RejectIf(err != nil || actualHash != event.SHA256, platform.CodeIntegrityError, false, "COMMITTED blob完整性校验失败")
	return nil
}

// confirmCleanupDeletionLocked 同时接受新版本地决定和旧版jobs执行决定。
func (s *localBlobStore) confirmCleanupDeletionLocked(ctx context.Context, event blobJournalEvent) (caught error) {
	defer try.Return(&caught)
	var count int
	try.Detail(s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM manual_cleanup_deletions d JOIN manual_cleanup_executions e ON e.plan_id=d.plan_id JOIN assets a ON a.asset_id=d.asset_id WHERE d.plan_id=? AND d.asset_id=? AND a.site_id=? AND a.sha256=? AND e.result_json IS NOT NULL`, event.UploadID, event.AssetID, event.SiteID, event.SHA256).Scan(&count), mapMediaDBError, "核对旧版DELETING决定失败")
	if count == 1 {
		return nil
	}
	try.Detail(s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM manual_cleanup_plans p JOIN manual_cleanup_assets a ON a.plan_id=p.plan_id JOIN assets x ON x.asset_id=a.asset_id JOIN reference_objects r ON r.asset_id=x.asset_id WHERE p.plan_id=? AND p.state='deleted' AND a.asset_id=? AND x.site_id=? AND x.sha256=? AND x.state='deleted' AND a.reference_generation=r.reference_generation AND a.deletion_fence=r.deletion_fence`, event.UploadID, event.AssetID, event.SiteID, event.SHA256).Scan(&count), mapMediaDBError, "核对本域DELETING决定失败")
	try.RejectIf(count != 1, platform.CodeIntegrityError, false, "DELETING缺精确人工批准终局决定")
	return nil
}

// confirmDeletedAssetLocked 核对已删除资源仍属于精确计划与不可变资源。
func (s *localBlobStore) confirmDeletedAssetLocked(ctx context.Context, asset gen.Asset) (caught error) {
	defer try.Return(&caught)
	var count int
	try.Detail(s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM manual_cleanup_assets a JOIN manual_cleanup_plans p ON p.plan_id=a.plan_id WHERE a.asset_id=? AND p.site_id=? AND p.state='deleted'`, asset.Ref.AssetId, asset.SiteId).Scan(&count), mapMediaDBError, "核对已删除资源计划失败")
	try.RejectIf(count != 1, platform.CodeIntegrityError, false, "已删除资源缺人工终局决定")
	var raw sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT d.decision_json FROM manual_cleanup_deletions d WHERE d.asset_id=?`, asset.Ref.AssetId).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	try.Detail(err, mapMediaDBError, "读取旧版已删除资源决定失败")
	if raw.Valid {
		var decision struct {
			Asset gen.Asset `json:"asset"`
		}
		try.RejectIf(json.Unmarshal([]byte(raw.String), &decision) != nil, platform.CodeIntegrityError, false, "旧版已删除资源决定损坏")
		expected := decision.Asset
		expected.State = gen.AssetStateDeleted
		expected.Revision++
		expectedRaw, encodeErr := platform.CanonicalJSON(expected)
		actualRaw, actualErr := platform.CanonicalJSON(asset)
		try.RejectIf(encodeErr != nil || actualErr != nil || string(expectedRaw) != string(actualRaw), platform.CodeIntegrityError, false, "已删除资源与旧版决定不符")
	}
	return nil
}

func (s *localBlobStore) deletedJournalAsset(ctx context.Context, assetID Identifier) (_ gen.Asset, _ bool, caught error) {
	defer try.Return(&caught)
	var raw, state string
	err := s.db.QueryRowContext(ctx, `SELECT asset_json,state FROM assets WHERE asset_id=?`, assetID).Scan(&raw, &state)
	if errors.Is(err, sql.ErrNoRows) {
		return gen.Asset{}, false, nil
	}
	try.Detail(err, mapMediaDBError, "读取已删除资源失败")
	if state != string(gen.AssetStateDeleted) {
		return gen.Asset{}, false, nil
	}
	var asset gen.Asset
	try.RejectIf(json.Unmarshal([]byte(raw), &asset) != nil, platform.CodeIntegrityError, false, "已删除资源元数据损坏")
	return asset, true, nil
}

// isolatePreparedLocked 把没有 COMMITTED 的 PREPARED 产物移入 isolated。同站点
// 同 sha 已有 ready 资源时文件仍被引用，保持不动。
func (s *localBlobStore) isolatePreparedLocked(ctx context.Context, event blobJournalEvent) (_ bool, caught error) {
	defer try.Return(&caught)
	var count int
	try.Detail(s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM assets WHERE site_id = ? AND sha256 = ? AND state IN (?, ?)`,
		string(event.SiteID), string(event.SHA256), string(gen.AssetStateReady), "delete_pending").Scan(&count), mapMediaDBError, "读取资源元数据失败")
	if count > 0 {
		return false, nil
	}
	for _, path := range []string{
		s.stagingPath(event.UploadID, event.SHA256),
		s.blobPath(event.SiteID, event.SHA256),
	} {
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return false, platform.NewError(platform.CodeDependencyUnavailable, true, "检查孤儿blob失败")
		}
		destination := s.isolatedPath("prepared", event.UploadID, event.SHA256)
		try.RejectIf(os.Rename(path, destination) != nil, platform.CodeDependencyUnavailable, true, "隔离孤儿blob失败")
		try.RejectIf(syncDirectory(filepath.Dir(path)) != nil, platform.CodeDependencyUnavailable, true, "持久化孤儿blob隔离失败")
		try.RejectIf(syncDirectory(filepath.Dir(destination)) != nil, platform.CodeDependencyUnavailable, true, "持久化孤儿blob目录失败")
		return true, nil
	}
	return false, nil
}
