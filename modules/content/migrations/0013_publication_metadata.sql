-- 发布快照固定当时的元数据，后续编辑标题或分享图不改变已发布版本。
ALTER TABLE publication_snapshots ADD COLUMN metadata_json TEXT;
UPDATE publication_snapshots
SET metadata_json = (
    SELECT m.metadata_json FROM document_metadata m
    WHERE m.site_id = publication_snapshots.site_id
      AND m.document_id = publication_snapshots.document_id
      AND json_extract(m.metadata_json, '$.publishedReference.publishedRevisionId') = publication_snapshots.published_revision_id
)
WHERE metadata_json IS NULL;
