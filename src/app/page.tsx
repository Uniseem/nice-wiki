import Link from "next/link";
import { Ask } from "@/components/ask";
import { WikiView } from "@/components/wiki/view";
import { publicAsk, publicReading } from "@/server/config";
import { viewerIsOwner } from "@/server/viewer";
import { readableSite } from "@/server/wiki/site";

export const dynamic = "force-dynamic";

export default async function Home() {
  const owner = await viewerIsOwner();
  if (!owner && !publicReading) return <section className="panel narrow">
    <h1>nice-wiki</h1><Link href="/admin">打开后台</Link>{publicAsk && <Ask owner={false} />}
  </section>;
  return <WikiView site={readableSite(owner)}>
    {(owner || publicAsk) && <Ask owner={owner} />}
  </WikiView>;
}
