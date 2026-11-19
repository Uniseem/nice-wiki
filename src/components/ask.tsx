"use client";

import Link from "next/link";
import { useState, type FormEvent } from "react";
import type { ConversationEntry, ConversationTurn, ConversationView } from "@/server/agents/conversations";
import { MarkdownView } from "./wiki/view";
import { endState, postJSON, requestJSON } from "./api";
import { progressText, useRun } from "./run-progress";

export function Ask({ owner, initial, recent = [] }: {
  owner: boolean; initial?: ConversationView; recent?: ConversationEntry[];
}) {
  const [conversation, setConversation] = useState(initial?.id ?? "");
  const [conversations, setConversations] = useState(recent);
  const [turns, setTurns] = useState<ConversationTurn[]>(initial?.turns ?? []);
  const [answer, setAnswer] = useState("");
  const [status, setStatus] = useState("");
  const [error, setError] = useState("");
  const [sending, setSending] = useState(false);
  const active = turns.findLast((turn) => !endState(turn.status));
  const jobId = active?.id ?? "";

  useRun(jobId, ({ type, data }) => {
    const progress = progressText(type, data);
    if (progress) setStatus(progress);
    if (type === "running" || type === "retrying") setAnswer("");
    if (type === "answer") setAnswer(String(data.text ?? ""));
    if (type === "succeeded" || type === "failed" || type === "cancelled") {
      setTurns((items) => items.map((turn) => turn.id === jobId ? { ...turn, status: type,
        answer: type === "succeeded" ? String(data.answer ?? "") : null,
        error: type === "failed" ? String(data.error ?? "问答失败") : null } : turn));
      setAnswer("");
      setStatus("");
    }
  });

  function selectConversation(id: string) {
    setConversation(id);
    if (!owner) return;
    const url = new URL(window.location.href);
    if (id) url.searchParams.set("conversation", id);
    else url.searchParams.delete("conversation");
    window.history.replaceState(null, "", url);
  }

  async function ask(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const form = event.currentTarget;
    const data = new FormData(form);
    const question = String(data.get("question")).trim();
    const mode = String(data.get("mode"));
    setError("");
    setSending(true);
    try {
      const result = await postJSON<{ jobId: string; conversationId: string }>("/api/ask",
        { question, mode, conversationId: owner && conversation ? conversation : undefined });
      if (owner) {
        setConversations((items) => {
          const entry = items.find((item) => item.id === result.conversationId) ??
            { id: result.conversationId, question: Array.from(question).slice(0, 70).join("") };
          return [entry, ...items.filter((item) => item.id !== entry.id)].slice(0, 20);
        });
      }
      selectConversation(result.conversationId);
      setStatus("等待处理");
      setTurns((items) => [...items, { id: result.jobId, question, answer: null, status: "queued", error: null }]);
      const field = form.elements.namedItem("question");
      if (field instanceof HTMLTextAreaElement) field.value = "";
    } catch (error) {
      setError(error instanceof Error ? error.message : "问答失败");
    } finally {
      setSending(false);
    }
  }

  async function cancel() {
    try {
      await requestJSON("/api/runs/" + jobId, { method: "DELETE" });
    } catch (error) {
      setError(error instanceof Error ? error.message : "取消失败");
    }
  }

  return <section id="ask" className="ask" data-empty={!turns.length}>
    <div className="section-heading">
      <h1>知识问答</h1>
      {(owner ? conversation : turns.length > 0) && <button type="button" className="secondary"
        disabled={sending} onClick={() => { selectConversation(""); setTurns([]); setAnswer(""); setStatus(""); setError(""); }}>新对话</button>}
    </div>
    {conversations.length > 0 && <details className="conversation-history">
      <summary>最近对话</summary>
      <ul>{conversations.map((entry) => <li key={entry.id}>{entry.id === conversation
        ? <span aria-current="true">{entry.question}</span>
        : <Link href={"/ask?conversation=" + entry.id}>{entry.question}</Link>}</li>)}</ul>
    </details>}
    {turns.length > 0 && <ol className="chat-list">{turns.map((turn) => <li key={turn.id} className="answer">
      <p className="question">{turn.question}</p>
      {turn.answer && <MarkdownView text={turn.answer} />}
      {turn.error && <p className="error" role="alert">{turn.error}</p>}
      {turn.status === "cancelled" && <p className="muted">已取消</p>}
      {turn.id === jobId && <div>
        <p className="run-status" role="status">{status || "正在恢复任务进度"}</p>
        {answer && <MarkdownView text={answer} />}
      </div>}
    </li>)}</ol>}
    <form className="stack ask-composer" onSubmit={ask}>
      <textarea aria-label="提问" name="question" rows={1} required maxLength={5000}
        placeholder="例如：这份文档规定了哪几个步骤？" />
      <div className="row"><select name="mode" aria-label="问答模式" defaultValue="quick">
        <option value="quick">快速问答</option><option value="deep">深度问答</option>
      </select><button disabled={sending || Boolean(active)}>{sending ? "正在提交…" : "提问"}</button>
        {owner && active && <button type="button" className="secondary" onClick={() => void cancel()}>取消</button>}
      </div>
    </form>
    {error && <p className="error" role="alert">{error}</p>}
  </section>;
}
