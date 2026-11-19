import Link from "next/link";
import { redirect } from "next/navigation";
import { FutureLink } from "@/components/ask-backdrop";
import { publicReading } from "@/server/config";
import { viewerIsOwner } from "@/server/viewer";
import { readableSiteTitle } from "@/server/wiki/site";

export const dynamic = "force-dynamic";

export default async function Home({ searchParams }: { searchParams: Promise<{ conversation?: string | string[] }> }) {
  const { conversation } = await searchParams;
  if (typeof conversation === "string" && conversation) redirect("/ask?conversation=" + encodeURIComponent(conversation));
  const owner = await viewerIsOwner();
  const title = owner || publicReading ? readableSiteTitle(owner) : "nice-wiki";

  return <section className="welcome">
    <div className="welcome-hero">
      <span className="welcome-outline" aria-hidden="true">欢迎来到</span>
      <h1>{title}</h1>
    </div>
    <nav className="welcome-choices" aria-label="阅读方式">
      <FutureLink />
      <Link className="welcome-choice" href="/wiki">
        <strong>坚守传统</strong><span>自己阅读 Wiki</span>
      </Link>
    </nav>
  </section>;
}
