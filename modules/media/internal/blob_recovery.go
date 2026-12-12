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
func RecoverBlobJournal(ctx context.Context, op OperationContext, input RecoverBlobJournalInput) (_ RecoverBlobJournalResult, caught error) {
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
	Event    string
	SiteID   Identifier
	UploadID Identifier
	SHA256   Hash
	AssetID  Identifier
}

type journalAggregate struct {
	prepared       bool
	committed      bool
	event          blobJournalEvent
	committedEvent blobJournalEvent
}

func (s *localBlobStore) RecoverBlobJournal(ctx context.Context) (_ RecoverBlobJournalResult, caught error) {
	defer try.Return(&caught)
	s.mu.Lock()
	defer s.mu.Unlock()
	try.Check(s.recoverCleanupExecutionsLocked(ctx))
	rows, err := s.db.QueryContext(ctx, `
		SELECT event, site_id, upload_id, sha256, asset_id FROM blob_journal ORDER BY seq`)
	try.Detail(err, mapMediaDBError, "读取媒体journal失败")
	aggregates := make(map[string]journalAggregate)
	order := make([]string, 0)
	deletions := []blobJournalEvent{}
	for rows.Next() {
		var event blobJournalEvent
		var assetID sql.NullString
		if err := rows.Scan(&event.Event, &event.SiteID, &event.UploadID, &event.SHA256, &assetID); err != nil {
			_ = rows.Close()
			return RecoverBlobJournalResult{}, platform.NewError(platform.CodeIntegrityError, false, "媒体journal内容不合法")
		}
		event.AssetID = Identifier(assetID.String)
		if !validJournalEvent(event) {
			_ = rows.Close()
			return RecoverBlobJournalResult{}, platform.NewError(platform.CodeIntegrityError, false, "媒体journal内容不合法")
		}
		key := string(event.SiteID) + "\x00" + string(event.UploadID) + "\x00" + string(event.SHA256)
		aggregate, seen := aggregates[key]
		if !seen {
			order = append(order, key)
		}
		switch event.Event {
		case blobJournalPrepared:
			aggregate.prepared = true
			aggregate.event = event
		case blobJournalCommitted:
			if !validIdentifier(event.AssetID) {
				_ = rows.Close()
				return RecoverBlobJournalResult{}, platform.NewError(platform.CodeIntegrityError, false, "媒体COMMITTED journal缺少资源标识")
			}
			aggregate.committed = true
			aggregate.committedEvent = event
		case blobJournalDeleting:
			deletions = append(deletions, event)
		}
		aggregates[key] = aggregate
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return RecoverBlobJournalResult{}, mapMediaDBError(err, "读取媒体journal失败")
	}
	_ = rows.Close()

	for _, event := range deletions {
		var count int
		try.Detail(s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM manual_cleanup_deletions d JOIN manual_cleanup_executions e ON e.plan_id=d.plan_id JOIN assets a ON a.asset_id=d.asset_id WHERE d.plan_id=? AND d.asset_id=? AND a.site_id=? AND a.sha256=? AND e.result_json IS NOT NULL`, event.UploadID, event.AssetID, event.SiteID, event.SHA256).Scan(&count), mapMediaDBError, "核对已恢复DELETING决定失败")
		try.RejectIf(count != 1, platform.CodeIntegrityError, false, "DELETING缺精确人工批准终局决定")
	}
	var result RecoverBlobJournalResult
	for _, key := range order {
		try.Map(ctx.Err(), contextError)
		aggregate := aggregates[key]
		if aggregate.committed {
			try.Check(s.confirmCommittedLocked(ctx, aggregate.committedEvent))
			result.ConfirmedCount++
			continue
		}
		if !aggregate.prepared {
			continue
		}
		isolated := try.Value(s.isolatePreparedLocked(ctx, aggregate.event))
		if isolated {
			result.IsolatedCount++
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
	if string(asset.State) == "deleted" {
		return s.confirmDeletedAssetLocked(ctx, asset)
	}
	try.RejectIf(asset.State != gen.AssetStateReady && string(asset.State) != "delete_pending", platform.CodeIntegrityError, false, "COMMITTED资源生命周期不合法")
	actualHash, _, err := hashFile(s.blobPath(event.SiteID, event.SHA256))
	try.RejectIf(err != nil || actualHash != event.SHA256, platform.CodeIntegrityError, false, "COMMITTED blob完整性校验失败")
	return nil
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

type ReadJobRecoveryInput = platform.OwnerRecoveryRequest
type ReadJobRecoveryResult = platform.OwnerRecoveryResult

// ReadJobRecovery 只给 jobs 证明原清理任务的状态：已有删除结果即完成；否则执行可从原决定续做或尚未开始，安全重排。
func ReadJobRecovery(ctx context.Context, op OperationContext, input ReadJobRecoveryInput) (ReadJobRecoveryResult, error) {
	result := ReadJobRecoveryResult{Status: "unknown", PaidResultRefs: []string{}}
	if op.CallerService != "jobs" || op.Actor.Kind != "service" || input.Owner != "media" || input.Type != "media.cleanup" {
		return result, platform.NewError(platform.CodeForbidden, false, "恢复证明只允许jobs读取本域原任务")
	}
	s, ok := currentBlobStore().(*localBlobStore)
	if !ok {
		return result, platform.NewError(platform.CodeDependencyUnavailable, true, "媒体清理存储未装配")
	}
	if input.DataEpoch != op.DataEpoch || op.DataEpoch != s.openedEpoch {
		return result, platform.NewError(platform.CodeStaleResult, false, "恢复请求不是当前数据代次")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return result, mapMediaDBError(err, "开始恢复证明只读快照失败")
	}
	defer tx.Rollback()
	approval, found, err := s.loadCleanupApproval(ctx, tx, input.InputRef.ObjectID)
	if err != nil {
		return result, err
	}
	if !found {
		return result, platform.NewError(platform.CodeIntegrityError, false, "恢复请求的原清理批准不存在")
	}
	binding := OperationContext{DataEpoch: op.DataEpoch, OperationID: approval.Approval.OperationId, RootOperationID: input.RootOperationID, Actor: platform.AuthContext{SiteID: op.Actor.SiteID}}
	job := platform.JobExecutionInput{JobID: input.JobID, JobType: input.Type, InputRef: input.InputRef, DataEpoch: input.DataEpoch}
	if err := checkCleanupJobBinding(binding, approval, job); err != nil {
		return result, err
	}
	record, decided, err := s.readCleanupExecution(ctx, tx, approval)
	if err != nil {
		return result, err
	}
	if decided && record.Result != nil {
		result.Status = "completed"
		return result, nil
	}
	result.Status = "safeToRetry"
	return result, nil
}
