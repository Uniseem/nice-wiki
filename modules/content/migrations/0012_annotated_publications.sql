-- 支持正文格式 2 的发布引用。旧引用、正文哈希及媒体扫描水位原样迁移。
CREATE TABLE publication_snapshots_v2 (
    site_id TEXT NOT NULL,
    published_revision_id TEXT NOT NULL,
    document_id TEXT NOT NULL,
    draft_revision_id TEXT NOT NULL,
    content_hash TEXT NOT NULL,
    schema_version INTEGER NOT NULL CHECK (schema_version IN (1, 2)),
    revision INTEGER NOT NULL CHECK (revision BETWEEN 1 AND 9007199254740991),
    visibility_revision INTEGER NOT NULL CHECK (visibility_revision BETWEEN 1 AND 9007199254740991),
    data_epoch TEXT NOT NULL,
    PRIMARY KEY (site_id,published_revision_id)
);

INSERT INTO publication_snapshots_v2
    (site_id,published_revision_id,document_id,draft_revision_id,content_hash,schema_version,revision,visibility_revision,data_epoch)
SELECT site_id,published_revision_id,document_id,draft_revision_id,content_hash,schema_version,revision,visibility_revision,data_epoch
FROM publication_snapshots;

DROP TABLE publication_snapshots;
ALTER TABLE publication_snapshots_v2 RENAME TO publication_snapshots;

CREATE TRIGGER reference_scan_publication_snapshots_insert
AFTER INSERT ON publication_snapshots
BEGIN
    UPDATE reference_scan_state SET revision=revision+1 WHERE singleton=1;
END;
CREATE TRIGGER reference_scan_publication_snapshots_update
AFTER UPDATE ON publication_snapshots
BEGIN
    UPDATE reference_scan_state SET revision=revision+1 WHERE singleton=1;
END;
CREATE TRIGGER reference_scan_publication_snapshots_delete
AFTER DELETE ON publication_snapshots
BEGIN
    UPDATE reference_scan_state SET revision=revision+1 WHERE singleton=1;
END;
