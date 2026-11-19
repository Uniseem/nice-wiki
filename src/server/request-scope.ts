import { hasSession, sessionToken } from "./auth";
import { conversationAllowed, requestGuest } from "./agents/conversations";
import { publicAsk, publicReading } from "./config";
import { db } from "./db";
import { AppError } from "./http";
import { readJob } from "./jobs";
import { getEvidence } from "./retrieval/search";
import { citationsAllowed, findPage, loadSite, runEvidence } from "./wiki/site";

export function authorizeRun(request: Request, id: string) {
  const job = readJob(id);
  if (!job) throw new AppError(404, "任务不存在");
  if (hasSession(sessionToken(request))) return { job, owner: true };
  const input = JSON.parse(job.input);
  if (!publicAsk || job.kind !== "ask" || input.owner !== false ||
    (input.guest && !conversationAllowed(input.conversationId, false, requestGuest(request)))) throw new AppError(404, "任务不存在");
  if (job.status === "succeeded" && !citationsAllowed(runEvidence(job.id), false)) throw new AppError(404, "问答结果已不可访问");
  return { job, owner: false };
}

export function readCitation(id: string, owner: boolean) {
  if ((!owner && !publicAsk && !publicReading) || !citationsAllowed([id], owner)) throw new AppError(404, "引用不可访问");
  const row = db().prepare("SELECT chunk_id,page_id,version_id FROM citations WHERE id=?").get(id)!;
  if (row.chunk_id != null) {
    const evidence = getEvidence(Number(row.chunk_id), { owner }, true);
    if (!evidence) throw new AppError(404, "引用不可访问");
    return { type: "source" as const, evidence };
  }
  const page = findPage(loadSite(String(row.version_id)), String(row.page_id));
  if (!page) throw new AppError(404, "页面不存在");
  return { type: "wiki" as const, page, versionId: String(row.version_id) };
}
