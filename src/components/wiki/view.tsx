import Link from "next/link";
import { languageURL, type Language } from "@/lib/languages";
import type { ComponentProps, CSSProperties } from "react";
import Markdown, { defaultUrlTransform } from "react-markdown";
import remarkGfm from "remark-gfm";
import type { Block, Snapshot, WikiPage } from "@/server/wiki/schema";
import { PublicHeader } from "../public-header";
import { ReadingDrawer } from "./reading-drawer";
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
      table: article ? ({ children }) => <div className="table-wrap"><table>{children}</table></div> : undefined,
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

export function WikiPageView({ site, page, wikiLink, id, locale, titleId }: {
  site: Snapshot; page: WikiPage; wikiLink?: WikiLink; id?: string; locale?: Language; titleId?: string;
}) {
  return <article className="wiki-article" id={id} aria-labelledby={titleId}>
    {!titleId && <h1>{page.title}</h1>}
    {page.body && <MarkdownView text={page.body} wikiLink={wikiLink} locale={locale} article />}
    <Blocks blocks={page.layout} pages={site.pages} wikiLink={wikiLink} locale={locale} />
    {page.citations.length > 0 && <section className="wiki-references"><h2>资料依据</h2><ul>
      {page.citations.map((id, index) => <li key={id}><Link href={locale ? languageURL("/citation/" + id, locale) : "/citation/" + id}>原文 {index + 1}</Link></li>)}
    </ul></section>}
  </article>;
}

type ReaderEntry = { id: string; href: string; label: string; children?: ReaderEntry[] };

function ReaderTree({ entries, active }: { entries: ReaderEntry[]; active?: string }) {
  return <ul>{entries.map(({ id, href, label, children }) => {
    const current = id === active ? "page" : undefined;
    return <li key={id}>{children?.length ? <details open={Boolean(current || children.some((child) => child.id === active))}>
      <summary className="reader-tree-item" data-current={current}><Link href={href} aria-current={current}>{label}</Link>
        <i className="reader-chevron" aria-hidden="true" /></summary>
      <ReaderTree entries={children} active={active} />
    </details> : <Link className="reader-tree-item" href={href} aria-current={current} data-current={current}>{label}</Link>}</li>;
  })}</ul>;
}

export function TraditionalWiki({ site, page, path, locale, languages, translationPending, canonicalHeadings }: {
  site: Snapshot; page?: WikiPage; path: string; locale: Language; languages: Language[];
  translationPending?: "pending" | "failed"; canonicalHeadings?: string[];
}) {
  const home = languageURL("/wiki", locale);
  const linkTo = (slug: string) => languageURL(pageLink(slug), locale);
  const all = new Map(site.pages.map((item) => [item.id, item]));
  const tree = site.config.navigation.flatMap((item): ReaderEntry[] => {
    const target = all.get(item.page);
    if (!target) return [];
    return [{ id: target.id, href: linkTo(target.slug), label: item.label, children: item.children?.flatMap((child) => {
      const target = all.get(child.page);
      return target ? [{ id: target.id, href: linkTo(target.slug), label: child.label }] : [];
    }) }];
  });
  const entries: ReaderEntry[] = tree.length ? tree : site.pages.map((item) => ({ id: item.id, href: linkTo(item.slug), label: item.title }));
  const ordered = entries.flatMap((item) => [item, ...(item.children ?? [])]);
  const currentIndex = page ? ordered.findIndex(({ id }) => id === page.id) : -1;
  const previous = currentIndex > 0 ? ordered[currentIndex - 1] : undefined;
  const next = currentIndex >= 0 ? ordered[currentIndex + 1] : ordered[0];
  const parent = page && entries.find((item) => item.children?.some((child) => child.id === page.id));
  const navigation = <nav aria-label="文档树" className="reader-tree">
    <Link href={home} className="reader-tree-item" data-current={page ? undefined : "page"} aria-current={page ? undefined : "page"}>Wiki 首页</Link>
    <ReaderTree entries={entries} active={page?.id} />
  </nav>;
  const width = { narrow: "38rem", standard: "50rem", wide: "66rem" }[site.config.theme.width];
  return <div className="traditional-reader" lang={locale} dir={locale === "ar" ? "rtl" : undefined}>
    <PublicHeader title={site.config.title} locale={locale} languages={languages} path={path} controls={<ReadingDrawer>{navigation}</ReadingDrawer>} />
    <div className="reader-layout" style={{ "--wiki-width": width, "--accent": site.config.theme.accent } as CSSProperties}>
      <aside className="reader-sidebar">{navigation}</aside>
      <div className="reader-document" key={path}>
        <div className="reader-title">
          {page && <nav aria-label="面包屑" className="reader-breadcrumbs">
            <Link href={home}>Wiki 首页</Link>{parent && <><i className="reader-chevron" aria-hidden="true" /><Link href={parent.href}>{parent.label}</Link></>}
            <i className="reader-chevron" aria-hidden="true" /><span aria-current="page">{page.title}</span>
          </nav>}
          <h1 id="reader-title" lang={translationPending ? "zh-Hans" : locale}>{page?.title ?? site.config.title}</h1>
          {translationPending && <p className="translation-pending" role="status">{translationPending === "failed" ?
            "译文暂不可用，当前显示原文。 · Translation unavailable" : "译文准备中，当前显示原文。 · Translation pending"}</p>}
        </div>
        {page && <ReadingOutline key={page.revisionId ?? page.id} articleId="wiki-document" canonical={canonicalHeadings} reader />}
        <div className={"reader-content wiki-" + site.config.theme.density} lang={translationPending ? "zh-Hans" : locale}>
          {page ? <WikiPageView site={site} page={page} id="wiki-document" titleId="reader-title" locale={locale} /> :
            <article className="wiki-article" aria-labelledby="reader-title"><Blocks blocks={site.config.homepage} pages={site.pages} locale={locale} />
              {!site.config.homepage.length && (entries.length ? <ul className="wiki-index">
                {entries.map((item) => <li key={item.id}><Link href={item.href}>{item.label}</Link></li>)}
              </ul> : <p className="muted">站点目前没有可浏览的页面。</p>)}</article>}
          {(previous || next) && <nav className="reader-adjacent" aria-label="相邻文档">
            {previous && <Link href={previous.href} rel="prev"><small>← 上一篇</small>{previous.label}</Link>}
            {next && <Link href={next.href} rel="next"><small>下一篇 →</small>{next.label}</Link>}
          </nav>}
        </div>
      </div>
    </div>
    <footer className="reader-footer"><div><Link href={languageURL("/", locale)}>{site.config.title}</Link><nav aria-label="文档">
      <Link href={languageURL("/", locale)}>首页</Link><Link href={home}>Wiki</Link>
    </nav></div></footer>
  </div>;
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
