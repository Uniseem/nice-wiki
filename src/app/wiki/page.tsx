import Link from "next/link";
import { LanguageMenu } from "@/components/language-menu";
import { WikiView } from "@/components/wiki/view";
import { publicReading } from "@/server/config";
import { viewerIsOwner } from "@/server/viewer";
import { localize, pageLocale, type PageQuery } from "@/server/wiki/locale";
import { readableSite } from "@/server/wiki/site";

export const dynamic = "force-dynamic";

export default async function WikiHome({ searchParams }: { searchParams: Promise<PageQuery> }) {
  const owner = await viewerIsOwner();
  if (!owner && !publicReading) return <section className="panel narrow">
    <h1>Wiki</h1><p>访客阅读暂未开放。</p><Link href="/admin">登录后台</Link>
  </section>;
  const { locale, languages } = await pageLocale("/wiki", await searchParams);
  const { site, homePending } = localize(readableSite(owner), locale, owner);
  return <>
    <LanguageMenu languages={languages} locale={locale} path="/wiki" />
    <WikiView site={site} locale={locale} translationPending={homePending} />
  </>;
}
