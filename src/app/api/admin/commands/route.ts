import { commandSchema } from "@/server/agents/run";
import { requireOwner } from "@/server/auth";
import { db, transaction } from "@/server/db";
import { AppError, jsonInput, route } from "@/server/http";
import { createJob } from "@/server/jobs";
import { publishedVersion } from "@/server/wiki/site";

export const POST = route(async (request) => {
  requireOwner(request);
  const input = await jsonInput(request, commandSchema);
  const key = request.headers.get("idempotency-key")?.slice(0, 150);
  const result = transaction(() => {
    const previous = key ? db().prepare("SELECT id,input FROM jobs WHERE kind='command' AND request_key=?").get(key) : undefined;
    if (previous) {
      const saved = JSON.parse(String(previous.input));
      if (JSON.stringify(commandSchema.parse(saved)) !== JSON.stringify(input)) {
        throw new AppError(409, "请求标识已用于其他操作");
      }
      return { jobId: previous.id, baseId: saved.baseId };
    }
    const baseId = publishedVersion();
    for (const source of input.sourceIds ?? []) {
      if (!db().prepare("SELECT 1 FROM sources WHERE id=? AND removed=0 AND active_revision=pending_revision").get(source)) {
        throw new AppError(409, "所选附件仍在处理或没有可用文本");
      }
    }
    return { jobId: createJob("command", { ...input, baseId }, key), baseId };
  });
  return Response.json(result, { status: 202 });
});
