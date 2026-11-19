import Link from "next/link";
import type { CSSProperties } from "react";
import Markdown, { defaultUrlTransform } from "react-markdown";
import remarkGfm from "remark-gfm";
import type { Block, Snapshot, WikiPage } from "@/server/wiki/schema";

export function MarkdownView({ text }: { text: string }) {
  return <div className="markdown"><Markdown remarkPlugins={[remarkGfm]} skipHtml
    urlTransform={(url, key) => key === "src" ? (url.startsWith("/api/attachments/") ? url : "") : defaultUrlTransform(url)}
    components={{ img: ({ alt, src }) => src ? <img src={src} alt={alt || ""} loading="lazy" /> : alt || null }}>{text}</Markdown></div>;
}

const urlFor = (page: WikiPage) => "/wiki/" + encodeURIComponent(page.slug);

function Blocks({ blocks, pages }: { blocks: Block[]; pages: WikiPage[] }) {
  return <>{blocks.map((block, index) => {
    switch (block.kind) {
      case "markdown":
        return <MarkdownView text={block.text} key={index} />;
      case "callout":
        return <aside className="callout" key={index}>{block.title && <strong>{block.title}</strong>}<MarkdownView text={block.text} /></aside>;
      case "steps":
        return <section key={index}>{block.title && <h2>{block.title}</h2>}
          <ol className="steps">{block.items.map((text, item) => <li key={item}>{text}</li>)}</ol></section>;
      case "cards":
        return <section key={index}>{block.title && <h2>{block.title}</h2>}
          <div className="cards">{block.items.flatMap((item) => {
            const page = pages.find((page) => page.id === item.page || page.slug === item.page);
            return page ? [<article className="panel" key={page.id + item.label}>
              <Link href={urlFor(page)}>{item.label}</Link>{item.description && <p>{item.description}</p>}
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

export function WikiPageView({ site, page }: { site: Snapshot; page: WikiPage }) {
  return <article>
    <h1>{page.title}</h1>
    {page.body && <MarkdownView text={page.body} />}
    <Blocks blocks={page.layout} pages={site.pages} />
    {page.citations.length > 0 && <section><h2>资料依据</h2><ul>
      {page.citations.map((id, index) => <li key={id}><Link href={"/citation/" + id}>原文 {index + 1}</Link></li>)}
    </ul></section>}
  </article>;
}

export function WikiView({ site, page, children }: { site: Snapshot; page?: WikiPage; children?: React.ReactNode }) {
  const width = { narrow: "42rem", standard: "62rem", wide: "74rem" }[site.config.theme.width];
  const nav = site.config.navigation.flatMap((item, index) => {
    const page = site.pages.find((page) => page.id === item.page);
    return page ? [<li key={page.id + index}><Link href={urlFor(page)}>{item.label}</Link>
      {Boolean(item.children?.length) && <ul>{item.children!.flatMap((child) => {
        const childPage = site.pages.find((page) => page.id === child.page);
        return childPage ? [<li key={childPage.id}><Link href={urlFor(childPage)}>{child.label}</Link></li>] : [];
      })}</ul>}</li>] : [];
  });
  return <div className={"wiki wiki-" + site.config.theme.density}
    style={{ "--accent": site.config.theme.accent, maxWidth: width } as CSSProperties}>
    {nav.length > 0 && <nav className="wiki-nav" aria-label="站点导航"><ul>{nav}</ul></nav>}
    {page ? <WikiPageView site={site} page={page} /> : <article>
      <h1>{site.config.title}</h1>
      <Blocks blocks={site.config.homepage} pages={site.pages} />
      {!site.config.homepage.length && (site.pages.length ? <ul>
        {site.pages.map((item) => <li key={item.id}><Link href={urlFor(item)}>{item.title}</Link></li>)}
      </ul> : <p className="muted">站点目前没有可浏览的页面。</p>)}
    </article>}
    {children}
  </div>;
}
