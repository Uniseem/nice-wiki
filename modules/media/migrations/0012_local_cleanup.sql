-- schemaVersion 12：已确认计划由本域后台在保护窗口后执行，不再依赖jobs批准桥接。
-- delete_bytes 在原计划第一次到期前确定，decided_at 与 DELETING 日志同事务写入。
ALTER TABLE manual_cleanup_marks ADD COLUMN delete_bytes INTEGER CHECK(delete_bytes IN (0,1));
ALTER TABLE manual_cleanup_marks ADD COLUMN decided_at TEXT;
ALTER TABLE manual_cleanup_receipts RENAME TO manual_cleanup_receipts_v11;
CREATE TABLE manual_cleanup_receipts (
    operation_id TEXT PRIMARY KEY,
    request_hash TEXT NOT NULL,
    kind TEXT NOT NULL CHECK(kind IN ('propose','confirm','cancel')),
    plan_id TEXT NOT NULL REFERENCES manual_cleanup_plans(plan_id),
    result_json TEXT NOT NULL CHECK(json_valid(result_json)),
    result_hash TEXT NOT NULL,
    created_at TEXT NOT NULL
);
INSERT INTO manual_cleanup_receipts SELECT * FROM manual_cleanup_receipts_v11;
DROP TABLE manual_cleanup_receipts_v11;
-- 已批准但未入队的计划保留原确认时间与24小时保护期。
INSERT INTO manual_cleanup_marks(asset_id,plan_id,deletion_fence,reference_generation,delete_bytes,decided_at)
SELECT a.asset_id,a.plan_id,a.deletion_fence,a.reference_generation,NULL,NULL
FROM manual_cleanup_assets a
WHERE EXISTS(SELECT 1 FROM manual_cleanup_approvals p WHERE p.plan_id=a.plan_id)
ON CONFLICT(asset_id) DO NOTHING;
CREATE INDEX idx_manual_cleanup_due ON manual_cleanup_plans(data_epoch,state,created_at);
PRAGMA user_version=12;
