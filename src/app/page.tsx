import Link from "next/link";
import { Ask } from "@/components/ask";
import { WikiView } from "@/components/wiki/view";
import { readConversation, recentConversations } from "@/server/agents/conversations";
import { publicAsk, publicReading } from "@/server/config";
import { viewerIsOwner } from "@/server/viewer";
import { readableSite } from "@/server/wiki/site";

export const dynamic = "force-dynamic";

export default async function Home({ searchParams }: { searchParams: Promise<{ conversation?: string | string[] }> }) {
  const owner = await viewerIsOwner();
  if (!owner && !publicReading) return <div className="reader-entry">
    <section className="panel narrow"><h1>nice-wiki</h1><Link href="/admin">打开后台</Link></section>
    {publicAsk && <Ask owner={false} />}
  </div>;
  const query = (await searchParams).conversation;
  const conversation = owner && typeof query === "string" ? readConversation(query) : undefined;
  return <WikiView site={readableSite(owner)}>
    {(owner || publicAsk) && <Ask key={conversation?.id ?? "new"} owner={owner} initial={conversation}
      recent={owner ? recentConversations() : []} />}
  </WikiView>;
}
