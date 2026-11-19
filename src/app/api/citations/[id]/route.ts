import { hasSession, sessionToken } from "@/server/auth";
import { route } from "@/server/http";
import { readCitation } from "@/server/request-scope";

export const GET = route(async (request, context: { params: Promise<{ id: string }> }) => {
  const owner = hasSession(sessionToken(request));
  return Response.json(readCitation((await context.params).id, owner));
});
