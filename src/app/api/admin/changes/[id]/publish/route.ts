import { z } from "zod";
import { requireOwner } from "@/server/auth";
import { jsonInput, route } from "@/server/http";
import { publishDraft } from "@/server/wiki/site";

export const POST = route(async (request, context: { params: Promise<{ id: string }> }) => {
  requireOwner(request);
  const { hash } = await jsonInput(request, z.object({ hash: z.string().regex(/^[0-9a-f]{64}$/) }));
  const version = publishDraft((await context.params).id, hash);
  return Response.json({ version });
});
