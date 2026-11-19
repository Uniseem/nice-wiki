import Link from "next/link";
import { Ask } from "@/components/ask";
import { AskBackdrop } from "@/components/ask-backdrop";
import { readConversation, recentConversations } from "@/server/agents/conversations";
import { publicAsk } from "@/server/config";
import { viewerIsOwner } from "@/server/viewer";

export const dynamic = "force-dynamic";
export const metadata = { title: "知识问答 · nice-wiki" };

export default async function AskPage({ searchParams }: { searchParams: Promise<{ conversation?: string | string[] }> }) {
  const owner = await viewerIsOwner();
  if (!owner && !publicAsk) return <section className="panel narrow">
    <h1>知识问答</h1><p>访客问答暂未开放。</p><Link href="/admin">登录后台</Link>
  </section>;

  const { conversation } = await searchParams;
  const initial = owner && typeof conversation === "string" ? readConversation(conversation) : undefined;
  return <div className="ask-page">
    <AskBackdrop />
    <Ask key={initial?.id ?? "new"} owner={owner} initial={initial} recent={owner ? recentConversations() : []} />
  </div>;
}
