import { z } from "zod";
import { requireOwner } from "@/server/auth";
import { maxUpload } from "@/server/config";
import { AppError, route } from "@/server/http";
import { importSource, listSources } from "@/server/knowledge/sources";

export const GET = route((request) => {
  requireOwner(request);
  return Response.json({ sources: listSources() });
});

export const POST = route(async (request) => {
  requireOwner(request);
  if (Number(request.headers.get("content-length")) > maxUpload + 256_000) throw new AppError(413, "附件超过 40 MB");
  const form = await request.formData();
  const value = form.get("file");
  const file = value instanceof File && value.size > 0 ? value : undefined;
  if (file && file.size > maxUpload) throw new AppError(413, "附件超过 40 MB");
  const title = z.string().trim().max(200).parse(form.get("title") || "");
  const text = z.string().max(2_000_000).parse(form.get("text") || "");
  const url = z.string().trim().max(4096).parse(form.get("url") || "");
  const sourceId = z.string().uuid().optional().parse(form.get("sourceId") || undefined);
  const engine = z.enum(["builtin", "layout", "markitdown", "web-rendered"]).optional().parse(form.get("engine") || undefined);
  const visibility = z.enum(["owner", "public"]).default("owner").parse(form.get("visibility") || undefined);
  if (Number(Boolean(file)) + Number(Boolean(text.trim())) + Number(Boolean(url)) !== 1) {
    throw new AppError(400, "每次导入请选择一个文件，或填写文本、网址");
  }
  if (url && !z.url({ protocol: /^https?$/ }).safeParse(url).success) throw new AppError(400, "请输入有效的 HTTP 网址");
  if (engine === "web-rendered" && !url) throw new AppError(400, "渲染后导入只适用于网址");
  const result = await importSource({
    title: title || file?.name || (url ? new URL(url).hostname : "粘贴资料"),
    filename: file?.name || (url ? "snapshot.html" : "资料.md"),
    mime: file?.type || (url ? "text/html" : "text/markdown"),
    data: file ? Buffer.from(await file.arrayBuffer()) : text.trim() ? Buffer.from(text) : undefined,
    url: url || undefined, sourceId, visibility, engine,
  });
  return Response.json(result, { status: 202 });
});
