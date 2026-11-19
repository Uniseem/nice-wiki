import { notFound } from "next/navigation";
import { WikiView } from "@/components/wiki/view";
import { publicReading } from "@/server/config";
import { viewerIsOwner } from "@/server/viewer";
import { findPage, readableSite } from "@/server/wiki/site";

export const dynamic = "force-dynamic";

export default async function Page({ params }: { params: Promise<{ slug: string }> }) {
  const owner = await viewerIsOwner();
  if (!owner && !publicReading) notFound();
  const site = readableSite(owner);
  const page = findPage(site, (await params).slug);
  if (!page) notFound();
  return <WikiView site={site} page={page} />;
}
