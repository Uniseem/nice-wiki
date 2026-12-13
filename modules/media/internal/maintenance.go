package media

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/media/internal/gen"
)

type ExpireUploadSessionsInput struct {
	Now time.Time `json:"now"`
}
type ExpireUploadSessionsResult struct {
	ExpiredIds []Identifier `json:"expiredIds"`
}

// ExpireUploadSessions 先持久化过期意图，再回收本域生成的未完成临时文件。
func ExpireUploadSessions(ctx context.Context, op platform.OperationContext, input ExpireUploadSessionsInput) (_ ExpireUploadSessionsResult, caught error) {
	defer try.Return(&caught)
	s := try.Value(cleanupStore(op, false))
	work, cancel := try.Pair(s.mediaWriteContext(ctx, op))
	defer cancel()
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.QueryContext(work, `SELECT upload_id FROM upload_sessions WHERE state='receiving' AND data_epoch=? AND julianday(json_extract(session_json,'$.expiresAt'))<=julianday(?) UNION SELECT upload_id FROM upload_expirations WHERE state='prepared' AND data_epoch=? LIMIT 1000`, op.DataEpoch, input.Now.UTC().Format(time.RFC3339Nano), op.DataEpoch)
	try.Detail(err, mapMediaDBError, "读取待回收上传失败")
	ids := []Identifier{}
	for rows.Next() {
		var id Identifier
		try.Detail(rows.Scan(&id), mapMediaDBError, "读取待回收上传标识失败")
		ids = append(ids, id)
	}
	try.Detail(rows.Err(), mapMediaDBError, "遍历待回收上传失败")
	rows.Close()
	result := ExpireUploadSessionsResult{ExpiredIds: ids}
	if len(ids) == 0 {
		return result, nil
	}
	root := try.Value(s.openMediaRoot())
	defer root.Close()
	for _, id := range ids {
		tx, err := s.db.BeginTx(work, nil)
		try.Detail(err, mapMediaDBError, "开始上传回收事务失败")
		defer tx.Rollback()
		record, found := try.Pair(readUploadRow(work, tx, id))
		try.RejectIf(!found || record.dataEpoch != op.DataEpoch, platform.CodeIntegrityError, false, "上传回收原记录缺失")
		if record.session.State == gen.Receiving {
			try.RejectIf(record.session.ExpiresAt.After(input.Now), platform.CodeConflict, false, "上传尚未到期")
			record.session.State = gen.Expired
			record.session.Revision++
			try.Check(writeUploadRow(work, tx, record, false))
			try.Detail(platform.Exec(work, tx, `INSERT INTO upload_expirations(upload_id,site_id,data_epoch,state,decided_at) VALUES(?,?,?,'prepared',?)`, id, record.session.SiteId, op.DataEpoch, platform.Now()), mapMediaDBError, "保存上传回收意图失败")
		} else {
			try.RejectIf(record.session.State != gen.Expired, platform.CodeIntegrityError, false, "上传回收状态冲突")
		}
		try.Detail(tx.Commit(), mapMediaDBError, "提交上传回收意图失败")
		name := "uploads/" + id + ".part"
		if _, err := root.Lstat(name); err == nil {
			try.Detail(root.Remove(name), mapMediaDBError, "删除过期上传失败")
		} else {
			try.RejectIf(!errors.Is(err, os.ErrNotExist), platform.CodeDependencyUnavailable, true, "读取过期上传失败")
		}
		try.Check(syncDirectory(filepath.Join(s.root, "uploads")))
		try.Detail(platform.Exec(work, s.db, `UPDATE upload_expirations SET state='removed',removed_at=? WHERE upload_id=? AND data_epoch=? AND state='prepared'`, platform.Now(), id, op.DataEpoch), mapMediaDBError, "确认上传回收完成失败")
	}
	return result, nil
}

// acquireReaderLease 在读取ready资源前取得有限租约，关闭字节流时释放。
func (s *localBlobStore) acquireReaderLease(ctx context.Context, op platform.OperationContext, asset gen.AssetVersionRef, deadline time.Time) (_ Identifier, _ func(), caught error) {
	defer try.Return(&caught)
	work, cancel, err := s.mediaWriteContext(ctx, op)
	try.Check(err)
	defer cancel()
	release := s.lockReferenceAssets([]gen.AssetVersionRef{asset})
	defer release()
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(work, nil)
	try.Detail(err, mapMediaDBError, "开始下载租约事务失败")
	defer tx.Rollback()
	current, _, generation, err := s.readCleanupAsset(work, tx, op.Actor.SiteID, asset.AssetId)
	try.Check(err)
	var pending int
	try.Detail(tx.QueryRowContext(work, `SELECT COUNT(*) FROM blob_journal WHERE asset_id=? AND event='DELETING'`, asset.AssetId).Scan(&pending), mapMediaDBError, "核对下载删除保护失败")
	try.RejectIf(current.Ref != asset || current.State != gen.AssetStateReady || pending != 0 || generation < 0, platform.CodeLocked, false, "资源已有删除保护")
	id := platform.NewIdentifier()
	try.Detail(platform.Exec(work, tx, `INSERT INTO asset_reader_leases(reader_id,asset_id,data_epoch,expires_at_ns,created_at) VALUES(?,?,?,?,?)`, id, asset.AssetId, op.DataEpoch, deadline.UnixNano(), platform.Now()), mapMediaDBError, "保存下载租约失败")
	try.Detail(tx.Commit(), mapMediaDBError, "提交下载租约失败")
	return id, func() {
		_, _ = s.db.ExecContext(context.Background(), `DELETE FROM asset_reader_leases WHERE reader_id=? AND data_epoch=?`, id, op.DataEpoch)
	}, nil
}
