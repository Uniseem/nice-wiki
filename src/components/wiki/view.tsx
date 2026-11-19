import Link from "next/link";
import { languageURL, type Language } from "@/lib/languages";
import type { ComponentProps, CSSProperties } from "react";
import Markdown, { defaultUrlTransform } from "react-markdown";
import remarkGfm from "remark-gfm";
import type { Block, Snapshot, WikiPage } from "@/server/wiki/schema";
import { ReadingOutline } from "./reading-outline";

type WikiLink = (slug: string) => string;
const pageLink: WikiLink = (slug) => "/wiki/" + encodeURIComponent(slug);

type MarkdownOptions = Pick<ComponentProps<typeof Markdown>, "components" | "remarkPlugins">;

export function MarkdownView({ text, wikiLink, article, locale, options }: {
  text: string; wikiLink?: WikiLink; article?: boolean; locale?: Language; options?: MarkdownOptions;
}) {
  return <div className="markdown"><Markdown remarkPlugins={[remarkGfm, ...(options?.remarkPlugins ?? [])]} skipHtml
    urlTransform={(url, key) => {
      if (key === "src") return url.startsWith("/api/attachments/") ? url : "";
      const target = wikiLink && key === "href" && /^\/wiki\/([^#?]+)(?:[?#].*)?$/.exec(url);
      if (target) {
        try { return wikiLink(decodeURIComponent(target[1])); } catch { return ""; }
      }
      if (locale && key === "href" && /^\/(?:wiki|ask|citation)(?:[/?#]|$)/.test(url)) return languageURL(url, locale);
      return defaultUrlTransform(url);
    }}
    components={{ h1: article ? ({ children }) => <h2>{children}</h2> : undefined,
      img: ({ alt, src }) => src ? <img src={src} alt={alt || ""} loading="lazy" /> : alt || null, ...options?.components }}>{text}</Markdown></div>;
}

function Blocks({ blocks, pages, wikiLink, locale }: { blocks: Block[]; pages: WikiPage[]; wikiLink?: WikiLink; locale?: Language }) {
  return <>{blocks.map((block, index) => {
    switch (block.kind) {
      case "markdown":
        return <MarkdownView text={block.text} key={index} wikiLink={wikiLink} locale={locale} article />;
      case "callout":
        return <aside className="callout" key={index}>{block.title && <strong>{block.title}</strong>}
          <MarkdownView text={block.text} wikiLink={wikiLink} locale={locale} article /></aside>;
      case "steps":
        return <section key={index}>{block.title && <h2>{block.title}</h2>}
          <ol className="steps">{block.items.map((text, item) => <li key={item}>{text}</li>)}</ol></section>;
      case "cards":
        return <section key={index}>{block.title && <h2>{block.title}</h2>}
          <div className="cards">{block.items.flatMap((item) => {
            const page = pages.find((page) => page.id === item.page || page.slug === item.page);
            return page ? [<article className="panel" key={page.id + item.label}>
              <Link href={wikiLink ? wikiLink(page.slug) : locale ? languageURL(pageLink(page.slug), locale) : pageLink(page.slug)}>{item.label}</Link>{item.description && <p>{item.description}</p>}
            </article>] : [];
          })}</div></section>;
      case "table":
        return <section className="table-wrap" key={index}>{block.title && <h2>{block.title}</h2>}
          <table><thead><tr>{block.columns.map((value, column) => <th key={column}>{value}</th>)}</tr></thead>
            <tbody>{block.rows.map((row, rowIndex) => <tr key={rowIndex}>
              {row.map((value, column) => <td key={column}>{value}</td>)}
            </tr>)}</tbody></table></section>;
    }
  })}</>;
}

export function WikiPageView({ site, page, wikiLink, id, locale }: { site: Snapshot; page: WikiPage; wikiLink?: WikiLink; id?: string; locale?: Language }) {
  return <article className="wiki-article" id={id}>
    <h1>{page.title}</h1>
    {page.body && <MarkdownView text={page.body} wikiLink={wikiLink} locale={locale} article />}
    <Blocks blocks={page.layout} pages={site.pages} wikiLink={wikiLink} locale={locale} />
    {page.citations.length > 0 && <section className="wiki-references"><h2>资料依据</h2><ul>
      {page.citations.map((id, index) => <li key={id}><Link href={locale ? languageURL("/citation/" + id, locale) : "/citation/" + id}>原文 {index + 1}</Link></li>)}
    </ul></section>}
  </article>;
}

export function WikiView({ site, page, wikiLink, homeLink = "/wiki", locale, translationPending, canonicalHeadings }: {
  site: Snapshot; page?: WikiPage; wikiLink?: WikiLink; homeLink?: string; locale?: Language; translationPending?: "pending" | "failed";
  canonicalHeadings?: string[];
}) {
  const width = { narrow: "38rem", standard: "50rem", wide: "66rem" }[site.config.theme.width];
  const activeId = page?.id;
  const linkTo = wikiLink ?? ((slug: string) => locale ? languageURL(pageLink(slug), locale) : pageLink(slug));
  const nav = site.config.navigation.flatMap((item, index) => {
    const page = site.pages.find((page) => page.id === item.page);
    return page ? [<li key={page.id + index}><Link href={linkTo(page.slug)} aria-current={page.id === activeId ? "page" : undefined}>{item.label}</Link>
      {Boolean(item.children?.length) && <ul>{item.children!.flatMap((child) => {
        const childPage = site.pages.find((page) => page.id === child.page);
        return childPage ? [<li key={childPage.id}><Link href={linkTo(childPage.slug)}
          aria-current={childPage.id === activeId ? "page" : undefined}>{child.label}</Link></li>] : [];
      })}</ul>}</li>] : [];
  });
  const items = nav.length ? nav : site.pages.map((item) => <li key={item.id}>
    <Link href={linkTo(item.slug)} aria-current={item.id === activeId ? "page" : undefined}>{item.title}</Link>
  </li>);
  const revision = page?.revisionId ?? page?.id;
  return <div className={"wiki wiki-" + site.config.theme.density + (items.length ? " has-navigation" : "")}
    style={{ "--accent": site.config.theme.accent, "--wiki-width": width } as CSSProperties}>
    {items.length > 0 && <aside className="wiki-nav"><details open>
      <summary>文档目录</summary>
      <nav aria-label="站点导航"><Link href={locale ? languageURL(homeLink, locale) : homeLink} aria-current={page ? undefined : "page"}>Wiki 首页</Link><ul>{items}</ul></nav>
    </details></aside>}
    {page && <ReadingOutline key={revision} articleId="wiki-document" canonical={canonicalHeadings} />}
    <div className="wiki-content" lang={translationPending ? "zh-Hans" : locale}>
    {translationPending && <p className="translation-pending" role="status">{translationPending === "failed" ?
      "译文暂不可用，当前显示原文。 · Translation unavailable" : "译文准备中，当前显示原文。 · Translation pending"}</p>}
    {page ? <WikiPageView key={revision} site={site} page={page} wikiLink={wikiLink} id="wiki-document" locale={locale} /> : <article className="wiki-article">
      <h1>{site.config.title}</h1>
      <Blocks blocks={site.config.homepage} pages={site.pages} wikiLink={wikiLink} locale={locale} />
      {!site.config.homepage.length && (site.pages.length ? <ul className="wiki-index">
        {site.pages.map((item) => <li key={item.id}><Link href={linkTo(item.slug)}>{item.title}</Link></li>)}
      </ul> : <p className="muted">站点目前没有可浏览的页面。</p>)}
    </article>}
    </div>
  </div>;
}
