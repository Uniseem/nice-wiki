import { notFound } from "next/navigation";
import { LanguageMenu } from "@/components/language-menu";
import { WikiView } from "@/components/wiki/view";
import { publicReading } from "@/server/config";
import { viewerIsOwner } from "@/server/viewer";
import { localize, pageLocale, type PageQuery } from "@/server/wiki/locale";
import { sourceHeadings } from "@/server/wiki/markdown";
import { findPage, readableSite } from "@/server/wiki/site";

export const dynamic = "force-dynamic";

export default async function Page({ params, searchParams }: { params: Promise<{ slug: string }>; searchParams: Promise<PageQuery> }) {
  const owner = await viewerIsOwner();
  if (!owner && !publicReading) notFound();
  const { slug } = await params;
  const path = "/wiki/" + encodeURIComponent(slug);
  const { locale, languages } = await pageLocale(path, await searchParams);
  const original = readableSite(owner);
  const canonical = findPage(original, slug);
  if (!canonical) notFound();
  const { site, missing } = localize(original, locale, owner);
  const page = findPage(site, slug);
  if (!page) notFound();
  return <>
    <LanguageMenu languages={languages} locale={locale} path={path} />
    <WikiView site={site} page={page} locale={locale} translationPending={missing.get(page.id)} canonicalHeadings={sourceHeadings(canonical)} />
  </>;
}
