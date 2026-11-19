import { unified } from "unified";
import remarkParse from "remark-parse";
import remarkGfm from "remark-gfm";
import type { WikiPage } from "./schema";

export type MarkdownNode = {
  type: string;
  value?: string;
  alt?: string | null;
  depth?: number;
  children?: MarkdownNode[];
  position?: { start: { offset?: number }; end: { offset?: number } };
};

const parser = unified().use(remarkParse).use(remarkGfm);
export const parseMarkdown = (text: string): MarkdownNode => parser.parse(text);

export function sourceHeadings(page: WikiPage) {
  const titles: string[] = [];
  function text(node: MarkdownNode): string {
    return node.value ?? node.alt ?? node.children?.map(text).join("") ?? "";
  }
  function walk(node: MarkdownNode) {
    if (node.type === "heading" && node.depth && node.depth <= 4) {
      const title = text(node).trim();
      if (title) titles.push(title);
    }
    node.children?.forEach(walk);
  }
  walk(parseMarkdown(page.body));
  for (const block of page.layout) {
    if ("text" in block) walk(parseMarkdown(block.text));
    else if (block.title) titles.push(block.title);
  }
  if (page.citations.length) titles.push("资料依据");
  return titles;
}
