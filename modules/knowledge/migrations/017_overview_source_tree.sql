-- 全站概括绑定生成时的公开目录快照。旧概括在下次重算后进入问答。
ALTER TABLE site_overview ADD COLUMN source_tree_hash TEXT NOT NULL DEFAULT '';
UPDATE site_overview SET checked_at='';
