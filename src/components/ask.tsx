"use client";

import { useState, type FormEvent } from "react";
import { MarkdownView } from "./wiki/view";
import { postJSON, requestJSON } from "./api";
import { useRun } from "./run-progress";

export function Ask({ owner }: { owner: boolean }) {
  const [jobId, setJob] = useState("");
  const [conversation, setConversation] = useState("");
  const [turns, setTurns] = useState<{ question: string; answer: string }[]>([]);
  const [question, setQuestion] = useState("");
  const [answer, setAnswer] = useState("");
  const [status, setStatus] = useState("");
  const [error, setError] = useState("");
  const [working, setWorking] = useState(false);

  useRun(jobId, ({ type, data }) => {
    if (type === "progress") setStatus(String(data.text ?? ""));
    if (type === "answer") setAnswer(String(data.text ?? ""));
    if (type === "succeeded") {
      setTurns((items) => [...items, { question, answer: String(data.answer ?? "") }]);
      setAnswer("");
      setQuestion("");
      setStatus("");
      setWorking(false);
      setJob("");
    }
    if (type === "failed" || type === "cancelled") {
      setError(String(data.error ?? "问答已取消"));
      setWorking(false);
      setJob("");
    }
  });

  async function ask(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const input = event.currentTarget;
    const form = new FormData(input);
    setStatus("排队中");
    setError("");
    setWorking(true);
    setAnswer("");
    try {
      const value = String(form.get("question")).trim();
      const result = await postJSON<{ jobId: string; conversationId: string }>("/api/ask",
        { question: value, mode: form.get("mode"), conversationId: owner && conversation ? conversation : undefined });
      setQuestion(value);
      setConversation(result.conversationId);
      setJob(result.jobId);
      input.reset();
    } catch (error) {
      setError(error instanceof Error ? error.message : "问答失败");
      setWorking(false);
    }
  }
  return <section className="panel">
    <h2>知识问答</h2>
    {turns.map((turn, index) => <article className="answer" key={index}><strong>{turn.question}</strong><MarkdownView text={turn.answer} /></article>)}
    {working && <div aria-live="polite"><strong>{question}</strong><p className="muted">{status}</p>
      {answer && <MarkdownView text={answer} />}</div>}
    <form className="stack" onSubmit={ask}>
      <label>提问<textarea name="question" rows={3} required maxLength={5000} /></label>
      <div className="row"><select name="mode" aria-label="问答模式" defaultValue="quick">
        <option value="quick">快速问答</option><option value="deep">深度问答</option>
      </select><button disabled={working}>提问</button>
        {working && owner && jobId && <button type="button" className="secondary"
          onClick={() => void requestJSON("/api/runs/" + jobId, { method: "DELETE" })}>取消</button>}
        {!working && turns.length > 0 && <button type="button" className="secondary" onClick={() => { setConversation(""); setTurns([]); }}>新对话</button>}
      </div>
    </form>
    {error && <p className="error" role="alert">{error}</p>}
  </section>;
}
