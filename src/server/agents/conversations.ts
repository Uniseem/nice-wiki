import { secureHash } from "../auth";
import { db } from "../db";
import type { JobStatus } from "../jobs";
import { citationsAllowed, runEvidence } from "../wiki/site";
import { finishSteps, mergeStep, type AgentStep } from "../../components/agent-steps";
import type { AnswerSource } from "../../lib/answer-sources";
import { readAnswerSources } from "./citations";

export const guestChatCookie = "nice_wiki_guest";
export const guestChatAge = 14 * 24 * 3600;
export const validGuest = (token?: string) => token && /^[A-Za-z0-9_-]{43}$/.test(token) ? token : undefined;
export const guestKey = (token?: string) => validGuest(token) ? secureHash(token!) : null;
export const requestGuest = (request: Request) => request.headers.get("cookie")?.match(/(?:^|;\s*)nice_wiki_guest=([A-Za-z0-9_-]+)/)?.[1];

export type ConversationTurn = { id: string; question: string; answer: string | null; status: JobStatus; error: string | null; steps?: AgentStep[]; sources?: AnswerSource[] };
export type ConversationEntry = { id: string; question: string };
export type ConversationView = { id: string; turns: ConversationTurn[] };

export function recentConversations(owner = true, token?: string): ConversationEntry[] {
  if (!owner && !guestKey(token)) return [];
  return db().prepare("SELECT c.id,(SELECT substr(m.body,1,70) FROM messages m " +
    "WHERE m.conversation_id=c.id AND m.role='user' ORDER BY m.id LIMIT 1) AS question " +
    "FROM conversation c WHERE (c.owner=1 AND ?) OR (c.owner=0 AND c.guest_key=? AND c.created>=?) " +
    "ORDER BY (SELECT max(m.id) FROM messages m WHERE m.conversation_id=c.id AND m.role='user') DESC LIMIT 20")
    .all(Number(owner), owner ? null : guestKey(token), Date.now() - guestChatAge * 1000)
    .map((row) => ({ id: String(row.id), question: String(row.question || "问答会话") }));
}

export function conversationAllowed(id: string, owner: boolean, token?: string) {
  return Boolean(db().prepare("SELECT 1 FROM conversation WHERE id=? AND ((owner=1 AND ?) OR " +
    "(owner=0 AND guest_key=? AND created>=?))")
    .get(id, Number(owner), owner ? null : guestKey(token), Date.now() - guestChatAge * 1000));
}

export function readSteps(id: string, status: JobStatus, includeItems = true) {
  let steps: AgentStep[] = [];
  const rows = db().prepare("SELECT type,payload FROM run_events WHERE job_id=? AND " +
    "type IN ('running','retrying','tool_call','tool_result') ORDER BY id").all(id);
  for (const row of rows) {
    if (row.type === "running" || row.type === "retrying") steps = [];
    else {
      const step = JSON.parse(String(row.payload)) as AgentStep;
      if (!includeItems) delete step.items;
      steps = mergeStep(steps, step);
    }
  }
  return status === "succeeded" ? finishSteps(steps, "done") : status === "failed" ? finishSteps(steps, "failed") :
    status === "cancelled" ? finishSteps(steps, "cancelled") : steps;
}

export function readConversation(id: string, owner = true, token?: string): ConversationView | undefined {
  if (!conversationAllowed(id, owner, token)) return;
  const turns = db().prepare("SELECT j.id,j.status,j.error,m.body AS question,a.body AS answer FROM messages m " +
    "JOIN jobs j ON j.id=m.job_id LEFT JOIN messages a ON a.job_id=m.job_id AND a.role='assistant' " +
    "WHERE m.conversation_id=? AND m.role='user' ORDER BY m.id DESC LIMIT 40").all(id)
    .reverse().map((row): ConversationTurn => ({ id: String(row.id), question: String(row.question), answer: row.answer as string | null,
      status: row.status as JobStatus, error: row.error as string | null })).map((turn) => {
      if (!owner && turn.status === "succeeded" && !citationsAllowed(runEvidence(turn.id), false)) {
        return { ...turn, status: "failed" as const, answer: null, error: "原问答的资料访问范围已变化" };
      }
      return { ...turn, steps: readSteps(turn.id, turn.status, owner || turn.status === "succeeded"),
        sources: turn.answer ? readAnswerSources(turn.id, turn.answer) : undefined };
    });
  return { id, turns };
}
