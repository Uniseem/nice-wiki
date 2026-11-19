"use client";

import Link from "next/link";
import { useEffect, useState, type FormEvent } from "react";
import { endState, postJSON, requestJSON, type RunState } from "./api";
import { useRun } from "./run-progress";

type Source = { id: string; title: string; visibility: "owner" | "public"; status: string; detail: string | null;
  filename: string; active_revision: string | null; pending_revision: string; graph_status: string; job_id: string };
type ImportResult = { id: string; revisionId: string; jobId: string };

const statusText: Record<string, string> = { queued: "等待处理", running: "正在处理", ready: "可用", partial: "部分可用",
  unsupported: "未提取正文", locked: "需解锁", failed: "失败", cancelled: "已取消", unavailable: "暂不可用" };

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

export function AdminWorkspace({ initialSources, modelReady }: { initialSources: Source[]; modelReady: boolean }) {
  const [sources, setSources] = useState(initialSources);
  const [notice, setNotice] = useState("");
  const [error, setError] = useState("");
  const [working, setWorking] = useState(false);
  const [submitting, setSubmitting] = useState(false);
  const [uploading, setUploading] = useState(false);
  const [jobId, setJob] = useState("");
  const [change, setChange] = useState("");

  async function refresh() {
    const result = await requestJSON<{ sources: Source[] }>("/api/admin/sources");
    setSources(result.sources);
  }

  const active = sources.some((source) => ["queued", "running"].includes(source.status) ||
    (source.status === "ready" || source.status === "partial") && ["queued", "running"].includes(source.graph_status));
  useEffect(() => {
    if (!active) return;
    const timer = setInterval(() => { void refresh().catch(() => undefined); }, 1600);
    return () => clearInterval(timer);
  }, [active]);

  useRun(jobId, ({ type, data }) => {
    if (type === "progress") setNotice(String(data.text ?? ""));
    if (type === "succeeded") {
      setChange(String(data.changeId ?? ""));
      setNotice(String(data.summary ?? "变更已生成"));
      setWorking(false);
      setJob("");
    }
    if (type === "failed" || type === "cancelled") {
      setError(String(data.error ?? "任务已取消"));
      setNotice("");
      setWorking(false);
      setJob("");
    }
  });

  async function upload(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const form = event.currentTarget;
    setError("");
    setUploading(true);
    try {
      await requestJSON("/api/admin/sources", { method: "POST", body: new FormData(form) });
      form.reset();
      await refresh();
    } catch (error) {
      setError(error instanceof Error ? error.message : "导入失败");
    } finally {
      setUploading(false);
    }
  }

  async function manageSource(source: Source, method: "PATCH" | "POST" | "DELETE", extra?: unknown) {
    try {
      if (method === "DELETE" && !window.confirm("撤下这份资料？相关引用也将停止访问。")) return;
      await postJSON("/api/admin/sources/" + source.id, extra ?? {}, method);
      await refresh();
    } catch (error) {
      setError(error instanceof Error ? error.message : "操作失败");
    }
  }

  async function command(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const form = event.currentTarget;
    const data = new FormData(form);
    setError("");
    setChange("");
    setWorking(true);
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
      const job = await postJSON<{ jobId: string }>("/api/admin/commands", {
        instruction: String(data.get("instruction")),
        sourceIds: selected.length ? [...new Set(selected)] : undefined,
      }, "POST", { "Idempotency-Key": crypto.randomUUID() });
      setNotice("等待 Agent 执行");
      setJob(job.jobId);
      form.reset();
    } catch (error) {
      setWorking(false);
      setNotice("");
      setError(error instanceof Error ? error.message : "提交指令失败");
    } finally {
      setSubmitting(false);
    }
  }

  return <>
    {!modelReady && <p className="error">尚未配置模型凭据。请在本地配置 OpenRouter 密钥。</p>}
    {error && <p className="error" role="alert">{error}</p>}
    <section className="panel">
      <h2>维护 Wiki</h2>
      <form className="stack" onSubmit={command}>
        <label>给 Agent 的指令<textarea name="instruction" rows={4}
          placeholder="根据所附资料补充使用指南，并在首页添加入口" required maxLength={12000} /></label>
        <label>随指令上传附件<input type="file" name="attachments" multiple /></label>
        {sources.some((item) => item.active_revision === item.pending_revision) && <details>
          <summary>限定现有资料</summary>
          <div className="row">{sources.filter((item) => item.active_revision === item.pending_revision).map((item) =>
            <label className="row" key={item.id}><input type="checkbox" name="sourceIds" value={item.id} />{item.title}</label>)}</div>
        </details>}
        <div className="row"><button disabled={working || !modelReady}>生成变更</button>
          {working && jobId && !submitting && <button type="button" className="secondary"
            onClick={() => void requestJSON("/api/runs/" + jobId, { method: "DELETE" })}>取消</button>}</div>
      </form>
      {notice && <p role="status">{notice}</p>}
      {change && <Link href={"/admin/changes/" + change}>打开变更预览</Link>}
    </section>
    <section className="panel">
      <h2>导入资料</h2>
      <form className="stack" onSubmit={upload}>
        <label>标题（可选）<input name="title" maxLength={200} /></label>
        <label>文件<input type="file" name="file" /></label>
        <label>或粘贴资料<textarea name="text" rows={3} /></label>
        <label>或输入网页地址<input type="url" name="url" /></label>
        {sources.length > 0 && <label>导入到<select name="sourceId"><option value="">新资料</option>
          {sources.map((item) => <option value={item.id} key={item.id}>{item.title}（新版本）</option>)}
        </select></label>}
        <div className="row"><label>可见性<select name="visibility"><option value="owner">仅所有者</option><option value="public">可公开</option></select></label>
          <label>PDF 解析器<select name="engine"><option value="builtin">内置</option><option value="markitdown">MarkItDown</option><option value="layout">增强版面</option></select></label></div>
        <button disabled={uploading}>{uploading ? "正在导入…" : "导入"}</button>
      </form>
    </section>
    <section className="panel">
      <h2>资料</h2>
      {sources.length === 0 && <p className="muted">当前没有资料。</p>}
      {sources.map((source) => <article className="source" key={source.id}>
        <div className="row"><strong>{source.title}</strong><span>{statusText[source.status] || source.status}</span>
          {(source.status === "ready" || source.status === "partial") && <span>图谱 {statusText[source.graph_status] || source.graph_status}</span>}</div>
        {source.detail && <p className="muted">{source.detail}</p>}
        <div className="row">
          <Link href={"/api/attachments/" + (source.active_revision || source.pending_revision)}>原文件</Link>
          <button className="secondary" onClick={() => void manageSource(source, "PATCH",
            { visibility: source.visibility === "owner" ? "public" : "owner" })}>{source.visibility === "owner" ? "设为可公开" : "设为私有"}</button>
          <button className="secondary" onClick={() => void manageSource(source, "POST")}>重新解析</button>
          <button className="secondary" onClick={() => void manageSource(source, "DELETE")}>撤下</button>
        </div>
      </article>)}
    </section>
  </>;
}
