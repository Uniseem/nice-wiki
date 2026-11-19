"use client";

import Link from "next/link";
import { useEffect, useRef, useState, type FormEvent, type ReactNode } from "react";
import type { CommandRun } from "@/server/jobs";
import type { SourceSummary } from "@/server/knowledge/sources";
import { endState, postJSON, requestJSON, type RunState } from "./api";
import { progressText, useRun } from "./run-progress";

type Source = SourceSummary;
type ImportResult = { id: string; revisionId: string; jobId: string };

const statusText: Record<string, string> = { queued: "等待处理", running: "正在处理", ready: "可用", partial: "部分可用",
  unsupported: "未提取正文", locked: "需解锁", failed: "失败", cancelled: "已取消", unavailable: "暂不可用" };
const importModes = { file: "文件", text: "文本", url: "网址" } as const;
const timeFormat = new Intl.DateTimeFormat("zh-CN", { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit", timeZone: "Asia/Shanghai" });

async function importAttachment(file: File) {
  const data = new FormData();
  data.set("file", file);
  return requestJSON<ImportResult>("/api/admin/sources", { method: "POST", body: data });
}

async function waitForSource(jobId: string) {
  for (let tries = 0; tries < 900; tries++) {
    const run = await requestJSON<RunState>("/api/runs/" + jobId);
    if (run.status === "succeeded" && Number(run.result?.chunks) > 0) return;
    if (endState(run.status)) throw new Error(run.error || "附件没有可用正文，请在资料列表查看原因");
    await new Promise((resolve) => setTimeout(resolve, 700));
  }
  throw new Error("附件仍在处理中，可在资料列表继续查看进度");
}

export function AdminWorkspace({ initialSources, recentRuns, modelReady, versions }: {
  initialSources: Source[]; recentRuns: CommandRun[]; modelReady: boolean; versions: ReactNode;
}) {
  const [sources, setSources] = useState(initialSources);
  const [runs, setRuns] = useState(recentRuns);
  const [notice, setNotice] = useState("");
  const [error, setError] = useState("");
  const [sourceError, setSourceError] = useState("");
  const [manageError, setManageError] = useState("");
  const [submitting, setSubmitting] = useState(false);
  const [uploading, setUploading] = useState(false);
  const [importMode, setImportMode] = useState<keyof typeof importModes>("file");
  const [jobId, setJob] = useState(recentRuns.find((run) => !endState(run.status))?.id ?? "");
  const [change, setChange] = useState("");
  const [instruction, setInstruction] = useState("");
  const refreshSequence = useRef(0);
  const usable = sources.filter((source) => source.active_revision && source.active_revision === source.pending_revision);
  const working = submitting || Boolean(jobId);

  async function refresh() {
    const sequence = ++refreshSequence.current;
    const result = await requestJSON<{ sources: Source[] }>("/api/admin/sources");
    if (sequence === refreshSequence.current) setSources(result.sources);
  }

  const active = sources.some((source) => ["queued", "running"].includes(source.status) ||
    (source.status === "ready" || source.status === "partial") && ["queued", "running"].includes(source.graph_status));
  useEffect(() => {
    if (!active) return;
    const timer = setInterval(() => { void refresh().catch(() => undefined); }, 1600);
    return () => clearInterval(timer);
  }, [active]);

  useRun(jobId, ({ type, data }) => {
    const progress = progressText(type, data);
    if (progress) setNotice(progress);
    if (type === "running" || type === "succeeded" || type === "failed" || type === "cancelled") {
      setRuns((items) => items.map((run) => run.id === jobId ? { ...run, status: type,
        summary: type === "succeeded" ? String(data.summary ?? "") : run.summary,
        error: type === "failed" ? String(data.error ?? "任务失败") : null } : run));
    }
    if (type === "succeeded") {
      setChange(String(data.changeId ?? ""));
      setNotice(String(data.summary ?? "变更已生成"));
      setJob("");
    }
    if (type === "failed" || type === "cancelled") {
      setError(String(data.error ?? "任务已取消"));
      setNotice("");
      setJob("");
    }
  });

  async function upload(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const form = event.currentTarget;
    setSourceError("");
    setUploading(true);
    try {
      await requestJSON("/api/admin/sources", { method: "POST", body: new FormData(form) });
      form.reset();
      await refresh();
    } catch (error) {
      setSourceError(error instanceof Error ? error.message : "导入失败");
    } finally {
      setUploading(false);
    }
  }

  async function manageSource(source: Source, method: "PATCH" | "POST" | "DELETE", extra?: unknown) {
    try {
      if (method === "DELETE" && !window.confirm("撤下这份资料？相关引用也将停止访问。")) return;
      setManageError("");
      await postJSON("/api/admin/sources/" + source.id, extra ?? {}, method);
      await refresh();
    } catch (error) {
      setManageError(error instanceof Error ? error.message : "操作失败");
    }
  }

  async function cancel() {
    try {
      await requestJSON("/api/runs/" + jobId, { method: "DELETE" });
    } catch (error) {
      setError(error instanceof Error ? error.message : "取消失败");
    }
  }

  async function command(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const form = event.currentTarget;
    const data = new FormData(form);
    setError("");
    setChange("");
    setSubmitting(true);
    try {
      const files = data.getAll("attachments").filter((entry): entry is File => entry instanceof File && entry.size > 0);
      const selected = data.getAll("sourceIds").filter((entry): entry is string => typeof entry === "string");
      if (files.length + selected.length > 30) throw new Error("单次指令最多选择 30 份资料");
      for (const file of files) {
        setNotice("处理附件 " + file.name);
        const result = await importAttachment(file);
        await refresh();
        await waitForSource(result.jobId);
        selected.push(result.id);
      }
      const commandText = String(data.get("instruction")).trim();
      const job = await postJSON<{ jobId: string }>("/api/admin/commands", {
        instruction: commandText,
        sourceIds: selected.length ? [...new Set(selected)] : undefined,
      }, "POST", { "Idempotency-Key": crypto.randomUUID() });
      setNotice("等待 Agent 执行");
      const run: CommandRun = { id: job.jobId, instruction: commandText, status: "queued", error: null,
        summary: null, publishedId: null, created: Date.now() };
      setRuns((items) => [run, ...items].slice(0, 25));
      setJob(job.jobId);
      setInstruction("");
      form.reset();
    } catch (error) {
      setNotice("");
      setError(error instanceof Error ? error.message : "提交指令失败");
    } finally {
      setSubmitting(false);
    }
  }

  return <div className="workspace-grid">
    <section className="panel maintenance" id="maintain">
      <h2>维护 Wiki</h2>
      <p className="muted">用指令生成正文或呈现变更，预览确认后发布。</p>
      {!modelReady && <p className="error">请在本机配置 OpenRouter 密钥，以启用 Agent。</p>}
      <form className="stack" onSubmit={command}>
        <label>给 Agent 的指令<textarea name="instruction" rows={6} value={instruction} onChange={(event) => setInstruction(event.target.value)}
          placeholder="根据所附资料补充使用指南，并在首页添加入口" required maxLength={12000} /></label>
        <label>随指令上传附件<input type="file" name="attachments" multiple /></label>
        {usable.length > 0 && <details>
          <summary>限定现有资料</summary>
          <div className="source-selection">{usable.map((item) =>
            <label className="row" key={item.id}><input type="checkbox" name="sourceIds" value={item.id} />{item.title}</label>)}</div>
        </details>}
        <div className="row"><button disabled={working || !modelReady || !instruction.trim()}>{submitting ? "正在提交…" : "生成变更"}</button>
          {jobId && <button type="button" className="secondary" onClick={() => void cancel()}>取消任务</button>}</div>
      </form>
      {(notice || jobId) && <p className="run-status" role="status">{notice || "正在恢复任务进度"}</p>}
      {error && <p className="error" role="alert">{error}</p>}
      {change && <Link className="button secondary" href={"/admin/changes/" + change}>打开变更预览</Link>}
    </section>
    <section className="panel import-panel" id="import">
      <h2>导入资料</h2>
      <form className="stack" onSubmit={upload}>
        <fieldset className="mode-select"><legend>资料来源</legend>
          {(Object.keys(importModes) as (keyof typeof importModes)[]).map((mode) => <label key={mode}>
            <input type="radio" name="importMode" checked={importMode === mode} onChange={() => setImportMode(mode)} />{importModes[mode]}
          </label>)}
        </fieldset>
        {importMode === "file" && <label>选择文件 <span className="muted">单个文件最多 40 MB</span><input type="file" name="file" required /></label>}
        {importMode === "text" && <label>粘贴资料<textarea name="text" rows={4} maxLength={2_000_000} required /></label>}
        {importMode === "url" && <label>网页地址<input type="url" name="url" maxLength={4096} required placeholder="https://" /></label>}
        <label>标题（可选）<input name="title" maxLength={200} /></label>
        {sources.length > 0 && <label>导入到<select name="sourceId"><option value="">新资料</option>
          {sources.map((item) => <option value={item.id} key={item.id}>{item.title}（新版本）</option>)}
        </select></label>}
        <div className="form-columns"><label>可见性<select name="visibility"><option value="owner">仅所有者</option><option value="public">可公开</option></select></label>
          {importMode !== "text" && <label>解析方式<select key={importMode} name="engine"><option value="builtin">{importMode === "url" ? "静态网页" : "内置"}</option>
            {importMode === "file" ? <><option value="markitdown">PDF · MarkItDown</option><option value="layout">PDF · 增强版面</option></> :
              <option value="web-rendered">渲染后导入</option>}</select></label>}</div>
        <div><button disabled={uploading}>{uploading ? "正在导入…" : "导入资料"}</button></div>
      </form>
      {sourceError && <p className="error" role="alert">{sourceError}</p>}
    </section>
    <section className="panel library" id="sources">
      <h2>资料</h2>
      {manageError && <p className="error" role="alert">{manageError}</p>}
      {sources.length === 0 && <p className="muted">当前没有资料。</p>}
      {sources.map((source) => <article className="source" key={source.id}>
        <div className="row"><strong className="source-title">{source.title}</strong><span className="tag">{statusText[source.status] || source.status}</span>
          <span className="tag">{source.visibility === "owner" ? "仅所有者" : "可公开"}</span>
          {(source.status === "ready" || source.status === "partial") && <span className="tag">图谱 {statusText[source.graph_status] || source.graph_status}</span>}</div>
        {source.detail && <p className="muted">{source.detail}</p>}
        {source.active_revision && source.active_revision !== source.pending_revision && <p className="muted">检索仍使用先前版本。</p>}
        <div className="row">
          {Boolean(source.original_available) && <Link href={"/api/attachments/" + source.pending_revision}>原文件</Link>}
          {source.active_revision && source.active_revision !== source.pending_revision && <Link
            href={"/api/attachments/" + source.active_revision}>检索版本原文件</Link>}
          <button className="secondary" onClick={() => void manageSource(source, "PATCH",
            { visibility: source.visibility === "owner" ? "public" : "owner" })}>{source.visibility === "owner" ? "设为可公开" : "设为私有"}</button>
          <button className="secondary" onClick={() => void manageSource(source, "POST")}>重新解析</button>
          <button className="secondary" onClick={() => void manageSource(source, "DELETE")}>撤下</button>
        </div>
      </article>)}
    </section>
    <section className="panel activity" id="activity">
      <h2>维护记录</h2>
      {!runs.length && <p className="muted">当前没有维护任务。</p>}
      {runs.length > 0 && <ul className="activity-list">{runs.map((run) => <li key={run.id}>
        <div className="row"><span className="tag">{run.status === "succeeded"
          ? run.publishedId ? "已发布" : "待确认" : statusText[run.status]}</span>
          <time dateTime={new Date(run.created).toISOString()}>{timeFormat.format(run.created)}</time></div>
        {run.status === "succeeded" ? <Link href={"/admin/changes/" + run.id}>{run.summary || run.instruction}</Link> :
          <p className="activity-instruction">{run.instruction}</p>}
        {run.error && <p className="error">{run.error}</p>}
        {!endState(run.status) && run.id !== jobId && <button type="button" className="secondary" disabled={submitting}
          onClick={() => { setJob(run.id); setNotice(""); setError(""); setChange(""); }}>查看进度</button>}
      </li>)}</ul>}
      {versions}
    </section>
  </div>;
}
