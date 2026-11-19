import { randomBytes, randomUUID } from "node:crypto";
import { conversationAllowed, guestChatAge, guestChatCookie, guestKey, requestGuest, validGuest } from "@/server/agents/conversations";
import { askSchema } from "@/server/agents/run";
import { hasSession, sessionToken } from "@/server/auth";
import { configuredOrigin, publicAsk } from "@/server/config";
import { db, transaction } from "@/server/db";
import { AppError, jsonInput, route } from "@/server/http";
import { createJob } from "@/server/jobs";

export const POST = route(async (request) => {
  const owner = hasSession(sessionToken(request));
  if (!owner && !publicAsk) throw new AppError(401, "请先登录");
  const input = await jsonInput(request, askSchema);
  const token = owner ? undefined : validGuest(requestGuest(request)) ?? randomBytes(32).toString("base64url");
  const conversationId = input.conversationId ?? randomUUID();
  const jobId = transaction(() => {
    if (input.conversationId) {
      if (!conversationAllowed(conversationId, owner, token)) throw new AppError(404, "会话不存在");
      if (db().prepare("SELECT 1 FROM messages m JOIN jobs j ON j.id=m.job_id WHERE m.conversation_id=? " +
        "AND j.status IN ('queued','running') LIMIT 1").get(conversationId)) throw new AppError(409, "此对话已有问题正在处理");
    }
    if (!owner && Number(db().prepare("SELECT count(*) AS n FROM jobs WHERE kind='ask' AND created>? AND json_extract(input,'$.owner')=0")
      .get(Date.now() - 60_000)!.n) >= 8) throw new AppError(429, "访客问答繁忙，请稍后重试");
    db().prepare("INSERT OR IGNORE INTO conversation(id,created,owner,guest_key) VALUES(?,?,?,?)")
      .run(conversationId, Date.now(), Number(owner), guestKey(token));
    const id = createJob("ask", { ...input, conversationId, owner, ...(token ? { guest: true } : {}) });
    db().prepare("INSERT INTO messages (conversation_id,job_id,role,body) VALUES (?,?,'user',?)").run(conversationId, id, input.question);
    return id;
  });
  const response = Response.json({ jobId, conversationId }, { status: 202 });
  if (token) {
    const secure = new URL(configuredOrigin || request.url).protocol === "https:" ? "; Secure" : "";
    response.headers.set("Set-Cookie", guestChatCookie + "=" + token +
      "; Path=/; HttpOnly; SameSite=Strict; Max-Age=" + guestChatAge + secure);
  }
  return response;
});
