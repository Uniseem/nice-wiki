import { mkdirSync } from "node:fs";
import { DatabaseSync } from "node:sqlite";
import * as sqliteVec from "sqlite-vec";
import { dataDirectory, databasePath } from "./config";

let database: DatabaseSync | undefined;

const schema = `
  CREATE TABLE owner (id INTEGER PRIMARY KEY CHECK(id=1), password_hash TEXT NOT NULL);
  CREATE TABLE sessions (hash TEXT PRIMARY KEY, expires INTEGER NOT NULL);
  CREATE TABLE login_attempts (at INTEGER NOT NULL);
  CREATE TABLE blobs (hash TEXT PRIMARY KEY, size INTEGER NOT NULL);
  CREATE TABLE sources (
    id TEXT PRIMARY KEY, title TEXT NOT NULL, visibility TEXT NOT NULL DEFAULT 'owner' CHECK(visibility IN ('owner','public')),
    active_revision TEXT, pending_revision TEXT, removed INTEGER NOT NULL DEFAULT 0, created INTEGER NOT NULL
  );
  CREATE TABLE source_revisions (
    id TEXT PRIMARY KEY, source_id TEXT NOT NULL REFERENCES sources(id), blob_hash TEXT REFERENCES blobs(hash),
    filename TEXT NOT NULL, locator_url TEXT, mime TEXT NOT NULL, status TEXT NOT NULL, detail TEXT,
    graph_status TEXT NOT NULL DEFAULT 'pending', created INTEGER NOT NULL
  );
  CREATE INDEX source_revision_lookup ON source_revisions(source_id, created DESC);
  CREATE TABLE source_assets (
    revision_id TEXT NOT NULL REFERENCES source_revisions(id) ON DELETE CASCADE,
    ref TEXT NOT NULL, member TEXT NOT NULL, blob_hash TEXT NOT NULL REFERENCES blobs(hash),
    page INTEGER, PRIMARY KEY(revision_id, member, ref)
  );
  CREATE TABLE chunks (
    id INTEGER PRIMARY KEY, revision_id TEXT NOT NULL REFERENCES source_revisions(id) ON DELETE CASCADE,
    parent_id INTEGER REFERENCES chunks(id) ON DELETE CASCADE, ordinal INTEGER NOT NULL,
    tier TEXT NOT NULL CHECK(tier IN ('parent','child')), body TEXT NOT NULL, heading TEXT NOT NULL,
    locator TEXT NOT NULL, start INTEGER NOT NULL, end INTEGER NOT NULL, UNIQUE(revision_id,tier,ordinal)
  );
  CREATE VIRTUAL TABLE chunks_fts USING fts5(text, tokenize='unicode61');
  CREATE TRIGGER chunks_delete_fts AFTER DELETE ON chunks BEGIN DELETE FROM chunks_fts WHERE rowid=old.id; END;
  CREATE TABLE embeddings (
    chunk_id INTEGER NOT NULL REFERENCES chunks(id) ON DELETE CASCADE, model TEXT NOT NULL,
    vector BLOB NOT NULL, dimensions INTEGER NOT NULL, PRIMARY KEY(chunk_id, model)
  );
  CREATE TABLE graph_entities (
    id INTEGER PRIMARY KEY, revision_id TEXT NOT NULL REFERENCES source_revisions(id) ON DELETE CASCADE,
    name TEXT NOT NULL, normalized TEXT NOT NULL, type TEXT NOT NULL, UNIQUE(revision_id, normalized, type)
  );
  CREATE INDEX graph_entity_name ON graph_entities(normalized);
  CREATE TABLE graph_edges (
    id INTEGER PRIMARY KEY, source INTEGER NOT NULL REFERENCES graph_entities(id) ON DELETE CASCADE,
    target INTEGER NOT NULL REFERENCES graph_entities(id) ON DELETE CASCADE, relation TEXT NOT NULL,
    chunk_id INTEGER NOT NULL REFERENCES chunks(id) ON DELETE CASCADE, quote TEXT NOT NULL,
    start INTEGER NOT NULL, end INTEGER NOT NULL, UNIQUE(source,target,relation,chunk_id,start)
  );
  CREATE INDEX graph_edges_source ON graph_edges(source);
  CREATE INDEX graph_edges_target ON graph_edges(target);
  CREATE TABLE graph_batches (
    revision_id TEXT NOT NULL REFERENCES source_revisions(id) ON DELETE CASCADE,
    batch INTEGER NOT NULL, PRIMARY KEY(revision_id,batch)
  );
  CREATE TABLE jobs (
    id TEXT PRIMARY KEY, kind TEXT NOT NULL, input TEXT NOT NULL, status TEXT NOT NULL DEFAULT 'queued',
    attempts INTEGER NOT NULL DEFAULT 0, lease TEXT, expires INTEGER, created INTEGER NOT NULL,
    available INTEGER NOT NULL, result TEXT, error TEXT, request_key TEXT, UNIQUE(kind,request_key)
  );
  CREATE INDEX jobs_queue ON jobs(status,available,created);
  CREATE TABLE run_events (
    id INTEGER PRIMARY KEY AUTOINCREMENT, job_id TEXT NOT NULL REFERENCES jobs(id) ON DELETE CASCADE,
    type TEXT NOT NULL, payload TEXT NOT NULL
  );
  CREATE INDEX events_job ON run_events(job_id,id);
  CREATE TABLE conversation (
    id TEXT PRIMARY KEY, created INTEGER NOT NULL, owner INTEGER NOT NULL DEFAULT 1
  );
  CREATE TABLE messages (
    id INTEGER PRIMARY KEY, conversation_id TEXT NOT NULL REFERENCES conversation(id),
    job_id TEXT NOT NULL REFERENCES jobs(id), role TEXT NOT NULL, body TEXT NOT NULL, UNIQUE(job_id,role)
  );
  CREATE TABLE citations (
    id TEXT PRIMARY KEY, job_id TEXT NOT NULL REFERENCES jobs(id), chunk_id INTEGER REFERENCES chunks(id),
    version_id TEXT, page_id TEXT, CONSTRAINT target CHECK((chunk_id IS NULL) != (page_id IS NULL))
  );
  CREATE TABLE site_versions (
    id TEXT PRIMARY KEY, parent_id TEXT REFERENCES site_versions(id),
    config TEXT NOT NULL, created INTEGER NOT NULL
  );
  CREATE TABLE site_state (
    id INTEGER PRIMARY KEY CHECK(id=1), published_version_id TEXT NOT NULL REFERENCES site_versions(id)
  );
  CREATE TABLE pages (id TEXT PRIMARY KEY);
  CREATE TABLE page_revisions (
    id TEXT PRIMARY KEY, page_id TEXT NOT NULL REFERENCES pages(id), data TEXT NOT NULL
  );
  CREATE TABLE site_version_pages (
    version_id TEXT NOT NULL REFERENCES site_versions(id), page_id TEXT NOT NULL REFERENCES pages(id),
    revision_id TEXT NOT NULL REFERENCES page_revisions(id), slug TEXT NOT NULL,
    PRIMARY KEY(version_id,page_id), UNIQUE(version_id,slug)
  );
  CREATE VIRTUAL TABLE wiki_fts USING fts5(version_id UNINDEXED, page_id UNINDEXED, text);
  CREATE TABLE change_sets (
    id TEXT PRIMARY KEY, job_id TEXT NOT NULL UNIQUE REFERENCES jobs(id), base_id TEXT NOT NULL REFERENCES site_versions(id),
    ops TEXT NOT NULL, preview_hash TEXT NOT NULL, published_id TEXT REFERENCES site_versions(id), created INTEGER NOT NULL
  );
  INSERT INTO site_versions VALUES('initial', NULL,
    '{"navigation":[],"homepage":[],"theme":{"accent":"#254f72","width":"standard","density":"comfortable"}}', 0);
  INSERT INTO site_state VALUES(1,'initial');
`;

export function db() {
  if (database) return database;
  mkdirSync(dataDirectory, { recursive: true, mode: 0o700 });
  const connection = new DatabaseSync(databasePath, { allowExtension: true });
  try {
    connection.exec("PRAGMA busy_timeout=5000; PRAGMA journal_mode=WAL; PRAGMA foreign_keys=ON;");
    sqliteVec.load(connection);
    connection.enableLoadExtension(false);
    transactionOn(connection, () => {
      const version = Number(connection.prepare("PRAGMA user_version").get()!.user_version);
      if (version === 0) connection.exec(schema);
      if (version === 1 && !connection.prepare("PRAGMA table_info(conversation)").all().some((column) => column.name === "owner")) {
        connection.exec("ALTER TABLE conversation ADD COLUMN owner INTEGER NOT NULL DEFAULT 1");
      }
      if (version > 2) throw new Error("数据库版本高于本应用");
      if (version < 2) connection.exec("PRAGMA user_version=2");
    });
    database = connection;
    return connection;
  } catch (error) {
    connection.close();
    throw error;
  }
}

function transactionOn<T>(connection: DatabaseSync, operation: () => T): T {
  connection.exec("BEGIN IMMEDIATE");
  try {
    const result = operation();
    connection.exec("COMMIT");
    return result;
  } catch (error) {
    connection.exec("ROLLBACK");
    throw error;
  }
}

export function transaction<T>(operation: () => T): T {
  return transactionOn(db(), operation);
}
