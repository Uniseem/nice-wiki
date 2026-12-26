-- schemaVersion 11：按推荐问题和目标语言保存译文，公开页直接读取缓存。
CREATE TABLE suggestion_translations (
  suggestion_id TEXT NOT NULL,
  language TEXT NOT NULL,
  question TEXT NOT NULL,
  source_title TEXT NOT NULL DEFAULT '',
  answer TEXT NOT NULL DEFAULT '',
  generated_at TEXT NOT NULL,
  PRIMARY KEY (suggestion_id, language)
);
PRAGMA user_version=11;
