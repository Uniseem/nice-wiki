import { createHash, randomUUID } from "node:crypto";
import { db, transaction } from "../db";
import { AppError } from "../http";
import { ftsQuery, indexedText } from "../retrieval/rank";
import { changeSchema, pageSchema, siteConfigSchema, type Block, type Change, type Snapshot, type WikiPage } from "./schema";

type Draft = {
  id: string; job_id: string; base_id: string; ops: string; preview_hash: string; published_id: string | null;
};

export function publishedVersion() {
  return String(db().prepare("SELECT published_version_id FROM site_state WHERE id=1").get()!.published_version_id);
}

export function loadSite(id = publishedVersion()): Snapshot {
  const row = db().prepare("SELECT config FROM site_versions WHERE id=?").get(id);
  if (!row) throw new AppError(404, "站点版本不存在");
  const pages = db().prepare("SELECT p.page_id,p.revision_id,r.data FROM site_version_pages p " +
    "JOIN page_revisions r ON r.id=p.revision_id WHERE p.version_id=? ORDER BY p.slug").all(id);
  return { id, config: siteConfigSchema.parse(JSON.parse(String(row.config))), pages: pages.map((page) => ({
    ...pageSchema.parse(JSON.parse(String(page.data))), id: String(page.page_id), revisionId: String(page.revision_id),
  })) };
}

export function findPage(snapshot: Snapshot, target: string) {
  return snapshot.pages.find((page) => page.id === target || page.slug === target);
}

export function publicPage(page: WikiPage) {
  return page.visibility === "public" && page.citations.every((id) => citationAllowed(id, false));
}

export function readableSite(owner: boolean, id = publishedVersion()) {
  const site = loadSite(id);
  if (owner) return site;
  const showHomepage = site.config.homepageVisibility === "public" &&
    site.config.homepageCitations.every((citation) => citationAllowed(citation, false));
  return { ...site, config: showHomepage ? site.config : { ...site.config, title: "nice-wiki", homepage: [] },
    pages: site.pages.filter(publicPage) };
}

export function recentVersions() {
  return db().prepare("SELECT id,parent_id,created FROM site_versions ORDER BY created DESC LIMIT 40").all();
}

export function searchWiki(query: string, site: Snapshot) {
  const match = ftsQuery(query);
  if (!match) return [];
  const allowed = new Map(site.pages.map((page) => [page.id, page]));
  return db().prepare("SELECT page_id FROM wiki_fts WHERE wiki_fts MATCH ? AND version_id=? ORDER BY bm25(wiki_fts),page_id LIMIT 30")
    .all(match, site.id).flatMap((row) => {
      const page = allowed.get(String(row.page_id));
      return page ? [page] : [];
    }).slice(0, 10);
}

export function citationAllowed(id: string, owner: boolean, visited: ReadonlySet<string> = new Set()): boolean {
  if (visited.has(id) || visited.size >= 12) return false;
  const row = db().prepare("SELECT i.chunk_id,i.page_id,r.data,s.visibility,s.removed FROM citations i " +
    "LEFT JOIN chunks c ON c.id=i.chunk_id LEFT JOIN source_revisions v ON v.id=c.revision_id LEFT JOIN sources s ON s.id=v.source_id " +
    "LEFT JOIN site_version_pages p ON p.version_id=i.version_id AND p.page_id=i.page_id " +
    "LEFT JOIN page_revisions r ON r.id=p.revision_id WHERE i.id=?").get(id);
  if (!row) return false;
  if (row.chunk_id != null) return row.removed === 0 && (owner || row.visibility === "public");
  if (row.data == null) return false;
  if (owner) return true;
  const historical = pageSchema.parse(JSON.parse(String(row.data)));
  const current = findPage(loadSite(), String(row.page_id));
  const next = new Set([...visited, id]);
  return historical.visibility === "public" && current?.visibility === "public" &&
    [...new Set([...historical.citations, ...current.citations])].every((reference) => citationAllowed(reference, false, next));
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

export function applyChange(base: Snapshot, change: Change, seed: string) {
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
        site.pages.push({ ...operation.page, id: nextId(seed, index), revisionId: null });
        break;
      case "update_page":
        Object.assign(page(operation.page), operation.changes, { revisionId: null });
        break;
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
        site.config.homepageCitations = operation.citations ?? [];
        break;
      case "set_navigation":
        site.config.navigation = operation.items;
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
    pageSchema.parse(item);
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

function validateEvidence(site: Snapshot) {
  if (site.config.homepageVisibility === "public" && site.config.homepageCitations.some((id) => !citationAllowed(id, false))) {
    throw new AppError(422, "公开首页引用了不可公开的资料");
  }
  for (const page of site.pages) {
    if (page.revisionId) continue;
    for (const id of page.citations) {
      if (!citationAllowed(id, page.visibility === "owner")) throw new AppError(422, "页面引用无效或访问范围不足");
    }
  }
}

export function saveDraft(jobId: string, baseId: string, change: Change) {
  const usedSources = db().prepare("SELECT id FROM citations WHERE job_id=?").all(jobId).map((row) => String(row.id));
  for (const operation of change.ops) {
    if (operation.type === "set_homepage") {
      operation.citations = [...new Set([...(operation.citations ?? []), ...usedSources])];
      if (operation.citations.length > 120) throw new AppError(422, "首页引用数量超过上限");
    }
  }
  const preview = applyChange(loadSite(baseId), change, jobId);
  if (preview.pages.some((page) => !page.revisionId && page.visibility === "public") &&
    usedSources.some((reference) => !citationAllowed(reference, false))) {
    throw new AppError(422, "公开页面的生成使用了私有资料，请限定公开资料重新起草");
  }
  validateEvidence(preview);
  const ops = JSON.stringify(change);
  const hash = createHash("sha256").update(baseId + "\n" + ops).digest("hex");
  db().prepare("INSERT INTO change_sets VALUES(?,?,?,?,?,NULL,?)").run(jobId, jobId, baseId, ops, hash, Date.now());
  return { changeId: jobId, hash, summary: change.summary };
}

export function getDraft(id: string) {
  const draft = db().prepare("SELECT * FROM change_sets WHERE id=?").get(id) as Draft | undefined;
  if (!draft) throw new AppError(404, "变更不存在");
  return { ...draft, change: changeSchema.parse(JSON.parse(draft.ops)) };
}

export function drafts() {
  return db().prepare("SELECT id,base_id,published_id,created,json_extract(ops,'$.summary') AS summary FROM change_sets ORDER BY created DESC LIMIT 25").all();
}

export function publishDraft(id: string, hash: string) {
  return transaction(() => {
    const draft = getDraft(id);
    if (hash !== draft.preview_hash) throw new AppError(409, "预览已失效，请重新打开");
    if (draft.published_id) return draft.published_id;
    if (publishedVersion() !== draft.base_id) throw new AppError(409, "基线已变化，请让 Agent 基于当前版本重新生成");
    const snapshot = applyChange(loadSite(draft.base_id), draft.change, draft.job_id);
    validateEvidence(snapshot);
    const version = randomUUID();
    db().prepare("INSERT INTO site_versions VALUES(?,?,?,?)").run(version, draft.base_id, JSON.stringify(snapshot.config), Date.now());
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
    db().prepare("UPDATE change_sets SET published_id=? WHERE id=?").run(version, id);
    return version;
  });
}
