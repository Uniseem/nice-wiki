// 粘贴相关的纯文本判断与 HTML 整理，不依赖编辑器实例。

// 至少有一行像 Markdown 的块语法（标题、列表、引用、代码围栏、表格）才按 Markdown 处理，普通段落文字照原样粘贴。
const blockSyntax = /^(#{1,6}\s|[-*+]\s+\S|\d+[.)]\s+\S|>\s|```|~~~|\|.*\|\s*$)/m;
export const looksLikeMarkdown = (text: string) => text.includes('\n') && blockSyntax.test(text);

// 正文标题只有 2–4 级（1 级是文档标题）：粘贴内容的最高一级对齐到 2 级，更深的压到 4 级。
export function normalizeHeadings(html: string): string {
  if (!/<h[1-6][\s>]/i.test(html)) return html;
  const doc = new DOMParser().parseFromString(html, 'text/html');
  const headings = [...doc.body.querySelectorAll('h1,h2,h3,h4,h5,h6')];
  const top = Math.min(...headings.map((heading) => Number(heading.tagName[1])));
  const shift = Math.max(0, 2 - top);
  for (const heading of headings) {
    const level = Math.min(4, Number(heading.tagName[1]) + shift);
    if (level === Number(heading.tagName[1])) continue;
    const next = doc.createElement(`h${level}`);
    for (const { name, value } of heading.attributes) next.setAttribute(name, value);
    next.append(...heading.childNodes);
    heading.replaceWith(next);
  }
  return doc.body.innerHTML;
}
