import { cookies } from "next/headers";
import Link from "next/link";
import { SignIn, SignOut } from "@/components/sign-in";
import { AdminWorkspace } from "@/components/admin-workspace";
import { hasSession, isInitialized, sessionCookie, setupTokenRequired } from "@/server/auth";
import { modelKey } from "@/server/config";
import { commandRuns } from "@/server/jobs";
import { listSources } from "@/server/knowledge/sources";
import { recentVersions } from "@/server/wiki/site";

export const dynamic = "force-dynamic";

export default async function Admin() {
  const jar = await cookies();
  if (!hasSession(jar.get(sessionCookie)?.value)) {
    return <SignIn setup={!isInitialized()} tokenRequired={setupTokenRequired()} />;
  }
  return <>
    <header className="workspace-header">
      <div className="section-heading"><h1>管理后台</h1><div className="row">
        <Link className="button secondary" href="/">查看已发布站点</Link><SignOut />
      </div></div>
      <nav className="workspace-nav" aria-label="后台导航"><a href="#maintain">维护 Wiki</a><a href="#import">导入资料</a>
        <a href="#sources">资料</a><a href="#activity">维护记录</a></nav>
    </header>
    <AdminWorkspace initialSources={listSources()} recentRuns={commandRuns()} modelReady={Boolean(modelKey())}
      versions={<details className="version-history"><summary>站点版本</summary><ul>{recentVersions().map((item) =>
        <li key={String(item.id)}><code>{String(item.id)}</code> · {item.created
          ? new Date(Number(item.created)).toLocaleString("zh-CN", { timeZone: "Asia/Shanghai" }) : "初始站点"}</li>)}</ul></details>} />
  </>;
}
