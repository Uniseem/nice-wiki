-- 已提交配置的完整回执保存在 SQL，正文文件只保留不可变配置对象。
ALTER TABLE config_operations ADD COLUMN expected_revision INTEGER NOT NULL DEFAULT 0;
ALTER TABLE config_operations ADD COLUMN initialization INTEGER NOT NULL DEFAULT 0;
ALTER TABLE config_operations ADD COLUMN changed_sections TEXT NOT NULL DEFAULT '[]';

CREATE UNIQUE INDEX idx_config_committed_revision
    ON config_operations(revision_id) WHERE state = 'committed';

UPDATE config_operations
SET expected_revision = result_revision - 1
WHERE state = 'committed' AND result_revision IS NOT NULL;

UPDATE config_operations
SET changed_sections = '["migration"]'
WHERE state = 'committed' AND changed_sections = '[]';
