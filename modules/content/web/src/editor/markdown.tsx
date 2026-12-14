import { renderToStaticMarkup } from 'react-dom/server';
import Markdown from 'react-markdown';
import remarkGfm from 'remark-gfm';

// 粘贴来的 Markdown 先渲染成 HTML，再走编辑器正常的 HTML 粘贴解析（块 ID 由 StableIds 补）。
export function markdownToHTML(markdown: string): string {
  const doc = new DOMParser().parseFromString(renderToStaticMarkup(<Markdown remarkPlugins={[remarkGfm]}>{markdown}</Markdown>), 'text/html');
  // GFM 任务列表渲染成带复选框的普通列表，改成编辑器任务列表认得的标记。
  for (const list of doc.querySelectorAll('ul.contains-task-list')) {
    list.setAttribute('data-type', 'taskList');
    for (const item of list.querySelectorAll(':scope > li')) {
      const box = item.querySelector('input[type=checkbox]');
      item.setAttribute('data-type', 'taskItem');
      item.setAttribute('data-checked', String(Boolean(box?.hasAttribute('checked'))));
      box?.remove();
    }
  }
  // Markdown 渲染出的代码末尾总带一个换行，粘进代码块会多出一行空行。
  for (const code of doc.querySelectorAll('pre > code')) code.textContent = (code.textContent ?? '').replace(/\n$/, '');
  return doc.body.innerHTML;
}
