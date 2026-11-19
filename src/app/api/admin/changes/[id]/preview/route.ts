import { requireOwner } from "@/server/auth";
import { route } from "@/server/http";
import { applyChange, getDraft, loadSite } from "@/server/wiki/site";

export const GET = route(async (request, context: { params: Promise<{ id: string }> }) => {
  requireOwner(request);
  const draft = getDraft((await context.params).id);
  const base = loadSite(draft.base_id);
  return Response.json({ hash: draft.preview_hash, summary: draft.change.summary, operations: draft.change.ops,
    base, preview: applyChange(base, draft.change, draft.job_id), publishedId: draft.published_id });
});
