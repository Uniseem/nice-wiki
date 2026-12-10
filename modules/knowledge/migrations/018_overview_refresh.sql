-- 每站点只保留最新的索引重算请求。旧任务不能推进新一代结果。
ALTER TABLE site_overview ADD COLUMN requested_generation INTEGER NOT NULL DEFAULT 0;
ALTER TABLE site_overview ADD COLUMN completed_generation INTEGER NOT NULL DEFAULT 0;
ALTER TABLE site_overview ADD COLUMN attempted_tree_hash TEXT NOT NULL DEFAULT '';
UPDATE site_overview SET checked_at=strftime('%Y-%m-%dT%H:%M:%fZ','now');
