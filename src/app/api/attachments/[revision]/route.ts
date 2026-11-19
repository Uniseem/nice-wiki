import { readFile } from "node:fs/promises";
import { hasSession, sessionToken } from "@/server/auth";
import { publicAsk, publicReading } from "@/server/config";
import { AppError, route } from "@/server/http";
import { blobPath, rawFile } from "@/server/knowledge/sources";

export const GET = route(async (request, context: { params: Promise<{ revision: string }> }) => {
  const owner = hasSession(sessionToken(request));
  if (!owner && !publicAsk && !publicReading) throw new AppError(404, "附件不可访问");
  const row = rawFile((await context.params).revision, owner);
  const data = await readFile(blobPath(row.blob_hash!));
  const header = data.subarray(0, 12).toString("hex");
  const inline = data.subarray(0, 1024).includes("%PDF-") ? "application/pdf" :
    header.startsWith("89504e470d0a1a0a") ? "image/png" : header.startsWith("ffd8ff") ? "image/jpeg" :
    /^(474946383761|474946383961)/.test(header) ? "image/gif" :
    /^52494646[0-9a-f]{8}57454250$/.test(header) ? "image/webp" : undefined;
  const safeName = encodeURIComponent(row.filename);
  return new Response(new Uint8Array(data), { headers: {
    "Content-Type": inline ?? "application/octet-stream",
    "Content-Disposition": (inline ? "inline" : "attachment") + "; filename*=UTF-8''" + safeName,
    "X-Content-Type-Options": "nosniff", "Cache-Control": "private, no-store",
  } });
});
