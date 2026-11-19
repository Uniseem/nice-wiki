import Link from "next/link";
import { redirect } from "next/navigation";
import { FutureLink } from "@/components/ask-backdrop";
import { LanguageMenu } from "@/components/language-menu";
import { languageURL } from "@/lib/languages";
import { publicReading } from "@/server/config";
import { viewerIsOwner } from "@/server/viewer";
import { localize, pageLocale, type PageQuery } from "@/server/wiki/locale";
import { readableSite } from "@/server/wiki/site";

export const dynamic = "force-dynamic";

export default async function Home({ searchParams }: { searchParams: Promise<PageQuery> }) {
  const query = await searchParams;
  if (typeof query.conversation === "string" && query.conversation) {
    const params = new URLSearchParams({ conversation: query.conversation });
    if (typeof query.lang === "string") params.set("lang", query.lang);
    redirect("/ask?" + params);
  }
  const { locale, languages } = await pageLocale("/", query);
  const owner = await viewerIsOwner();
  const title = owner || publicReading ? localize(readableSite(owner), locale, owner).site.config.title : "nice-wiki";

  return <section className="welcome">
    <LanguageMenu languages={languages} locale={locale} path="/" />
    <div className="welcome-hero">
      <span className="welcome-outline" aria-hidden="true">欢迎来到</span>
      <h1>{title}</h1>
    </div>
    <nav className="welcome-choices" aria-label="阅读方式">
      <FutureLink href={languageURL("/ask", locale)} />
      <Link className="welcome-choice" href={languageURL("/wiki", locale)}>
        <strong>坚守传统</strong><span>自己阅读 Wiki</span>
      </Link>
    </nav>
  </section>;
}
