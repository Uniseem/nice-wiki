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
  const pdf = row.filename.toLowerCase().endsWith(".pdf") && data.subarray(0, 1024).includes("%PDF-");
  const safeName = encodeURIComponent(row.filename);
  return new Response(new Uint8Array(data), { headers: {
    "Content-Type": pdf ? "application/pdf" : "application/octet-stream",
    "Content-Disposition": (pdf ? "inline" : "attachment") + "; filename*=UTF-8''" + safeName,
    "X-Content-Type-Options": "nosniff", "Cache-Control": "private, no-store",
  } });
});
