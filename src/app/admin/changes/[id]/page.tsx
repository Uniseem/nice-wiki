import Link from "next/link";
import { notFound, redirect } from "next/navigation";
import { Publish } from "@/components/publish";
import { WikiPageView, WikiView } from "@/components/wiki/view";
import { viewerIsOwner } from "@/server/viewer";
import { applyDraft, findPage, getDraft, loadSite, publishedVersion } from "@/server/wiki/site";

export const dynamic = "force-dynamic";

export default async function Preview({ params, searchParams }: {
  params: Promise<{ id: string }>; searchParams: Promise<{ page?: string | string[] }>;
}) {
  if (!await viewerIsOwner()) redirect("/admin");
  const { id } = await params;
  let draft;
  try {
    draft = getDraft(id);
  } catch {
    notFound();
  }
  const base = loadSite(draft.base_id);
  const preview = applyDraft(base, draft.change, draft.job_id);
  const changed = preview.pages.filter((page) => base.pages.find((entry) => entry.id === page.id)?.revisionId !== page.revisionId);
  const archived = base.pages.filter((page) => !findPage(preview, page.id));
  const target = (await searchParams).page;
  const selected = typeof target === "string" ? findPage(preview, target) : undefined;
  const path = "/admin/changes/" + id;
  const wikiLink = (slug: string) => path + "?page=" + encodeURIComponent(slug) + "#preview";
  return <>
    <section className="panel preview-header"><Link href="/admin">返回后台</Link><h1>{draft.change.summary}</h1>
      <p className="muted">基线 <code>{draft.base_id}</code></p>
      {draft.published_id ? <p>已发布 · <Link href="/wiki">查看站点</Link></p> :
        <Publish id={id} hash={draft.preview_hash} stale={draft.base_id !== publishedVersion()} />}
      <details><summary>结构化变更</summary><pre>{JSON.stringify(draft.change.ops, null, 2)}</pre></details>
    </section>
    <section className="panel preview-panel" id="preview"><div className="section-heading">
      <h2>{selected ? "页面预览" : "首页与导航预览"}</h2>
      {selected && <Link href={path + "#preview"}>返回预览首页</Link>}
    </div><WikiView site={preview} page={selected} wikiLink={wikiLink} homeLink={path + "#preview"} /></section>
    {archived.length > 0 && <section className="panel"><h2>归档页面</h2><ul>{archived.map((page) => <li key={page.id}>{page.title}</li>)}</ul></section>}
    {changed.map((page) => {
      const previous = findPage(base, page.id);
      if (page.id === selected?.id && !previous) return null;
      return <section className="panel" key={page.id}>
      <h2>页面变更</h2>{page.id === selected?.id ? <p>{page.title}</p> : <WikiPageView site={preview} page={page} wikiLink={wikiLink} />}
      {previous && <details>
        <summary>对照正文</summary>
        <div className="cards"><div><strong>发布前</strong><pre>{previous.body}</pre></div>
          <div><strong>发布后</strong><pre>{page.body}</pre></div></div>
      </details>}
    </section>;
    })}
  </>;
}
