"use client";

import { useEffect, useState, type FormEvent } from "react";
import { languageName, languageOptions, type Language } from "@/lib/languages";
import { postJSON, requestJSON } from "./api";

type Settings = { languages: Language[]; status: { locale: Language; ready: number; total: number; waiting: number; failed: number; error: string }[] };

export function LanguageSettings({ initial }: { initial: Settings }) {
  const [settings, setSettings] = useState(initial);
  const [working, setWorking] = useState(false);
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");
  const pending = settings.status.some((item) => item.waiting);
  useEffect(() => {
    if (!pending) return;
    const tick = setInterval(() => {
      void requestJSON<Settings>("/api/admin/languages").then(setSettings).catch(() => undefined);
    }, 4000);
    return () => clearInterval(tick);
  }, [pending]);

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const submitter = (event.nativeEvent as SubmitEvent).submitter;
    const languages = new FormData(event.currentTarget).getAll("languages");
    setWorking(true);
    setError("");
    setNotice("");
    try {
      setSettings(await postJSON<Settings>("/api/admin/languages", { languages, retry: submitter?.getAttribute("name") === "retry" }));
      setNotice("语言设置已保存");
    } catch (error) {
      setError(error instanceof Error ? error.message : "语言设置保存失败");
    } finally {
      setWorking(false);
    }
  }

  return <section id="languages" className="panel language-panel">
    <h2>文档语言</h2>
    <p className="muted">选择目标语言后，Agent 会翻译已发布文档及以后发布的更新。新译文就绪前继续显示原文。</p>
    <form className="stack" onSubmit={submit}>
      <fieldset className="language-options">
        <legend>自动翻译到</legend>
        {languageOptions.map((locale) => <label className="row" key={locale}>
          <input type="checkbox" name="languages" value={locale} defaultChecked={initial.languages.includes(locale)} />
          {languageName(locale, "zh-Hans")}
        </label>)}
      </fieldset>
      <div className="row"><button disabled={working}>保存语言</button>
        {settings.status.some((entry) => entry.failed) && <button name="retry" className="secondary" disabled={working}>重试失败任务</button>}</div>
    </form>
    {error && <p role="alert" className="error">{error}</p>}
    {notice && <p role="status">{notice}</p>}
    <ul className="translation-status">{settings.status.map((item) => <li key={item.locale}>
      <strong>{languageName(item.locale, "zh-Hans")}</strong> {item.ready}/{item.total} 已完成
      {item.waiting ? " · " + item.waiting + " 待处理" : ""}
      {item.failed ? <span className="error"> · {item.failed} 失败{item.error && " · " + item.error}</span> : null}
    </li>)}</ul>
  </section>;
}
