import Link from "next/link";
import { WikiView } from "@/components/wiki/view";
import { publicReading } from "@/server/config";
import { viewerIsOwner } from "@/server/viewer";
import { readableSite } from "@/server/wiki/site";

export const dynamic = "force-dynamic";

export default async function WikiHome() {
  const owner = await viewerIsOwner();
  if (!owner && !publicReading) return <section className="panel narrow">
    <h1>Wiki</h1><p>访客阅读暂未开放。</p><Link href="/admin">登录后台</Link>
  </section>;
  return <WikiView site={readableSite(owner)} />;
}
