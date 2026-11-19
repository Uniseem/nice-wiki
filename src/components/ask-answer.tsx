import { useId } from "react";
import { citationId, type AnswerSource } from "@/lib/answer-sources";
import type { Language } from "@/lib/languages";
import { MarkdownView } from "./wiki/view";

type MarkdownNode = {
  type: string;
  value?: string;
  url?: string;
  children?: MarkdownNode[];
  data?: { hProperties: Record<string, unknown> };
  ordered?: boolean;
  spread?: boolean;
};

function answerReferences(scope: string, sources: AnswerSource[]) {
  return () => (tree: MarkdownNode) => {
    const byId = new Map(sources.map((source) => [source.id, source]));
    const entries = new Map<string, { number: number; href: string; title: string }>();
    function visit(parent: MarkdownNode, fallback = false) {
      let previous = 0;
      parent.children = parent.children?.flatMap((node) => {
        const id = node.type === "link" && node.url ? citationId(node.url) : undefined;
        if (id) {
          const source = byId.get(id);
          const key = source?.document ?? id;
          const entry = entries.get(key) ?? { number: entries.size + 1, href: node.url!, title: source?.title || "原文 " + (entries.size + 1) };
          entries.set(key, entry);
          if (fallback || entry.number === previous) return [];
          previous = entry.number;
          return [{ type: "link", url: "#" + scope + "-" + entry.number,
            children: [{ type: "text", value: "[" + entry.number + "]" }],
            data: { hProperties: { "data-citation-number": entry.number, title: entry.title } } }];
        }
        if (node.type !== "text" || node.value?.trim()) previous = 0;
        if (node.children) visit(node);
        return [node];
      });
    }

    if (!tree.children) return;
    tree.children = tree.children.filter((node) => {
      const [label, ...links] = node.children ?? [];
      const fallback = node.type === "paragraph" && label?.type === "text" && label.value === "本轮查阅：" && links.length > 0 &&
        links.every((part, index) => index % 2 ? part.type === "text" && part.value === " · " :
          part.type === "link" && part.url && citationId(part.url));
      visit(node, fallback);
      return !fallback;
    });
    if (!entries.size) return;
    tree.children.push({ type: "list", ordered: true, spread: false,
      data: { hProperties: { className: ["answer-references"], "aria-label": "参考文献" } },
      children: Array.from(entries.values(), ({ number, href, title }) => ({ type: "listItem", spread: false,
        data: { hProperties: { id: scope + "-" + number, tabIndex: -1 } },
        children: [{ type: "paragraph", children: [{ type: "link", url: href,
          data: { hProperties: { target: "_blank", rel: ["noopener", "noreferrer"] } },
          children: [{ type: "text", value: title }] }] }],
      })),
    });
  };
}

export function AskAnswer({ text, locale, sources = [], streaming = false }: {
  text: string; locale: Language; sources?: AnswerSource[]; streaming?: boolean;
}) {
  const scope = "answer-references-" + useId();
  return <div className={"answer-text" + (streaming ? " streaming" : "")}>
    <MarkdownView text={text} locale={locale} options={{ remarkPlugins: [answerReferences(scope, sources)], components: {
      table: ({ children }) => <div className="answer-table"><table>{children}</table></div>,
      a: ({ node, children, href, ...props }) => {
        const number = node?.properties["data-citation-number"];
        if (!number || !href) return <a href={href} {...props}>{children}</a>;
        return <sup><a className="answer-cite" href={href} title={props.title} aria-label={"参考文献 " + number} onClick={(event) => {
          if (event.button !== 0 || event.ctrlKey || event.metaKey || event.shiftKey || event.altKey) return;
          const target = document.getElementById(href.slice(1));
          if (!target) return;
          event.preventDefault();
          const reduced = matchMedia("(prefers-reduced-motion: reduce)").matches;
          target.focus({ preventScroll: true });
          target.scrollIntoView({ block: "nearest", behavior: reduced ? "instant" : "smooth" });
          if (!reduced) target.animate([{ outlineColor: "transparent" }, { outlineColor: "currentColor", offset: .25 },
            { outlineColor: "transparent" }], { duration: 1600, easing: "ease-out" });
        }}>{children}</a></sup>;
      },
    }}} />
  </div>;
}
