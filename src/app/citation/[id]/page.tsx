import Link from "next/link";
import { notFound } from "next/navigation";
import { MarkdownView, WikiPageView } from "@/components/wiki/view";
import { readCitation } from "@/server/request-scope";
import { viewerIsOwner } from "@/server/viewer";
import { readableSite } from "@/server/wiki/site";
import type { Locator } from "@/server/knowledge/chunks";

export const dynamic = "force-dynamic";

function describe(locator: Locator) {
  return [locator.member, locator.page ? "第 " + locator.page + " 页" : "",
    locator.slide ? "第 " + locator.slide + " 张幻灯片" : "", locator.block ? "段落 " + locator.block : "",
    locator.sheet ? String(locator.sheet) + (locator.row_start ? " · 第 " + locator.row_start +
      (locator.row_end && locator.row_end !== locator.row_start ? "–" + locator.row_end : "") + " 行" : "") : "",
    locator.start_ms !== undefined ? (Number(locator.start_ms) / 1000) + " 秒起" : "",
  ].filter(Boolean).join(" · ");
}

export default async function CitationPage({ params }: { params: Promise<{ id: string }> }) {
  const owner = await viewerIsOwner();
  const { id } = await params;
  let citation;
  try {
    citation = readCitation(id, owner);
  } catch {
    notFound();
  }
  if (citation.type === "wiki") return <WikiPageView page={citation.page} site={readableSite(owner, citation.versionId)} />;
  const evidence = citation.evidence;
  const positions = new Map(evidence.locators.map((locator) => [describe(locator), locator]).filter(([text]) => Boolean(text)) as [string, Locator][]);
  const attachment = "/api/attachments/" + evidence.revisionId;
  return <article className="panel">
    <h1>{evidence.title}</h1>
    {evidence.heading && <h2>{evidence.heading}</h2>}
    {!!positions.size && <ul>{[...positions].map(([position, locator]) => <li key={position}>
      {locator.page && !locator.member ? <Link href={attachment + "#page=" + locator.page}>{position}</Link> : position}</li>)}</ul>}
    {!positions.size && <p className="muted">解析正文第 {evidence.start + 1}–{evidence.end} 个字符</p>}
    <Link href={attachment}>打开原文件</Link>
    <MarkdownView text={evidence.body} />
  </article>;
}
