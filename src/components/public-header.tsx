import Link from "next/link";
import type { ReactNode } from "react";
import { languageURL, type Language } from "@/lib/languages";
import { LanguageMenu } from "./language-menu";

export function PublicHeader({ title, locale, languages, path, controls }: {
  title: string; locale: Language; languages: Language[]; path: string; controls?: ReactNode;
}) {
  const home = languageURL("/", locale);
  return <header className="top public-top" data-home={path === "/" || undefined}>
    <div className="top-inner">
      <div className="brand-group"><Link className="brand" href={home} aria-label={title + " 首页"}>
        <img src="/icon.svg" alt="" width={32} height={32} /><span>{title}</span>
      </Link>
      {path !== "/" && <Link className="home-link" aria-label="首页" href={home}><i className="reader-chevron" aria-hidden="true"/><span>首页</span></Link>}
      {controls}</div>
      <div className="public-top-end">
        <LanguageMenu languages={languages} locale={locale} path={path} inHeader />
        {path === "/" && <Link href="/admin">后台</Link>}
      </div>
    </div>
  </header>;
}
