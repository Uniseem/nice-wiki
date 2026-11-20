import { createHash, randomUUID } from "node:crypto";
import { db, transaction } from "../db";
import { AppError } from "../http";
import { ftsQuery, indexedText } from "../retrieval/rank";
import { queueTranslations } from "./translation-store";
import { changeSchema, siteConfigSchema, storedPageSchema, type Block, type Change, type Snapshot, type WikiPage } from "./schema";

type Draft = {
  id: string; job_id: string; base_id: string; ops: string; preview_hash: string; published_id: string | null;
};

export function publishedVersion() {
  return String(db().prepare("SELECT published_version_id FROM site_state WHERE id=1").get()!.published_version_id);
}

function loadConfig(id: string) {
  const row = db().prepare("SELECT config FROM site_versions WHERE id=?").get(id);
  if (!row) throw new AppError(404, "站点版本不存在");
  return siteConfigSchema.parse(JSON.parse(String(row.config)));
}

export function loadSite(id = publishedVersion()): Snapshot {
  const config = loadConfig(id);
  const pages = db().prepare("SELECT p.page_id,p.revision_id,r.data FROM site_version_pages p " +
    "JOIN page_revisions r ON r.id=p.revision_id WHERE p.version_id=? ORDER BY p.slug").all(id);
  return { id, config, pages: pages.map((page) => ({
    ...storedPageSchema.parse(JSON.parse(String(page.data))), id: String(page.page_id), revisionId: String(page.revision_id),
  })) };
}

export function findPage(snapshot: Snapshot, target: string) {
  return snapshot.pages.find((page) => page.id === target || page.slug === target);
}

function pageEvidence(page: Pick<WikiPage, "citations" | "evidence">) {
  return [...page.citations, ...page.evidence];
}

function publicHomepage(config: Snapshot["config"]) {
  return config.homepageVisibility === "public" && citationsAllowed(config.homepageCitations, false);
}

export function readableSiteTitle(owner: boolean) {
  const config = loadConfig(publishedVersion());
  return owner || publicHomepage(config) ? config.title : "nice-wiki";
}

export function readableSite(owner: boolean, id = publishedVersion()) {
  const site = loadSite(id);
  if (owner) return site;
  const config = site.config;
  if (!publicHomepage(config)) {
    Object.assign(config, { title: "nice-wiki", homepage: [], homepageCitations: [] });
  }
  if (!citationsAllowed(config.navigationEvidence, false)) config.navigation = [];
  config.navigationEvidence = [];
  site.pages = site.pages.filter((page) => page.visibility === "public" && citationsAllowed(pageEvidence(page), false));
  return site;
}

export function recentVersions() {
  return db().prepare("SELECT id,parent_id,created FROM site_versions ORDER BY created DESC LIMIT 40").all();
}

export function searchWiki(query: string, site: Snapshot) {
  const match = ftsQuery(query);
  if (!match) return [];
  const allowed = new Map(site.pages.map((page) => [page.id, page]));
  const pages: WikiPage[] = [];
  for (const row of db().prepare("SELECT page_id FROM wiki_fts WHERE wiki_fts MATCH ? AND version_id=? ORDER BY bm25(wiki_fts),page_id")
    .iterate(match, site.id)) {
    const page = allowed.get(String(row.page_id));
    if (page) pages.push(page);
    if (pages.length === 10) break;
  }
  return pages;
}

export function citationsAllowed(ids: string[], owner: boolean, current?: Snapshot): boolean {
  if (!ids.length) return true;
  const lookup = db().prepare("SELECT i.chunk_id,r.data,s.visibility,s.removed,i.page_id,cr.data AS current_data FROM citations i " +
    "LEFT JOIN chunks c ON c.id=i.chunk_id LEFT JOIN source_revisions v ON v.id=c.revision_id LEFT JOIN sources s ON s.id=v.source_id " +
    "LEFT JOIN site_version_pages p ON p.version_id=i.version_id AND p.page_id=i.page_id " +
    "LEFT JOIN page_revisions r ON r.id=p.revision_id " +
    "LEFT JOIN site_version_pages cp ON cp.version_id=(SELECT published_version_id FROM site_state WHERE id=1) AND cp.page_id=i.page_id " +
    "LEFT JOIN page_revisions cr ON cr.id=cp.revision_id WHERE i.id=?");
  const visited = new Set<string>();
  const pending = [...ids];
  while (pending.length) {
    const id = pending.pop()!;
    if (visited.has(id)) continue;
    visited.add(id);
    const row = lookup.get(id);
    if (!row) return false;
    if (row.chunk_id != null) {
      if (row.removed !== 0 || (!owner && row.visibility !== "public")) return false;
      continue;
    }
    if (row.data == null) return false;
    if (owner) continue;
    const historical = storedPageSchema.parse(JSON.parse(String(row.data)));
    const live = current ? current.pages.find((page) => page.id === row.page_id) :
      row.current_data == null ? undefined : storedPageSchema.parse(JSON.parse(String(row.current_data)));
    if (historical.visibility !== "public" || live?.visibility !== "public") return false;
    pending.push(...pageEvidence(historical), ...pageEvidence(live));
  }
  return true;
}

export function runEvidence(jobId: string) {
  return db().prepare("SELECT id FROM citations WHERE job_id=? UNION SELECT citation_id FROM ask_dependencies WHERE job_id=?")
    .all(jobId, jobId).map((row) => String(row.id));
}

function nextId(seed: string, index: number) {
  return "page-" + createHash("sha256").update(seed + ":" + index).digest("hex").slice(0, 24);
}

function references(blocks: Block[], pageId: (target: string) => string): Block[] {
  return blocks.map((block) => block.kind === "cards" ? {
    ...block, items: block.items.map((item) => ({ ...item, page: pageId(item.page) })),
  } : block);
}

function checkBlocks(blocks: Block[]) {
  for (const block of blocks) {
    if (block.kind === "table" && block.rows.some((row) => row.length !== block.columns.length)) {
      throw new AppError(422, "表格每行必须和表头列数一致");
    }
  }
}

export function applyChange(base: Snapshot, change: Change, seed: string, evidence: string[] = []) {
  let site = structuredClone(base);
  function page(target: string) {
    const value = findPage(site, target);
    if (!value) throw new AppError(422, "页面不存在：" + target);
    return value;
  }
  const locate = (target: string) => page(target).id;
  if (change.ops.some((operation) => operation.type === "restore_site_version") && change.ops.length !== 1) {
    throw new AppError(422, "恢复版本需要独立的变更单");
  }
  for (const [index, operation] of change.ops.entries()) {
    switch (operation.type) {
      case "create_page":
        site.pages.push({ ...operation.page, evidence: [], id: nextId(seed, index), revisionId: null });
        break;
      case "update_page": {
        const target = page(operation.page);
        const { title, body, layout, citations } = operation.changes;
        if (title !== undefined && body !== undefined && layout !== undefined && citations !== undefined) target.evidence = [];
        Object.assign(target, operation.changes, { revisionId: null });
        break;
      }
      case "replace_text": {
        const target = page(operation.page);
        const offset = target.body.indexOf(operation.find);
        if (offset < 0 || target.body.indexOf(operation.find, offset + 1) !== -1) {
          throw new AppError(422, "局部替换需要恰好匹配一处原文");
        }
        target.body = target.body.slice(0, offset) + operation.replacement + target.body.slice(offset + operation.find.length);
        target.revisionId = null;
        break;
      }
      case "archive_page": {
        const { id } = page(operation.page);
        site.pages = site.pages.filter((item) => item.id !== id);
        break;
      }
      case "set_page_layout":
        Object.assign(page(operation.page), { layout: operation.blocks, revisionId: null });
        break;
      case "set_homepage":
        site.config.homepage = operation.blocks;
        if (operation.title) site.config.title = operation.title;
        if (operation.visibility) site.config.homepageVisibility = operation.visibility;
        site.config.homepageCitations = [...new Set([...(operation.citations ?? []), ...evidence])];
        break;
      case "set_navigation":
        site.config.navigation = operation.items;
        site.config.navigationEvidence = evidence;
        break;
      case "set_theme":
        site.config.theme = { ...site.config.theme, ...operation.theme };
        break;
      case "restore_site_version":
        site = loadSite(operation.versionId);
        break;
    }
  }
  const slugs = new Set<string>();
  for (const item of site.pages) {
    if (!item.revisionId) item.evidence = [...new Set([...item.evidence, ...evidence])];
    storedPageSchema.parse(item);
    if (slugs.has(item.slug.toLowerCase())) throw new AppError(422, "页面地址重复：" + item.slug);
    slugs.add(item.slug.toLowerCase());
    checkBlocks(item.layout);
    const mapped = references(item.layout, locate);
    if (JSON.stringify(mapped) !== JSON.stringify(item.layout)) item.revisionId = null;
    item.layout = mapped;
  }
  for (const item of site.pages) {
    for (const body of [item.body, ...item.layout.flatMap((block) => "text" in block ? [block.text] : [])]) {
      for (const match of body.matchAll(/\]\(\/wiki\/([^\s)#+?]+)(?:[^\s)]*)\)/g)) {
        try {
          locate(decodeURIComponent(match[1]));
        } catch {
          throw new AppError(422, "页面包含无效的站内链接：" + match[1]);
        }
      }
    }
  }
  checkBlocks(site.config.homepage);
  site.config.homepage = references(site.config.homepage, locate);
  site.config.navigation = site.config.navigation.map((item) => ({ ...item, page: locate(item.page),
    children: item.children?.map((child) => ({ ...child, page: locate(child.page) })),
  }));
  return site;
}

function validateEvidence(site: Snapshot, change: Change) {
  if (change.ops.some((op) => op.type === "set_homepage") && site.config.homepageVisibility === "public" &&
    !citationsAllowed(site.config.homepageCitations, false, site)) {
    throw new AppError(422, "公开首页引用了不可公开的资料");
  }
  for (const page of site.pages) {
    if (page.revisionId) continue;
    const owner = page.visibility === "owner";
    if (!citationsAllowed(owner ? page.citations : pageEvidence(page), owner, site)) {
      throw new AppError(422, "页面引用无效或访问范围不足，请限定可用资料重新起草");
    }
  }
}

export function saveDraft(jobId: string, baseId: string, change: Change) {
  const preview = applyDraft(loadSite(baseId), change, jobId);
  if (preview.config.homepageCitations.length > 120) throw new AppError(422, "首页引用数量超过上限");
  validateEvidence(preview, change);
  const ops = JSON.stringify(change);
  const hash = createHash("sha256").update(baseId + "\n" + ops).digest("hex");
  db().prepare("INSERT INTO change_sets VALUES(?,?,?,?,?,NULL,?)").run(jobId, jobId, baseId, ops, hash, Date.now());
  return { changeId: jobId, hash, summary: change.summary };
}

export function applyDraft(base: Snapshot, change: Change, jobId: string) {
  return applyChange(base, change, jobId, runEvidence(jobId));
}

export function getDraft(id: string) {
  const draft = db().prepare("SELECT * FROM change_sets WHERE id=?").get(id) as Draft | undefined;
  if (!draft) throw new AppError(404, "变更不存在");
  return { ...draft, change: changeSchema.parse(JSON.parse(draft.ops)) };
}

function writePublishedSnapshot(snapshot: Snapshot, parent: string) {
  const version = randomUUID();
  db().prepare("INSERT INTO site_versions VALUES(?,?,?,?)").run(version, parent, JSON.stringify(snapshot.config), Date.now());
  for (const item of snapshot.pages) {
    db().prepare("INSERT OR IGNORE INTO pages VALUES(?)").run(item.id);
    const revision = item.revisionId ?? randomUUID();
    if (!item.revisionId) {
      const { id: _id, revisionId: _revisionId, ...data } = item;
      db().prepare("INSERT INTO page_revisions VALUES(?,?,?)").run(revision, item.id, JSON.stringify(data));
    }
    db().prepare("INSERT INTO site_version_pages VALUES(?,?,?,?)").run(version, item.id, revision, item.slug);
    db().prepare("INSERT INTO wiki_fts VALUES(?,?,?)").run(version, item.id, indexedText(item.title + "\n" + item.body + "\n" +
      item.layout.flatMap((block) => "text" in block ? [block.text] : []).join("\n")));
  }
  db().prepare("UPDATE site_state SET published_version_id=? WHERE id=1").run(version);
  queueTranslations();
  return version;
}

export function bootstrapPublishedArchive(change: Change, writeAssets: () => void) {
  return transaction(() => {
    const base = loadSite();
    if (base.id !== "initial" || base.pages.length) throw new AppError(409, "仅可向未发布内容的实例迁移旧站");
    writeAssets();
    return writePublishedSnapshot(applyChange(base, change, "published-archive"), base.id);
  });
}

export function publishDraft(id: string, hash: string) {
  return transaction(() => {
    const draft = getDraft(id);
    if (hash !== draft.preview_hash) throw new AppError(409, "预览已失效，请重新打开");
    if (draft.published_id) return draft.published_id;
    if (publishedVersion() !== draft.base_id) throw new AppError(409, "基线已变化，请让 Agent 基于当前版本重新生成");
    const snapshot = applyDraft(loadSite(draft.base_id), draft.change, draft.job_id);
    validateEvidence(snapshot, draft.change);
    const version = writePublishedSnapshot(snapshot, draft.base_id);
    db().prepare("UPDATE change_sets SET published_id=? WHERE id=?").run(version, id);
    return version;
  });
}
