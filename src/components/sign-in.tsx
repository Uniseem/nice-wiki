"use client";

import { useState, type FormEvent } from "react";
import { useRouter } from "next/navigation";

export function SignIn({ setup, tokenRequired }: { setup: boolean; tokenRequired: boolean }) {
  const router = useRouter();
  const [error, setError] = useState("");
  const [pending, setPending] = useState(false);

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    setError("");
    setPending(true);
    try {
      const fields = Object.fromEntries(new FormData(event.currentTarget));
      const result = await fetch(setup ? "/api/setup" : "/api/session", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(fields),
      });
      if (!result.ok) throw new Error((await result.json()).error);
      router.refresh();
    } catch (error) {
      setError(error instanceof Error ? error.message : "请求失败");
    } finally {
      setPending(false);
    }
  }

  return (
    <section className="panel narrow">
      <h1>{setup ? "设置后台密码" : "登录后台"}</h1>
      <form className="stack" onSubmit={submit}>
        {setup && tokenRequired && <label>安装凭证<input name="token" type="password" required /></label>}
        <label>密码<input name="password" type="password" minLength={setup ? 8 : undefined} maxLength={256}
          autoComplete={setup ? "new-password" : "current-password"} required /></label>
        {error && <p className="error" role="alert">{error}</p>}
        <button disabled={pending}>{pending ? "处理中…" : setup ? "初始化" : "登录"}</button>
      </form>
    </section>
  );
}

export function SignOut() {
  const router = useRouter();
  return <button type="button" className="secondary" onClick={async () => {
    if ((await fetch("/api/session", { method: "DELETE" })).ok) router.refresh();
  }}>退出登录</button>;
}
