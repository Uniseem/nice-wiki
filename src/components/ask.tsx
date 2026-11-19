"use client";

import Link from "next/link";
import { useEffect, useRef, useState, type FormEvent } from "react";
import type { AnswerSource } from "@/lib/answer-sources";
import { languageURL, type Language } from "@/lib/languages";
import type { ConversationEntry, ConversationTurn, ConversationView } from "@/server/agents/conversations";
import { finishSteps, mergeStep, toolLabels, type AgentStep } from "./agent-steps";
import { AskAnswer } from "./ask-answer";
import { endState, postJSON, requestJSON } from "./api";
import { progressText, useRun } from "./run-progress";

function Activity({ steps, live }: { steps: AgentStep[]; live: boolean }) {
  if (!steps.length) return null;
  const waiting = steps.some((step) => step.status === "running");
  return <details className="agent-activity" open>
    <summary>{waiting && live && <span className="agent-loader" aria-hidden="true">✦</span>}
      {live ? "查阅资料与工具" : "查阅过程"} <small>{steps.length} 步</small>
    </summary>
    <ol>{steps.map((step) => <li key={step.id} data-status={step.status}>
      <span className="agent-step-name">{toolLabels[step.tool] || step.tool}</span>
      <span>{step.status === "running" ? "进行中" : step.status === "failed" ? "失败" :
        step.status === "cancelled" ? "已停止" : typeof step.count === "number" ? step.count + " 条结果" : "已完成"}</span>
      {typeof step.elapsed === "number" && <small>{(step.elapsed / 1000).toFixed(1)} s</small>}
      {Boolean(step.items?.length) && <details className="agent-step-sources"><summary>查阅条目</summary>
        <ul>{step.items!.map((item) => <li key={item}>{item}</li>)}</ul></details>}
    </li>)}</ol>
  </details>;
}

export function Ask({ owner, locale, guide, initial, recent = [] }: {
  owner: boolean; locale: Language; guide?: string; initial?: ConversationView; recent?: ConversationEntry[];
}) {
  const [conversation, setConversation] = useState(initial?.id ?? "");
  const [conversations, setConversations] = useState(recent);
  const [turns, setTurns] = useState<ConversationTurn[]>(initial?.turns ?? []);
  const [answer, setAnswer] = useState<{ text: string; sources?: AnswerSource[] }>();
  const [status, setStatus] = useState("");
  const [error, setError] = useState("");
  const [sending, setSending] = useState(false);
  const sendingRef = useRef(false);
  const inputRef = useRef<HTMLTextAreaElement>(null);
  const follow = useRef(true);
  const end = useRef<HTMLDivElement>(null);
  const active = turns.findLast((turn) => !endState(turn.status));
  const jobId = active?.id ?? "";

  useEffect(() => {
    if (turns.length && follow.current) end.current?.scrollIntoView({ block: "nearest" });
  }, [answer, turns]);

  useRun(jobId, ({ type, data }) => {
    const progress = progressText(type, data);
    if (progress) setStatus(progress);
    if (type === "running" || type === "retrying") {
      setAnswer(undefined);
      setTurns((items) => items.map((turn) => turn.id === jobId ? { ...turn, steps: [] } : turn));
    }
    if (type === "tool_call" || type === "tool_result") {
      const step = data as unknown as AgentStep;
      setTurns((items) => items.map((turn) => turn.id === jobId ? { ...turn, steps: mergeStep(turn.steps ?? [], step) } : turn));
    }
    if (type === "answer") setAnswer({ text: String(data.text ?? ""), sources: data.sources as AnswerSource[] | undefined });
    if (type === "succeeded" || type === "failed" || type === "cancelled") {
      setTurns((items) => items.map((turn) => turn.id === jobId ? { ...turn, status: type,
        answer: type === "succeeded" ? String(data.answer ?? "") : null,
        sources: type === "succeeded" ? data.sources as AnswerSource[] | undefined : undefined,
        error: type === "failed" ? String(data.error ?? "问答失败") : null,
        steps: Array.isArray(data.steps) && type === "succeeded" ? data.steps as AgentStep[] :
          finishSteps(turn.steps ?? [], type === "succeeded" ? "done" : type === "failed" ? "failed" : "cancelled") } : turn));
      setAnswer(undefined);
      setStatus("");
    }
  });

  function selectConversation(id: string) {
    setConversation(id);
    const url = new URL(window.location.href);
    if (id) url.searchParams.set("conversation", id);
    else url.searchParams.delete("conversation");
    window.history.replaceState(null, "", url);
  }

  async function ask(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (sendingRef.current || active) return;
    const form = event.currentTarget;
    const data = new FormData(form);
    const question = String(data.get("question")).trim();
    if (!question) return;
    const mode = String(data.get("mode"));
    setError("");
    sendingRef.current = true;
    setSending(true);
    try {
      const result = await postJSON<{ jobId: string; conversationId: string }>("/api/ask",
        { question, mode, locale, conversationId: conversation || undefined });
      setConversations((items) => {
        const entry = items.find((item) => item.id === result.conversationId) ??
          { id: result.conversationId, question: Array.from(question).slice(0, 70).join("") };
        return [entry, ...items.filter((item) => item.id !== entry.id)].slice(0, 20);
      });
      selectConversation(result.conversationId);
      setStatus("等待处理");
      follow.current = true;
      setTurns((items) => [...items, { id: result.jobId, question, answer: null, status: "queued", error: null }]);
      if (inputRef.current) inputRef.current.value = "";
    } catch (error) {
      setError(error instanceof Error ? error.message : "问答失败");
    } finally {
      sendingRef.current = false;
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

  const empty = !turns.length;
  const stop = Boolean(owner && active);
  return <section id="ask" className="ask" lang={locale} data-empty={empty}>
    <div className="ask-thread" onScroll={({ currentTarget }) => {
      follow.current = currentTarget.scrollHeight - currentTarget.scrollTop - currentTarget.clientHeight < 72;
    }}>
      <header className="ask-heading">
        <h1 className={empty ? undefined : "ask-title-hidden"}>{empty ? "从一个问题开始" : "知识问答"}</h1>
        {empty && <p>问一个关于本站或文档的问题，Agent 会查阅资料并附上来源。</p>}
      </header>
      {conversations.length > 0 && <details className="conversation-history">
        <summary>最近对话</summary>
        <ul>{conversations.map((entry) => <li key={entry.id}>{entry.id === conversation
          ? <span aria-current="true">{entry.question}</span>
          : <Link href={languageURL("/ask?conversation=" + entry.id, locale)}>{entry.question}</Link>}</li>)}</ul>
      </details>}
      {!empty && <ol className="chat-list">{turns.map((turn) => <li key={turn.id} className="answer">
        <p className="question">{turn.question}</p>
        <Activity steps={turn.steps ?? []} live={turn.id === jobId} />
        {turn.answer && <AskAnswer text={turn.answer} locale={locale} sources={turn.sources} />}
        {turn.error && <p className="error" role="alert">{turn.error}</p>}
        {turn.status === "cancelled" && <p className="muted">已取消</p>}
        {turn.id === jobId && <div>
          {!turn.steps?.length && <p className="run-status" role="status"><span className="agent-loader" aria-hidden="true">✦</span> {status || "正在恢复任务"}</p>}
          {answer?.text && <AskAnswer text={answer.text} locale={locale} sources={answer.sources} streaming />}
        </div>}
      </li>)}</ol>}
      <div ref={end} />
    </div>
    <div className="ask-dock">
      <form className="ask-composer" onSubmit={ask}>
        {!empty && <button type="button" className="ask-reset" aria-label="新对话" title="新对话" disabled={sending || Boolean(active)} onClick={() => {
          selectConversation(""); setTurns([]); setAnswer(undefined); setStatus(""); setError(""); inputRef.current?.focus();
        }}><span aria-hidden="true" /></button>}
        <textarea ref={inputRef} aria-label="提问" name="question" rows={1} required maxLength={5000}
          placeholder="问问本站文档…"
          onKeyDown={(event) => {
            if (event.key !== "Enter" || event.shiftKey || event.nativeEvent.isComposing || event.keyCode === 229) return;
            event.preventDefault();
            if (!active && !sendingRef.current && event.currentTarget.value.trim()) event.currentTarget.form?.requestSubmit();
          }} />
        <div className="ask-actions">
          <div className="ask-mode"><select name="mode" aria-label="问答模式" defaultValue="quick">
            <option value="quick">快速问答</option><option value="deep">深度问答</option>
          </select></div>
          <button type={stop ? "button" : "submit"} className="send-question" aria-label={stop ? "停止" : "发送提问"}
            title={stop ? "停止" : "发送提问"} data-stop={stop || undefined} disabled={!stop && (sending || Boolean(active))}
            onClick={stop ? () => void cancel() : undefined}><span aria-hidden="true" /></button>
        </div>
      </form>
      {error && <p className="error" role="alert">{error}</p>}
    </div>
    {empty && guide && <div className="ask-starters">
      <button type="button" className="secondary" onClick={() => {
        if (!inputRef.current) return;
        inputRef.current.value = "这个网站是做什么的？";
        inputRef.current.form?.requestSubmit();
      }}>这个网站是做什么的？</button>
      <Link href={guide}>阅读本站指南</Link>
    </div>}
  </section>;
}
