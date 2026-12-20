-- schemaVersion 8：每日推荐问题。回答在生成时算好缓存，访客点开直接展示；置顶的问题不被每日更新替换。
CREATE TABLE suggestions (
  suggestion_id TEXT PRIMARY KEY,
  site_id TEXT NOT NULL,
  data_epoch TEXT NOT NULL,
  question TEXT NOT NULL,
  source_title TEXT NOT NULL DEFAULT '',
  source_href TEXT NOT NULL DEFAULT '',
  answer TEXT NOT NULL DEFAULT '',
  citations_json BLOB NOT NULL DEFAULT X'5B5D',
  state TEXT NOT NULL DEFAULT 'pending',
  pinned INTEGER NOT NULL DEFAULT 0,
  position INTEGER NOT NULL DEFAULT 0,
  clicks INTEGER NOT NULL DEFAULT 0,
  generated_at TEXT NOT NULL
);
CREATE INDEX suggestions_site ON suggestions(site_id, data_epoch, position);
-- 删掉的问题 30 天内不再被选中。
CREATE TABLE suggestion_blocklist (
  site_id TEXT NOT NULL,
  data_epoch TEXT NOT NULL,
  question_hash TEXT NOT NULL,
  until_ns INTEGER NOT NULL,
  PRIMARY KEY(site_id, data_epoch, question_hash)
);
CREATE TABLE suggestion_schedule (
  singleton INTEGER PRIMARY KEY CHECK(singleton = 1),
  enabled INTEGER NOT NULL DEFAULT 1,
  hour INTEGER NOT NULL DEFAULT 3,
  count INTEGER NOT NULL DEFAULT 6,
  last_run_at TEXT NOT NULL DEFAULT '',
  last_run_state TEXT NOT NULL DEFAULT 'never',
  last_run_note TEXT NOT NULL DEFAULT '',
  requested INTEGER NOT NULL DEFAULT 0
);
INSERT INTO suggestion_schedule(singleton) VALUES(1);
PRAGMA user_version=8;
