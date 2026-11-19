import { cookies } from "next/headers";
import Link from "next/link";
import { Ask } from "@/components/ask";
import { LanguageMenu } from "@/components/language-menu";
import { languageURL } from "@/lib/languages";
import { guestChatCookie, readConversation, recentConversations } from "@/server/agents/conversations";
import { publicAsk } from "@/server/config";
import { viewerIsOwner } from "@/server/viewer";
import { pageLocale, type PageQuery } from "@/server/wiki/locale";
import { findPage, readableSite } from "@/server/wiki/site";

export const dynamic = "force-dynamic";
export const metadata = { title: "知识问答 · nice-wiki" };

export default async function AskPage({ searchParams }: { searchParams: Promise<PageQuery> }) {
  const owner = await viewerIsOwner();
  if (!owner && !publicAsk) return <section className="panel narrow">
    <h1>知识问答</h1><p>访客问答暂未开放。</p><Link href="/admin">登录后台</Link>
  </section>;

  const query = await searchParams;
  const { locale, languages } = await pageLocale("/ask", query);
  const guest = owner ? undefined : (await cookies()).get(guestChatCookie)?.value;
  const initial = typeof query.conversation === "string" ? readConversation(query.conversation, owner, guest) : undefined;
  const site = readableSite(owner);
  const intro = findPage(site, "welcome");
  return <div id="ask-page" className="ask-page">
    <LanguageMenu languages={languages} locale={locale} path={initial ? "/ask?conversation=" + initial.id : "/ask"} />
    <Ask key={initial?.id ?? "new"} owner={owner} locale={locale} initial={initial} recent={recentConversations(owner, guest)}
      siteTitle={site.config.title} guide={intro ? languageURL("/wiki/" + encodeURIComponent(intro.slug), locale) : undefined} />
  </div>;
}
