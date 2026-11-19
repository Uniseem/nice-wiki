import { z } from "zod";
import { cookieHeader, setup } from "@/server/auth";
import { jsonInput, route } from "@/server/http";

export const POST = route(async (request) => {
  const input = await jsonInput(request, z.object({
    password: z.string().min(8).max(256),
    token: z.string().max(512).default(""),
  }));
  const token = await setup(input.password, input.token);
  return Response.json({ ok: true }, { status: 201, headers: { "Set-Cookie": cookieHeader(request, token) } });
});
