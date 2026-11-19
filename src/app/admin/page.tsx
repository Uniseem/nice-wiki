import { cookies } from "next/headers";
import Link from "next/link";
import { SignIn, SignOut } from "@/components/sign-in";
import { AdminWorkspace } from "@/components/admin-workspace";
import { LanguageSettings } from "@/components/language-settings";
import { hasSession, isInitialized, sessionCookie, setupTokenRequired } from "@/server/auth";
import { modelKey } from "@/server/config";
import { commandRuns } from "@/server/jobs";
import { listSources } from "@/server/knowledge/sources";
import { readableSiteTitle, recentVersions } from "@/server/wiki/site";
import { enabledLanguages, translationStatus } from "@/server/wiki/translation-store";

export const dynamic = "force-dynamic";

export default async function Admin() {
  const jar = await cookies();
  if (!hasSession(jar.get(sessionCookie)?.value)) {
    return <div className="auth-screen">
      <Link className="brand" href="/"><img src="/icon.svg" alt="" width={40} height={40} /><span>nice-wiki</span></Link>
      <SignIn setup={!isInitialized()} tokenRequired={setupTokenRequired()} />
    </div>;
  }
  return <div className="admin-frame">
    <aside className="workspace-sidebar">
      <Link className="brand" href="/admin"><img src="/icon.svg" alt="" width={32} height={32} />
        <span>{readableSiteTitle(true)}<small>后台管理</small></span>
      </Link>
      <nav className="workspace-nav" aria-label="后台导航"><a href="#maintain">维护 Wiki</a><a href="#import">导入资料</a>
        <a href="#sources">资料</a><a href="#activity">维护记录</a><a href="#languages">文档语言</a></nav>
      <div className="workspace-account"><SignOut /></div>
    </aside>
    <div className="workspace-main">
      <header className="workspace-header"><h1>管理后台</h1><Link className="button secondary" href="/wiki">查看已发布站点</Link></header>
      <div className="workspace-body">
        <AdminWorkspace initialSources={listSources()} recentRuns={commandRuns()} modelReady={Boolean(modelKey())}
          versions={<details className="version-history"><summary>站点版本</summary><ul>{recentVersions().map((item) =>
            <li key={String(item.id)}><code>{String(item.id)}</code> · {item.created
              ? new Date(Number(item.created)).toLocaleString("zh-CN", { timeZone: "Asia/Shanghai" }) : "初始站点"}</li>)}</ul></details>} />
        <LanguageSettings initial={{ languages: enabledLanguages().slice(1), status: translationStatus() }} />
      </div>
    </div>
  </div>;
}
