import { cookies } from "next/headers";
import Link from "next/link";
import { SignIn, SignOut } from "@/components/sign-in";
import { AdminWorkspace } from "@/components/admin-workspace";
import { hasSession, isInitialized, sessionCookie, setupTokenRequired } from "@/server/auth";
import { modelKey } from "@/server/config";
import { listSources } from "@/server/knowledge/sources";
import { drafts, recentVersions } from "@/server/wiki/site";

export const dynamic = "force-dynamic";

export default async function Admin() {
  const jar = await cookies();
  if (!hasSession(jar.get(sessionCookie)?.value)) {
    return <SignIn setup={!isInitialized()} tokenRequired={setupTokenRequired()} />;
  }
  return <>
    <section className="panel row"><h1>管理后台</h1><Link href="/">查看已发布站点</Link><SignOut /></section>
    <AdminWorkspace initialSources={listSources() as unknown as React.ComponentProps<typeof AdminWorkspace>["initialSources"]}
      modelReady={Boolean(modelKey())} />
    <section className="panel">
      <h2>变更记录</h2>
      {!drafts().length && <p className="muted">当前没有变更。</p>}
      <ul>{drafts().map((item) => <li key={String(item.id)}>
        <Link href={"/admin/changes/" + item.id}>{String(item.summary)}</Link>
        {" · "}{item.published_id ? "已发布" : "待确认"}
      </li>)}</ul>
      <details><summary>站点版本</summary><ul>{recentVersions().map((item) =>
        <li key={String(item.id)}><code>{String(item.id)}</code> · {item.created
          ? new Date(Number(item.created)).toLocaleString("zh-CN", { timeZone: "Asia/Shanghai" }) : "初始站点"}</li>)}</ul></details>
    </section>
  </>;
}
