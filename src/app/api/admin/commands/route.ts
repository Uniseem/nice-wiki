import { commandSchema } from "@/server/agents/run";
import { requireOwner } from "@/server/auth";
import { db, transaction } from "@/server/db";
import { AppError, jsonInput, route } from "@/server/http";
import { createJob } from "@/server/jobs";
import { publishedVersion } from "@/server/wiki/site";

export const POST = route(async (request) => {
  requireOwner(request);
  const input = await jsonInput(request, commandSchema);
  const baseId = publishedVersion();
  const key = request.headers.get("idempotency-key")?.slice(0, 150);
  const jobId = transaction(() => {
    for (const source of input.sourceIds ?? []) {
      if (!db().prepare("SELECT 1 FROM sources WHERE id=? AND removed=0 AND active_revision=pending_revision").get(source)) {
        throw new AppError(409, "所选附件仍在处理或没有可用文本");
      }
    }
    return createJob("command", { ...input, baseId }, key);
  });
  return Response.json({ jobId, baseId }, { status: 202 });
});
