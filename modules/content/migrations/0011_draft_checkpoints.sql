-- 正文继续由草稿快照保存。每条区块历史只保存前后引用和受影响的区块标识。
CREATE TABLE draft_checkpoints (
    site_id TEXT NOT NULL,
    data_epoch TEXT NOT NULL,
    document_id TEXT NOT NULL,
    draft_revision_id TEXT NOT NULL,
    base_revision_id TEXT NOT NULL,
    draft_version INTEGER NOT NULL,
    block_ids_json TEXT NOT NULL,
    author_account_id TEXT NOT NULL,
    author_account_name TEXT NOT NULL,
    created_at TEXT NOT NULL,
    PRIMARY KEY (site_id,data_epoch,document_id,draft_revision_id)
);
CREATE INDEX draft_checkpoints_recent
ON draft_checkpoints(site_id,data_epoch,document_id,draft_version DESC);
