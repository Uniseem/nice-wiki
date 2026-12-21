-- PageIndex 章节树：每篇已发布文档一棵，由开源 PageIndex（VectifyAI/PageIndex）按 Markdown 标题建树并写章节摘要。
-- 按正文哈希维护：正文没变不重建；建树失败时 state=failed，下次发布或定时重试再建。
-- 问答的文档浏览、站内搜索和全站概括都读这张表，不再使用切块和向量。
CREATE TABLE pageindex_trees (
 site_id TEXT NOT NULL,
 data_epoch TEXT NOT NULL,
 document_id TEXT NOT NULL,
 published_revision_id TEXT NOT NULL,
 reference_json TEXT NOT NULL DEFAULT '{}',
 content_hash TEXT NOT NULL,
 title TEXT NOT NULL,
 description TEXT NOT NULL DEFAULT '',
 tree_json TEXT NOT NULL,
 markdown TEXT NOT NULL,
 state TEXT NOT NULL CHECK (state IN ('pending', 'ready', 'failed')),
 failure TEXT NOT NULL DEFAULT '',
 attempts INTEGER NOT NULL DEFAULT 0,
 updated_at TEXT NOT NULL,
 PRIMARY KEY (site_id, data_epoch, document_id)
);
