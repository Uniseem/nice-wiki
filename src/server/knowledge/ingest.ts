import { spawn } from "node:child_process";
import { mkdtemp, readFile, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { z } from "zod";
import { dataDirectory, modelKey, python, root } from "../config";
import { db, transaction } from "../db";
import { AppError } from "../http";
import { assertLease, completeJob, createJob, jobEvent, type Job } from "../jobs";
import { embedTexts, embeddingModelId, transcribe, vectorBytes } from "../models";
import { indexedText } from "../retrieval/rank";
import { splitSource, type Chunk, type Locator } from "./chunks";
import { fetchPage } from "./fetch-page";
import { blobPath, getRevision, recordBlob, storeBlob } from "./sources";

const assetSchema = z.object({
  file: z.string().regex(/^asset-\d+$/),
  ref: z.string().max(2048), member: z.string().max(2048).nullable(), page: z.number().nullable(),
  transcribe: z.boolean().optional(),
});
const parsedSchema = z.object({
  content: z.string(),
  status: z.enum(["ready", "partial", "locked", "unsupported", "failed"]),
  blocks: z.array(z.object({ start: z.number().int(), end: z.number().int(), locator: z.record(z.string(), z.unknown()) })),
  assets: z.array(assetSchema),
  warnings: z.array(z.string()),
});

async function runParser(directory: string, path: string, name: string, engine: string | undefined,
  signal: AbortSignal, url?: string) {
  const deadline = AbortSignal.any([signal, AbortSignal.timeout(12 * 60_000)]);
  await new Promise<void>((resolve, reject) => {
    const home = process.env.HOME || tmpdir();
    const pass = ["DOCREADER_LIBREOFFICE_PATH", "DOCREADER_ODL_HYBRID", "DOCREADER_ODL_HYBRID_URL",
      "DOCREADER_XLSX_PERCENT_AS_TEXT", "NICE_WIKI_DOH_ON_FAKE_IP"];
    const env = Object.fromEntries(pass.flatMap((key) => process.env[key] ? [[key, process.env[key]]] : []));
    const child = spawn(python, [join(root, "scripts", "parse_document.py")], { cwd: directory,
      env: { ...env, NODE_ENV: process.env.NODE_ENV, PATH: process.env.PATH, HOME: home, TMPDIR: directory, PYTHONUTF8: "1", OMP_NUM_THREADS: "2",
        PLAYWRIGHT_BROWSERS_PATH: process.env.PLAYWRIGHT_BROWSERS_PATH || join(root, ".local", "playwright"),
        DOCREADER_PDF_RENDER_PARALLELISM: "2", DOCREADER_XLSX_PERCENT_AS_TEXT: env.DOCREADER_XLSX_PERCENT_AS_TEXT || "true" },
      detached: process.platform !== "win32", stdio: ["pipe", "ignore", "ignore"],
    });
    const terminate = () => {
      if (!child.pid) return;
      try {
        if (process.platform === "win32") child.kill();
        else process.kill(-child.pid, "SIGKILL");
      } catch { }
    };
    deadline.addEventListener("abort", terminate, { once: true });
    if (deadline.aborted) terminate();
    child.stdin.on("error", reject);
    child.on("error", reject);
    child.on("close", (code) => {
      deadline.removeEventListener("abort", terminate);
      if (code === 0 && !deadline.aborted) resolve();
      else reject(new AppError(422, deadline.aborted ? "解析已停止或超时" : "本地解析器无法运行，请检查 Python 依赖"));
    });
    child.stdin.end(JSON.stringify({ directory, path, name, engine, url }));
  });
  return parsedSchema.parse(JSON.parse(await readFile(join(directory, "result.json"), "utf8")));
}

function insertChunk(revisionId: string, chunk: Chunk, parentId?: number) {
  return Number(db().prepare("INSERT INTO chunks(revision_id,parent_id,ordinal,tier,body,heading,locator,start,end) " +
    "VALUES (?,?,?,?,?,?,?,?,?)").run(revisionId, parentId ?? null, chunk.ordinal, parentId ? "child" : "parent",
      chunk.body, chunk.heading, JSON.stringify(chunk.locators), chunk.start, chunk.end).lastInsertRowid);
}

export async function ingest(job: Job, signal: AbortSignal) {
  const input = z.object({ revisionId: z.string(), engine: z.string().optional() }).parse(JSON.parse(job.input));
  const revision = getRevision(input.revisionId);
  if (!revision) throw new AppError(404, "资料版本不存在");
  transaction(() => {
    assertLease(job);
    db().prepare("UPDATE source_revisions SET status='running',detail=NULL WHERE id=?").run(revision.id);
  });
  const directory = await mkdtemp(join(dataDirectory, "parse-"));
  try {
    jobEvent(job, "progress", { text: "读取原始资料" });
    let fetched: Awaited<ReturnType<typeof storeBlob>> | undefined;
    let filename = revision.filename;
    let mime = revision.mime;
    let resolvedURL = revision.locator_url;
    if (!revision.blob_hash && revision.locator_url) {
      const page = await fetchPage(revision.locator_url, signal);
      mime = page.contentType;
      filename = mime.includes("text/plain") ? "snapshot.txt" : mime.includes("application/pdf") ? "snapshot.pdf" : "snapshot.html";
      resolvedURL = page.url;
      fetched = await storeBlob(page.body);
    }
    let hash = revision.blob_hash || fetched?.hash;
    if (!hash) throw new AppError(422, "缺少原始资料");
    jobEvent(job, "progress", { text: "解析格式、识别扫描页并保留原文位置" });
    const parsed = await runParser(directory, blobPath(hash), filename, input.engine, signal, resolvedURL ?? undefined);
    const rendered = await readFile(join(directory, "rendered.html")).catch(() => undefined);
    if (rendered) {
      fetched = await storeBlob(rendered);
      hash = fetched.hash;
    }
    const assets: { item: z.infer<typeof assetSchema>; blob: Awaited<ReturnType<typeof storeBlob>> }[] = [];
    let points = Array.from(parsed.content).length;
    for (const item of parsed.assets) {
      signal.throwIfAborted();
      const data = await readFile(join(directory, item.file));
      if (item.transcribe) {
        jobEvent(job, "progress", { text: "转写媒体音轨" });
        try {
          const text = (await transcribe(data, signal)).trim();
          if (text) {
            parsed.content += "\n\n" + text;
            const end = points + 2 + Array.from(text).length;
            parsed.blocks.push({ start: points + 2, end,
              locator: { type: "time", start_ms: (item.page ?? 0) * 1000, member: item.member } });
            points = end;
          } else parsed.warnings.push("音轨片段没有可转写的内容");
        } catch (error) {
          signal.throwIfAborted();
          parsed.warnings.push(error instanceof AppError ? error.message : "音轨片段转写失败");
        }
      } else {
        assets.push({ item, blob: await storeBlob(data) });
      }
    }
    const { parents, children } = splitSource(parsed.content, parsed.blocks.map((block) => ({
      ...block, locator: block.locator as Locator,
    })));
    const vectors: (number[] | undefined)[] = [];
    if (children.length && modelKey()) {
      for (let start = 0; start < children.length; start += 32) {
        jobEvent(job, "progress", { text: "建立向量索引", current: start, total: children.length });
        const texts = children.slice(start, start + 32).map((chunk) => chunk.heading + "\n" + chunk.body);
        try {
          vectors.push(...await embedTexts(texts, signal));
        } catch {
          signal.throwIfAborted();
          parsed.warnings.push("部分向量索引失败，仍可按关键词检索");
          vectors.push(...Array<number[] | undefined>(texts.length).fill(undefined));
        }
      }
    } else if (children.length) parsed.warnings.push("尚未配置向量模型");

    let status: string = parsed.status;
    if (children.length) status = parsed.warnings.length ? "partial" : "ready";
    if (!children.length && (status === "ready" || status === "partial")) status = "unsupported";
    completeJob(job, () => {
      if (fetched) recordBlob(fetched);
      db().prepare("UPDATE source_revisions SET blob_hash=?,filename=?,mime=?,locator_url=?,status=?,detail=?,graph_status=? WHERE id=?")
        .run(hash, filename, mime, resolvedURL, status, parsed.warnings.join("；").slice(0, 1000) || null,
          children.length && modelKey() ? "queued" : "unavailable", revision.id);
      for (const { item, blob } of assets) {
        recordBlob(blob);
        db().prepare("INSERT OR IGNORE INTO source_assets VALUES(?,?,?,?,?)")
          .run(revision.id, item.ref, item.member ?? "", blob.hash, item.page);
      }
      const parentIds = parents.map((chunk) => insertChunk(revision.id, chunk));
      children.forEach((chunk, index) => {
        const id = insertChunk(revision.id, chunk, parentIds[chunk.parent]);
        db().prepare("INSERT INTO chunks_fts(rowid,text) VALUES(?,?)").run(id, indexedText(chunk.heading + "\n" + chunk.body));
        if (vectors[index]) db().prepare("INSERT INTO embeddings VALUES(?,?,?,?)")
          .run(id, embeddingModelId, vectorBytes(vectors[index]!), vectors[index]!.length);
      });
      const activated = children.length && db().prepare("UPDATE sources SET active_revision=? WHERE id=? AND pending_revision=? AND removed=0")
        .run(revision.id, revision.source_id, revision.id).changes;
      const graphJobId = activated && modelKey() ? createJob("graph", { revisionId: revision.id }, revision.id) : null;
      if (!graphJobId) db().prepare("UPDATE source_revisions SET graph_status='unavailable' WHERE id=?").run(revision.id);
      return { revisionId: revision.id, sourceId: revision.source_id, status, chunks: children.length, graphJobId };
    });
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
}
