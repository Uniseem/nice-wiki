import { redirect } from "next/navigation";
import { WelcomeLink } from "@/components/ask-backdrop";
import { PublicHeader } from "@/components/public-header";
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

  return <><PublicHeader title={title} languages={languages} locale={locale} path="/" />
    <section className="welcome" lang={locale}>
      <span className="welcome-outline" aria-hidden="true">欢迎来到</span>
      <h1>{title}</h1>
      <nav className="welcome-choices" aria-label="阅读方式">
        <WelcomeLink choice="agent" href={languageURL("/ask", locale)} />
        <WelcomeLink choice="docs" href={languageURL("/wiki", locale)} />
      </nav>
    </section>
  </>;
}
