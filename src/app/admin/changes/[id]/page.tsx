import Link from "next/link";
import { notFound, redirect } from "next/navigation";
import { Publish } from "@/components/publish";
import { WikiPageView, WikiView } from "@/components/wiki/view";
import { viewerIsOwner } from "@/server/viewer";
import { applyChange, getDraft, loadSite, publishedVersion } from "@/server/wiki/site";

export const dynamic = "force-dynamic";

export default async function Preview({ params }: { params: Promise<{ id: string }> }) {
  if (!await viewerIsOwner()) redirect("/admin");
  const { id } = await params;
  let draft;
  try {
    draft = getDraft(id);
  } catch {
    notFound();
  }
  const base = loadSite(draft.base_id);
  const preview = applyChange(base, draft.change, draft.job_id);
  const changed = preview.pages.filter((page) => base.pages.find((entry) => entry.id === page.id)?.revisionId !== page.revisionId);
  return <>
    <section className="panel"><Link href="/admin">返回后台</Link><h1>{draft.change.summary}</h1>
      <p>基线 <code>{draft.base_id}</code></p>
      {draft.published_id ? <p>已发布 · <Link href="/">查看站点</Link></p> :
        <Publish id={id} hash={draft.preview_hash} stale={draft.base_id !== publishedVersion()} />}
      <details><summary>结构化变更</summary><pre>{JSON.stringify(draft.change.ops, null, 2)}</pre></details>
    </section>
    <section className="panel"><h2>首页与导航预览</h2><WikiView site={preview} /></section>
    {changed.map((page) => <section className="panel" key={page.id}>
      <h2>页面预览</h2><WikiPageView site={preview} page={page} />
      {base.pages.some((entry) => entry.id === page.id) && <details>
        <summary>对照正文</summary>
        <div className="cards"><div><strong>发布前</strong><pre>{base.pages.find((entry) => entry.id === page.id)?.body}</pre></div>
          <div><strong>发布后</strong><pre>{page.body}</pre></div></div>
      </details>}
    </section>)}
  </>;
}
