import { requireOwner } from "@/server/auth";
import { route } from "@/server/http";
import { cancelJob } from "@/server/jobs";
import { authorizeRun } from "@/server/request-scope";

type Context = { params: Promise<{ id: string }> };

export const GET = route(async (request, context: Context) => {
  const { job } = authorizeRun(request, (await context.params).id);
  return Response.json({ id: job.id, kind: job.kind, status: job.status,
    result: job.result ? JSON.parse(job.result) : null, error: job.error }, { headers: { "Cache-Control": "no-store" } });
});

export const DELETE = route(async (request, context: Context) => {
  requireOwner(request);
  cancelJob((await context.params).id);
  return Response.json({ ok: true });
});
