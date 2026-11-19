import { z } from "zod";
import { readFile } from "node:fs/promises";
import { requireOwner } from "@/server/auth";
import { db } from "@/server/db";
import { AppError, jsonInput, route } from "@/server/http";
import { blobPath, importSource, updateSource } from "@/server/knowledge/sources";

type Context = { params: Promise<{ id: string }> };

export const PATCH = route(async (request, context: Context) => {
  requireOwner(request);
  const { id } = await context.params;
  const { visibility } = await jsonInput(request, z.object({ visibility: z.enum(["owner", "public"]) }));
  updateSource(id, visibility, false);
  return Response.json({ ok: true });
});

export const POST = route(async (request, context: Context) => {
  requireOwner(request);
  const { id } = await context.params;
  const { engine } = await jsonInput(request, z.object({ engine: z.enum(["builtin", "layout", "markitdown", "web-rendered"]).optional() }));
  const existing = db().prepare("SELECT s.title,r.filename,r.mime,r.blob_hash,r.locator_url FROM sources s " +
    "JOIN source_revisions r ON r.id=COALESCE(s.pending_revision,s.active_revision) WHERE s.id=? AND s.removed=0").get(id);
  if (!existing) throw new AppError(404, "资料不存在");
  if (engine === "web-rendered" && !existing.locator_url) throw new AppError(400, "渲染后导入只适用于网址");
  const result = await importSource({ title: String(existing.title), filename: String(existing.filename),
    mime: String(existing.mime), sourceId: id, engine, url: existing.locator_url ? String(existing.locator_url) : undefined,
    data: existing.blob_hash ? await readFile(blobPath(String(existing.blob_hash))) : undefined });
  return Response.json(result, { status: 202 });
});

export const DELETE = route(async (request, context: Context) => {
  requireOwner(request);
  updateSource((await context.params).id, undefined, true);
  return Response.json({ ok: true });
});
