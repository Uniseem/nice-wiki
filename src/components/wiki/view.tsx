import Link from "next/link";
import type { CSSProperties } from "react";
import Markdown, { defaultUrlTransform } from "react-markdown";
import remarkGfm from "remark-gfm";
import type { Block, Snapshot, WikiPage } from "@/server/wiki/schema";

type WikiLink = (slug: string) => string;
const pageLink: WikiLink = (slug) => "/wiki/" + encodeURIComponent(slug);

export function MarkdownView({ text, wikiLink }: { text: string; wikiLink?: WikiLink }) {
  return <div className="markdown"><Markdown remarkPlugins={[remarkGfm]} skipHtml
    urlTransform={(url, key) => {
      if (key === "src") return url.startsWith("/api/attachments/") ? url : "";
      const target = wikiLink && key === "href" && /^\/wiki\/([^#?]+)(?:[?#].*)?$/.exec(url);
      if (target) {
        try { return wikiLink(decodeURIComponent(target[1])); } catch { return ""; }
      }
      return defaultUrlTransform(url);
    }}
    components={{ img: ({ alt, src }) => src ? <img src={src} alt={alt || ""} loading="lazy" /> : alt || null }}>{text}</Markdown></div>;
}

function Blocks({ blocks, pages, wikiLink }: { blocks: Block[]; pages: WikiPage[]; wikiLink?: WikiLink }) {
  return <>{blocks.map((block, index) => {
    switch (block.kind) {
      case "markdown":
        return <MarkdownView text={block.text} key={index} wikiLink={wikiLink} />;
      case "callout":
        return <aside className="callout" key={index}>{block.title && <strong>{block.title}</strong>}
          <MarkdownView text={block.text} wikiLink={wikiLink} /></aside>;
      case "steps":
        return <section key={index}>{block.title && <h2>{block.title}</h2>}
          <ol className="steps">{block.items.map((text, item) => <li key={item}>{text}</li>)}</ol></section>;
      case "cards":
        return <section key={index}>{block.title && <h2>{block.title}</h2>}
          <div className="cards">{block.items.flatMap((item) => {
            const page = pages.find((page) => page.id === item.page || page.slug === item.page);
            return page ? [<article className="panel" key={page.id + item.label}>
              <Link href={(wikiLink ?? pageLink)(page.slug)}>{item.label}</Link>{item.description && <p>{item.description}</p>}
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

export function WikiPageView({ site, page, wikiLink }: { site: Snapshot; page: WikiPage; wikiLink?: WikiLink }) {
  return <article className="wiki-article">
    <h1>{page.title}</h1>
    {page.body && <MarkdownView text={page.body} wikiLink={wikiLink} />}
    <Blocks blocks={page.layout} pages={site.pages} wikiLink={wikiLink} />
    {page.citations.length > 0 && <section className="wiki-references"><h2>资料依据</h2><ul>
      {page.citations.map((id, index) => <li key={id}><Link href={"/citation/" + id}>原文 {index + 1}</Link></li>)}
    </ul></section>}
  </article>;
}

export function WikiView({ site, page, children, wikiLink, homeLink = "/" }: {
  site: Snapshot; page?: WikiPage; children?: React.ReactNode; wikiLink?: WikiLink; homeLink?: string;
}) {
  const width = { narrow: "42rem", standard: "62rem", wide: "74rem" }[site.config.theme.width];
  const activeId = page?.id;
  const linkTo = wikiLink ?? pageLink;
  const nav = site.config.navigation.flatMap((item, index) => {
    const page = site.pages.find((page) => page.id === item.page);
    return page ? [<li key={page.id + index}><Link href={linkTo(page.slug)} aria-current={page.id === activeId ? "page" : undefined}>{item.label}</Link>
      {Boolean(item.children?.length) && <ul>{item.children!.flatMap((child) => {
        const childPage = site.pages.find((page) => page.id === child.page);
        return childPage ? [<li key={childPage.id}><Link href={linkTo(childPage.slug)}
          aria-current={childPage.id === activeId ? "page" : undefined}>{child.label}</Link></li>] : [];
      })}</ul>}</li>] : [];
  });
  return <div className={"wiki wiki-" + site.config.theme.density + (nav.length ? " has-navigation" : "")}
    style={{ "--accent": site.config.theme.accent, maxWidth: width } as CSSProperties}>
    {nav.length > 0 && <nav className="wiki-nav" aria-label="站点导航">
      <Link href={homeLink} aria-current={page ? undefined : "page"}>首页</Link><ul>{nav}</ul></nav>}
    <div className="wiki-content">
    {page ? <WikiPageView site={site} page={page} wikiLink={wikiLink} /> : <article className="wiki-article">
      <h1>{site.config.title}</h1>
      <Blocks blocks={site.config.homepage} pages={site.pages} wikiLink={wikiLink} />
      {!site.config.homepage.length && (site.pages.length ? <ul className="wiki-index">
        {site.pages.map((item) => <li key={item.id}><Link href={linkTo(item.slug)}>{item.title}</Link></li>)}
      </ul> : <p className="muted">站点目前没有可浏览的页面。</p>)}
    </article>}
    {children}
    </div>
  </div>;
}
