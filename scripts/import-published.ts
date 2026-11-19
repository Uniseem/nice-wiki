import { randomUUID } from "node:crypto";
import { readFile } from "node:fs/promises";
import { z } from "zod";
import { languageOptions } from "../src/lib/languages";
import { db } from "../src/server/db";
import { recordBlob, storeBlob } from "../src/server/knowledge/sources";
import { changeSchema, type Change } from "../src/server/wiki/schema";
import { bootstrapPublishedArchive, publishedVersion } from "../src/server/wiki/site";

const path = z.string().regex(/^\/[a-zA-Z-]+\/[a-zA-Z0-9/]+(?:-[a-zA-Z0-9/]+)*$/);
const archive = z.object({ title: z.string().trim().min(1).max(160),
  pages: z.array(z.object({ path, title: z.string().trim().min(1).max(160), body: z.string().max(100_000) })).min(1).max(42),
  assets: z.array(z.object({ path: z.string().regex(/^\/v1\/assets\/[A-Za-z0-9._/-]+$/),
    type: z.enum(["image/png", "image/jpeg", "image/gif", "image/webp"]), bytes: z.string().max(16_000_000) })).max(42).default([]),
  languages: z.array(z.enum(languageOptions)).max(languageOptions.length).default([]),
});

const file = process.argv[2];
if (!file) throw new Error("请提供已发布旧站的导出文件");
const data = archive.parse(JSON.parse(await readFile(file, "utf8")));
if (publishedVersion() !== "initial") throw new Error("目标已经发布内容，取消迁移");
const reference = new Map(data.pages.map((page) => [page.path, page.path.split("/").slice(2).join("-").toLowerCase()]));
const assets = await Promise.all(data.assets.map(async (item) => ({ ...item, source: randomUUID(), revision: randomUUID(),
  blob: await storeBlob(Buffer.from(item.bytes, "base64")) })));
const assetPaths = new Map(assets.map((item) => [item.path, "/api/attachments/" + item.revision]));

function rewrite(text: string, current: string) {
  return text.replace(/\]\(<?([^<>\s)]+)>?(?=[\s)])/g, (match, href: string) => {
    let url: URL;
    try { url = new URL(href, "https://nnb.nobrand.wiki" + current); } catch { return match; }
    if (url.hostname !== "nnb.nobrand.wiki" || href.startsWith("#")) return match;
    const target = reference.get(url.pathname.replace(/(?:\.md|\/)$/, ""));
    const asset = assetPaths.get(url.pathname);
    const destination = target ? "/wiki/" + target + url.search + url.hash : asset;
    return destination ? match.replace(href, destination) : match;
  });
}

const ops: Change["ops"] = data.pages.map((page) => ({
  type: "create_page", page: { slug: reference.get(page.path)!, title: page.title,
    body: rewrite(page.body.replace(/^#\s+[^\n]+\n+/, ""), page.path), visibility: "public", layout: [], citations: [] },
}));
const root = data.pages.find((item) => item.path.endsWith("/welcome")) ?? data.pages[0];
const top = data.pages.filter((page) => page.path.split("/").length === 3);
ops.push({ type: "set_homepage", title: data.title, visibility: "public",
  blocks: [{ kind: "markdown", text: rewrite(root.body.replace(/^#\s+[^\n]+\n+/, ""), root.path).slice(0, 10000) },
    { kind: "cards", items: top.map((page) => ({ label: page.title, page: reference.get(page.path)! })) }] });
ops.push({ type: "set_navigation", items: top.map((page) => ({ label: page.title, page: reference.get(page.path)!,
  children: data.pages.filter((child) => child.path.startsWith(page.path + "/"))
    .map((child) => ({ label: child.title, page: reference.get(child.path)! })) })) });
const version = bootstrapPublishedArchive(changeSchema.parse({ summary: "迁移已发布的旧站文档", ops }), () => {
  const source = db().prepare("INSERT INTO sources(id,title,visibility,active_revision,pending_revision,removed,created) VALUES(?,?,'public',?,?,0,?)");
  const revision = db().prepare("INSERT INTO source_revisions(id,source_id,blob_hash,filename,mime,status,graph_status,created) " +
    "VALUES(?,?,?,?,?,'unsupported','unavailable',?)");
  for (const asset of assets) {
    const name = asset.path.split("/").at(-1)!;
    recordBlob(asset.blob);
    source.run(asset.source, name, asset.revision, asset.revision, Date.now());
    revision.run(asset.revision, asset.source, asset.blob.hash, name, asset.type, Date.now());
  }
  for (const language of new Set(data.languages)) db().prepare("INSERT OR IGNORE INTO translation_languages VALUES(?)").run(language);
});
console.log("已迁移发布版本", version, "文档", data.pages.length, "插图", assets.length);
