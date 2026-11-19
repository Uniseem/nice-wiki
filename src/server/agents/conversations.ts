import { db } from "../db";
import type { JobStatus } from "../jobs";

export type ConversationTurn = { id: string; question: string; answer: string | null; status: JobStatus; error: string | null };
export type ConversationEntry = { id: string; question: string };
export type ConversationView = { id: string; turns: ConversationTurn[] };

export function recentConversations(): ConversationEntry[] {
  return db().prepare("SELECT c.id,(SELECT substr(m.body,1,70) FROM messages m " +
    "WHERE m.conversation_id=c.id AND m.role='user' ORDER BY m.id LIMIT 1) AS question " +
    "FROM conversation c WHERE c.owner=1 ORDER BY (SELECT max(m.id) FROM messages m " +
    "WHERE m.conversation_id=c.id AND m.role='user') DESC LIMIT 20").all()
    .map((row) => ({ id: String(row.id), question: String(row.question || "问答会话") }));
}

export function readConversation(id: string): ConversationView | undefined {
  if (!db().prepare("SELECT 1 FROM conversation WHERE id=? AND owner=1").get(id)) return;
  const turns = db().prepare("SELECT j.id,j.status,j.error,m.body AS question,a.body AS answer FROM messages m " +
    "JOIN jobs j ON j.id=m.job_id LEFT JOIN messages a ON a.job_id=m.job_id AND a.role='assistant' " +
    "WHERE m.conversation_id=? AND m.role='user' ORDER BY m.id DESC LIMIT 40").all(id)
    .reverse().map((row) => ({ ...row }) as ConversationTurn);
  return { id, turns };
}
