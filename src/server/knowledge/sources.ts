import { createHash, randomUUID } from "node:crypto";
import { mkdir, rename, stat, unlink, writeFile } from "node:fs/promises";
import { basename, join } from "node:path";
import { blobDirectory, maxUpload } from "../config";
import { db, transaction } from "../db";
import { AppError } from "../http";
import { createJob } from "../jobs";

export type Visibility = "owner" | "public";
export type SourceRevision = {
  id: string; source_id: string; filename: string; mime: string;
  locator_url: string | null; blob_hash: string | null; status: string;
};
export type SourceSummary = {
  id: string; title: string; visibility: Visibility; status: string; detail: string | null;
  filename: string; active_revision: string | null; pending_revision: string;
  graph_status: string; job_id: string; original_available: number;
};

export function blobPath(hash: string) {
  if (!/^[0-9a-f]{64}$/.test(hash)) throw new Error("无效的文件哈希");
  return join(blobDirectory, hash.slice(0, 2), hash);
}

export async function storeBlob(data: Buffer) {
  const hash = createHash("sha256").update(data).digest("hex");
  const directory = join(blobDirectory, hash.slice(0, 2));
  await mkdir(directory, { recursive: true, mode: 0o700 });
  const path = blobPath(hash);
  if (!await stat(path).catch(() => undefined)) {
    const temp = join(directory, randomUUID());
    try {
      await writeFile(temp, data, { flag: "wx", mode: 0o600 });
      await rename(temp, path);
    } finally {
      await unlink(temp).catch(() => undefined);
    }
  }
  return { hash, size: data.length };
}

export function recordBlob(blob: { hash: string; size: number }) {
  db().prepare("INSERT OR IGNORE INTO blobs VALUES(?,?)").run(blob.hash, blob.size);
}

export async function importSource(input: {
  title: string; filename: string; mime: string; data?: Buffer; url?: string;
  sourceId?: string; visibility?: Visibility; engine?: string;
}) {
  if (input.data && input.data.length > maxUpload) throw new AppError(413, "附件超过 40 MB");
  if (!input.data?.length && !input.url) throw new AppError(400, "请选择文件、填写文本或输入网址");
  const blob = input.data ? await storeBlob(input.data) : undefined;
  const id = input.sourceId ?? randomUUID();
  const revision = randomUUID();
  const now = Date.now();
  return transaction(() => {
    if (input.sourceId && !db().prepare("SELECT 1 FROM sources WHERE id=? AND removed=0").get(id)) {
      throw new AppError(404, "资料不存在");
    }
    if (blob) recordBlob(blob);
    const filename = basename(input.filename || "资料").replace(/[\r\n]/g, "_");
    db().prepare("INSERT OR IGNORE INTO sources(id,title,visibility,created) VALUES (?,?,?,?)")
      .run(id, input.title.trim() || filename, input.visibility || "owner", now);
    db().prepare("INSERT INTO source_revisions (id,source_id,blob_hash,filename,locator_url,mime,status,created) VALUES(?,?,?,?,?,?,?,?)")
      .run(revision, id, blob?.hash ?? null, filename, input.url ?? null, input.mime, "queued", now);
    db().prepare("UPDATE sources SET pending_revision=? WHERE id=?").run(revision, id);
    const jobId = createJob("ingest", { revisionId: revision, engine: input.engine });
    return { id, revisionId: revision, jobId };
  });
}

export function getRevision(id: string) {
  return db().prepare("SELECT * FROM source_revisions WHERE id=?").get(id) as SourceRevision | undefined;
}

export function listSources() {
  return db().prepare("SELECT s.id,s.title,s.visibility,s.active_revision,s.pending_revision,r.status,r.detail,r.graph_status,r.filename," +
    "r.blob_hash IS NOT NULL AS original_available," +
    "(SELECT j.id FROM jobs j WHERE json_extract(j.input,'$.revisionId')=r.id AND j.kind='ingest' ORDER BY j.created DESC LIMIT 1) AS job_id " +
    "FROM sources s JOIN source_revisions r ON r.id=COALESCE(s.pending_revision,s.active_revision) WHERE s.removed=0 ORDER BY s.created DESC")
    .all().map((row) => ({ ...row }) as SourceSummary);
}

export function updateSource(id: string, visibility: Visibility | undefined, removed: boolean) {
  const result = db().prepare("UPDATE sources SET visibility=COALESCE(?,visibility),removed=? WHERE id=? AND removed=0")
    .run(visibility ?? null, removed ? 1 : 0, id);
  if (!result.changes) throw new AppError(404, "资料不存在");
}

export function rawFile(revision: string, owner: boolean) {
  const row = db().prepare("SELECT r.* FROM source_revisions r JOIN sources s ON s.id=r.source_id " +
    "WHERE r.id=? AND r.blob_hash IS NOT NULL AND s.removed=0 AND (? OR s.visibility='public')")
    .get(revision, owner ? 1 : 0) as SourceRevision | undefined;
  if (!row) throw new AppError(404, "原始资料不可访问");
  return row;
}
