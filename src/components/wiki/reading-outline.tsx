"use client";

import { useEffect, useState } from "react";

type Heading = { id: string; title: string; level: number };

export function ReadingOutline({ articleId }: { articleId: string }) {
  const [headings, setHeadings] = useState<Heading[]>([]);

  useEffect(() => {
    const article = document.getElementById(articleId);
    if (!article) return;
    const used = new Set<string>();
    const items = Array.from(article.querySelectorAll<HTMLElement>("h2,h3,h4")).flatMap((node) => {
      const title = node.textContent.trim();
      if (!title) return [];
      const slug = title.toLowerCase().normalize("NFKC").replace(/[^\p{L}\p{N}]+/gu, "-").replace(/^-|-$/g, "");
      const base = "section-" + (slug || "heading");
      let id = base;
      for (let suffix = 2; used.has(id); suffix++) id = base + "-" + suffix;
      used.add(id);
      node.id = id;
      return [{ id, title, level: Number(node.tagName.slice(1)) }];
    });
    setHeadings(items);
    const referenced = items.find(({ id }) => window.location.hash === "#" + encodeURIComponent(id));
    if (referenced) document.getElementById(referenced.id)?.scrollIntoView();
  }, [articleId]);

  if (!headings.length) return null;
  return <aside className="wiki-outline">
    <details open>
      <summary>本页目录</summary>
      <nav aria-label="本页目录">{headings.map(({ id, title, level }) =>
        <a key={id} data-level={level} href={"#" + encodeURIComponent(id)}>{title}</a>)}</nav>
    </details>
  </aside>;
}
