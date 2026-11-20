"use client";

import { useEffect, useState } from "react";

type Heading = { id: string; title: string; level: number };

export function ReadingOutline({ articleId, canonical, reader = false }: { articleId: string; canonical?: string[]; reader?: boolean }) {
  const [headings, setHeadings] = useState<Heading[]>([]);
  const [active, setActive] = useState("");

  useEffect(() => {
    const article = document.getElementById(articleId);
    if (!article) return;
    const used = new Set<string>();
    const headings = Array.from(article.querySelectorAll<HTMLElement>("h2,h3,h4")).filter((node) => node.textContent.trim());
    const items = headings.map((node, index) => {
      const title = node.textContent.trim();
      const anchor = canonical?.length === headings.length ? canonical[index] : title;
      const slug = anchor.toLowerCase().normalize("NFKC").replace(/[^\p{L}\p{N}]+/gu, "-").replace(/^-|-$/g, "");
      const base = "section-" + (slug || "heading");
      let id = base;
      for (let suffix = 2; used.has(id); suffix++) id = base + "-" + suffix;
      used.add(id);
      node.id = id;
      return { id, title, level: Number(node.tagName.slice(1)) };
    });
    setHeadings(items);
    const referenced = items.find(({ id }) => window.location.hash === "#" + encodeURIComponent(id));
    if (referenced) document.getElementById(referenced.id)?.scrollIntoView();
    if (!reader || !headings.length) return;
    let frame = 0;
    function update() {
      frame = 0;
      const line = innerHeight / 3;
      const ahead = headings.find((node) => {
        const top = node.getBoundingClientRect().top;
        return top >= 85 && top <= line;
      });
      const current = ahead ?? headings.findLast((node) => node.getBoundingClientRect().top < 85) ?? headings[0];
      setActive(current.id);
    }
    function refresh() { if (!frame) frame = requestAnimationFrame(update); }
    update();
    window.addEventListener("scroll", refresh, { passive: true });
    window.addEventListener("resize", refresh);
    return () => {
      cancelAnimationFrame(frame);
      window.removeEventListener("scroll", refresh);
      window.removeEventListener("resize", refresh);
    };
  }, [articleId, canonical, reader]);

  if (!headings.length) return null;
  if (reader) {
    const level = Math.min(...headings.map((item) => item.level));
    const activeIndex = headings.findIndex(({ id }) => id === active);
    const group = headings.slice(0, activeIndex + 1).findLast((item) => item.level === level)?.id;
    const links = (desktop: boolean) => <nav aria-label="本页目录">{headings.map(({ id, title, level: itemLevel }, index) => {
      const owner = headings.slice(0, index).findLast((item) => item.level === level)?.id;
      if (desktop && itemLevel > level && owner && owner !== group) return null;
      return <a key={id} data-level={itemLevel - level} aria-current={id === active ? "location" : undefined}
        href={"#" + encodeURIComponent(id)} onClick={() => setActive(id)}>{title}</a>;
    })}</nav>;
    return <aside className="reader-outline">
      <div className="reader-outline-rail"><p>本页目录</p>{links(true)}</div>
      <details className="reader-outline-inline"><summary>本页目录<i className="reader-chevron" aria-hidden="true" /></summary>{links(false)}</details>
    </aside>;
  }
  return <aside className="wiki-outline">
    <details open>
      <summary>本页目录</summary>
      <nav aria-label="本页目录">{headings.map(({ id, title, level }) =>
        <a key={id} data-level={level} href={"#" + encodeURIComponent(id)}>{title}</a>)}</nav>
    </details>
  </aside>;
}
