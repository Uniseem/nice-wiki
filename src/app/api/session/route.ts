import { z } from "zod";
import { cookieHeader, login, revokeSession, sessionToken } from "@/server/auth";
import { jsonInput, route } from "@/server/http";

export const POST = route(async (request) => {
  const { password } = await jsonInput(request, z.object({ password: z.string().min(1).max(256) }));
  const token = await login(password);
  return Response.json({ ok: true }, { headers: { "Set-Cookie": cookieHeader(request, token) } });
});

export const DELETE = route((request) => {
  revokeSession(sessionToken(request));
  return Response.json({ ok: true }, { headers: { "Set-Cookie": cookieHeader(request) } });
});
