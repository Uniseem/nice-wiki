import { Dialog } from '@ui/kit';
import { recordVisitorActivity } from '@ui/visitor';
import { DocumentTextRegular as FileText, SearchRegular as Magnifier } from '@fluentui/react-icons';
import { searchDocuments, transient, type SearchHit } from '@modules/qa/web/src/island/client';
import { Matrix } from '@modules/qa/web/src/island/loader';
import { useEffect, useMemo, useRef, useState } from 'react';
import type { Translate } from './islands';
import { visit } from './navigate';

type NavNode = { documentId: string; parentId: string | null; title: string; canonicalPath: string; seoDescription?: string | null };
type Hit = { node: NavNode; trail: string; score: number };
type Page = { node: NavNode; text: string; lower: string };
type TextHit = { node: NavNode; trail: string; before: string; match: string; after: string; count: number };
// 列表里的一行：检索全文的入口、全文命中的段落、标题匹配的文档、正文里出现搜索词的文档。
type Row = { kind: 'deep' } | { kind: 'passage'; hit: SearchHit } | { kind: 'title'; hit: Hit } | { kind: 'text'; hit: TextHit };
type Deep = { query: string; status: 'loading' | 'done' | 'error'; hits: SearchHit[]; message?: string };

let cache: Promise<NavNode[]> | null = null;
// 当前语言的文档导航（标题已按语言翻译），整页只取一次。
function loadNav(locale: string): Promise<NavNode[]> {
  cache ??= fetch(`/${encodeURIComponent(locale)}/navigation`).then((response) => (response.ok ? response.json() as Promise<NavNode[]> : [])).catch(() => []);
  return cache;
}

// 正文搜索不用模型：取一次本语言的 llms-full.txt（全部公开文档的 Markdown，按导航顺序、以“---”分隔），去掉标记后在本页内匹配。
// 站点关闭索引时它是 404，只剩标题匹配。
let fullText: Promise<Page[]> | null = null;
function loadFullText(locale: string, nodes: NavNode[]): Promise<Page[]> {
  fullText ??= fetch(`/${encodeURIComponent(locale)}/llms-full.txt`).then(async (response) => {
    if (!response.ok) return [];
    const chunks = (await response.text()).trim().split(/\n\n---\n\n(?=# )/);
    return chunks.flatMap((chunk, position): Page[] => {
      const [first, ...rest] = chunk.split('\n');
      const title = first.replace(/^# /, '').trim();
      const node = nodes[position]?.title === title ? nodes[position] : nodes.find((item) => item.title === title);
      const text = plainText(rest.join('\n'));
      return node ? [{ node, text, lower: text.toLowerCase() }] : [];
    });
  }).catch(() => []);
  return fullText;
}

function plainText(markdown: string): string {
  return markdown.split('\n')
    .filter((line) => !/^\s*(```|~~~)/.test(line) && !/^\s*\|?\s*:?-{3,}:?\s*(\|\s*:?-{3,}:?\s*)*\|?\s*$/.test(line))
    .map((line) => line
      .replace(/!\[([^\]]*)\]\((<[^>]*>|[^)]*)\)/g, '$1')
      .replace(/\[([^\]]*)\]\((<[^>]*>|[^)]*)\)/g, '$1')
      .replace(/^\s{0,3}(#{1,6}|>|[-*+]( \[[ xX]\])?|\d+[.)])\s+/, '')
      .replace(/\*\*|__|`/g, '')
      .replace(/\s*\|\s*/g, ' '))
    .join(' ').replace(/\s+/g, ' ').trim();
}

// 中文一个字就有意义，拉丁字母至少两个字符才搜正文；空格分词时任一词满足即可搜正文。
const searchable = (terms: string[]) => terms.some((term) => term.length >= 2 || /[^\x00-\x7f]/.test(term));

function textHits(pages: Page[], terms: string[], skip: Set<string>, trailOf: (node: NavNode) => string): TextHit[] {
  if (!terms.length) return [];
  const hits: TextHit[] = [];
  for (const page of pages) {
    if (skip.has(page.node.documentId)) continue;
    let earliest = -1;
    let matchedTerm = terms[0];
    let count = 0;
    let allFound = true;
    for (const term of terms) {
      const at = page.lower.indexOf(term);
      if (at < 0) { allFound = false; break; }
      if (earliest < 0 || at < earliest) { earliest = at; matchedTerm = term; }
      for (let from = at; from >= 0 && count < 20; from = page.lower.indexOf(term, from + term.length)) count++;
    }
    if (!allFound || earliest < 0) continue;
    const start = Math.max(0, earliest - 36);
    const end = Math.min(page.text.length, earliest + matchedTerm.length + 90);
    hits.push({ node: page.node, trail: trailOf(page.node), count,
      before: (start > 0 ? '…' : '') + page.text.slice(start, earliest), match: page.text.slice(earliest, earliest + matchedTerm.length), after: page.text.slice(earliest + matchedTerm.length, end) + (end < page.text.length ? '…' : '') });
  }
  return hits.sort((a, b) => b.count - a.count).slice(0, 20);
}

// 快速搜索（⌘K）：输入时按标题和搜索摘要即时匹配；按回车（或选中“检索全文”）在知识索引上做关键词 + 向量混合检索，
// 列出命中的段落，回车打开对应段落。全文检索要用 AI 问答的额度，问答没开启时只有标题匹配。
export default function Search({ open, locale, t, deep: deepEnabled, onOpenChange }: { open: boolean; locale: string; t: Translate; deep: boolean; onOpenChange: (open: boolean) => void }) {
  const [nodes, setNodes] = useState<NavNode[] | null>(null);
  const [query, setQuery] = useState('');
  const [index, setIndex] = useState(0);
  const [deep, setDeep] = useState<Deep | null>(null);
  const [pages, setPages] = useState<Page[] | null>(null);
  const list = useRef<HTMLUListElement>(null);
  useEffect(() => { if (open) void loadNav(locale).then(setNodes); else { setQuery(''); setIndex(0); setDeep(null); } }, [open, locale]);
  const q = query.trim().toLowerCase();
  const terms = useMemo(() => q.split(/\s+/).filter(Boolean), [q]);
  const wantsText = Boolean(nodes?.length) && searchable(terms);
  useEffect(() => { if (wantsText && nodes && !pages) void loadFullText(locale, nodes).then(setPages); }, [wantsText, nodes, pages, locale]);

  const trailOf = useMemo(() => {
    const byId = new Map((nodes ?? []).map((node) => [node.documentId, node]));
    return (node: NavNode) => {
      const names: string[] = [];
      for (let parent = node.parentId ? byId.get(node.parentId) : undefined; parent; parent = parent.parentId ? byId.get(parent.parentId) : undefined) names.unshift(parent.title);
      return names.join(' / ');
    };
  }, [nodes]);

  const hits = useMemo((): Hit[] => {
    const all = nodes ?? [];
    if (!terms.length) return all.slice(0, 8).map((node) => ({ node, trail: trailOf(node), score: 0 }));
    return all.flatMap((node) => {
      const title = node.title.toLowerCase();
      const seo = (node.seoDescription ?? '').toLowerCase();
      if (!terms.every((term) => title.includes(term) || seo.includes(term))) return [];
      const score = title.startsWith(q) ? 4 : title.includes(q) ? 3 : terms.every((term) => title.includes(term)) ? 2 : 1;
      return [{ node, trail: trailOf(node), score }];
    }).sort((a, b) => b.score - a.score).slice(0, 20);
  }, [nodes, q, terms, trailOf]);
  const bodyHits = useMemo(() => wantsText && pages ? textHits(pages, terms, new Set(hits.map((hit) => hit.node.documentId)), trailOf) : [], [wantsText, pages, terms, hits, trailOf]);

  const trimmed = query.trim();
  const current = deep && deep.query === trimmed ? deep : null;
  // 即时命中的文档排在前面，敲回车直接打开首条；本地没命中时“检索全文”自动排第一，也可移到它回车或按 ⌘↵ / Ctrl+↵ 检索全文。
  const rows = useMemo((): Row[] => [
    ...(current?.status === 'done' ? current.hits.map((hit): Row => ({ kind: 'passage', hit })) : []),
    ...hits.map((hit): Row => ({ kind: 'title', hit })),
    ...bodyHits.map((hit): Row => ({ kind: 'text', hit })),
    ...(deepEnabled && trimmed && current?.status !== 'done' ? [{ kind: 'deep' } as Row] : []),
  ], [deepEnabled, trimmed, current, hits, bodyHits]);

  useEffect(() => { list.current?.querySelector('[aria-selected="true"]')?.scrollIntoView({ block: 'nearest' }); }, [index]);

  async function searchAll() {
    if (!trimmed || current?.status === 'loading') return;
    setDeep({ query: trimmed, status: 'loading', hits: [] });
    try {
      const found = await searchDocuments(trimmed, locale);
      recordVisitorActivity('search', undefined, locale);
      setDeep((value) => (value?.query === trimmed ? { query: trimmed, status: 'done', hits: found } : value));
      setIndex(0);
    } catch (problem) {
      const message = transient(problem) ? t('服务正在更新，请稍后再试。') : t('全文检索暂时不可用，请稍后再试。');
      setDeep((value) => (value?.query === trimmed ? { query: trimmed, status: 'error', hits: [], message } : value));
    }
  }

  const choose = (row?: Row) => {
    if (!row) return;
    if (row.kind === 'deep') void searchAll();
    else visit(row.kind === 'passage' ? row.hit.href : row.hit.node.canonicalPath);
  };

  const firstPassage = rows.findIndex((row) => row.kind === 'passage');
  const firstTitle = rows.findIndex((row) => row.kind === 'title');
  const firstText = rows.findIndex((row) => row.kind === 'text');
  const searchingText = wantsText && !pages;
  const empty = nodes && !rows.length && !searchingText;

  return (
    <Dialog isOpen={open} padding={0} placement="top" width="min(36rem, 94vw)" aria-label={t('搜索文档')} onOpenChange={onOpenChange}>
      <div className="flex flex-col overflow-hidden">
          <div className="flex items-center gap-3 border-b border-separator px-4">
            <Magnifier className="size-4 shrink-0 text-muted" />
            <input
              autoFocus
              aria-label={t('搜索文档')}
              className="h-14 min-w-0 flex-1 bg-transparent text-base text-foreground outline-none placeholder:text-muted"
              placeholder={t('搜索文档…')}
              value={query}
              onChange={(event) => { setQuery(event.target.value); setIndex(0); }}
              onKeyDown={(event) => {
                if (event.key === 'ArrowDown' && rows.length) { event.preventDefault(); setIndex((value) => (value + 1) % rows.length); }
                if (event.key === 'ArrowUp' && rows.length) { event.preventDefault(); setIndex((value) => (value + rows.length - 1) % rows.length); }
                if (event.key === 'Enter' && !event.nativeEvent.isComposing) {
                  event.preventDefault();
                  if (deepEnabled && (event.metaKey || event.ctrlKey)) void searchAll();
                  else choose(rows[index]);
                }
              }}
            />
            <kbd className="hidden rounded-md border border-border px-1.5 font-sans text-xs leading-5 text-muted sm:block">Esc</kbd>
          </div>
          {empty ? (
            <p className="px-4 py-10 text-center text-sm text-muted">{t('没有找到相关文档')}</p>
          ) : (
            <ul ref={list} aria-label={t('搜索文档')} className="max-h-[60vh] overflow-y-auto p-2" role="listbox">
              {current?.status === 'done' && !current.hits.length && <li aria-hidden="true" className="px-3 py-2 text-xs text-muted">{t('全文中没有找到相关内容')}</li>}
              {searchingText && !rows.length && <li aria-hidden="true" className="px-3 py-6 text-center text-sm text-muted">{t('正在搜索正文…')}</li>}
              {rows.map((row, position) => {
                const selected = position === index;
                const rowClass = `flex w-full items-start gap-3 rounded-xl px-3 py-2.5 text-start transition-colors ${selected ? 'bg-default' : 'hover:bg-default/60'}`;
                const heading = (key: string, label: string) => <li key={key} aria-hidden="true" className="px-3 pb-1 pt-2 text-xs font-medium text-muted">{label}</li>;
                if (row.kind === 'deep') {
                  const shortcut = position === 0 ? '↵' : /Mac|iPhone|iPad/.test(navigator.platform) ? '⌘↵' : 'Ctrl ↵';
                  return [
                    position > 0 && <li key="deep-sep" aria-hidden="true" className="my-1 border-t border-separator" />,
                    <li key="deep" aria-selected={selected} role="option">
                      <button className={rowClass} type="button" onClick={() => choose(row)} onMouseEnter={() => setIndex(position)}>
                        {current?.status === 'loading' ? <Matrix className="mt-0.5 text-base" /> : <Magnifier className="mt-0.5 size-4 shrink-0" />}
                        <span className="min-w-0">
                          <span className="block truncate text-sm font-medium text-foreground">{current?.status === 'loading' ? t('正在检索全文…') : `${t('检索全文')}：${trimmed}`}</span>
                          {current?.status === 'error' && <span className="block text-xs text-danger">{current.message}</span>}
                        </span>
                        {current?.status !== 'loading' && <kbd className="ms-auto hidden shrink-0 rounded-md border border-border px-1.5 font-sans text-xs leading-5 text-muted sm:block">{shortcut}</kbd>}
                      </button>
                    </li>,
                  ];
                }
                if (row.kind === 'passage') {
                  return [
                    position === firstPassage && heading('passages', t('全文检索')),
                    <li key={`p${position}`} aria-selected={selected} role="option">
                      <a className={rowClass} href={row.hit.href} onClick={(event) => { event.preventDefault(); choose(row); }} onMouseEnter={() => setIndex(position)}>
                        <FileText className="mt-0.5 size-4 shrink-0" />
                        <span className="min-w-0">
                          <span className="block truncate text-sm font-medium text-foreground">{row.hit.title}</span>
                          {row.hit.excerpt && <span className="mt-0.5 line-clamp-2 text-xs leading-5 text-muted">{row.hit.excerpt}</span>}
                        </span>
                      </a>
                    </li>,
                  ];
                }
                if (row.kind === 'text') {
                  const { node, trail, before, match, after } = row.hit;
                  return [
                    position === firstText && heading('text', t('正文匹配')),
                    <li key={`t${node.documentId}`} aria-selected={selected} role="option">
                      <a className={rowClass} href={node.canonicalPath} onClick={(event) => { event.preventDefault(); choose(row); }} onMouseEnter={() => setIndex(position)}>
                        <FileText className="mt-0.5 size-4 shrink-0 text-muted" />
                        <span className="min-w-0">
                          <span className="block truncate text-sm font-medium text-foreground">{node.title}</span>
                          {trail && <span className="block truncate text-xs text-muted">{trail}</span>}
                          <span className="mt-0.5 line-clamp-2 text-xs leading-5 text-muted">{before}<mark className="rounded-sm bg-warning/25 px-0.5 text-foreground">{match}</mark>{after}</span>
                        </span>
                      </a>
                    </li>,
                  ];
                }
                const hit = row.hit;
                return [
                  position === firstTitle && (firstPassage >= 0 || firstText >= 0) && heading('titles', t('标题匹配')),
                  <li key={hit.node.documentId} aria-selected={selected} role="option">
                    <a className={rowClass} href={hit.node.canonicalPath} onClick={(event) => { event.preventDefault(); choose(row); }} onMouseEnter={() => setIndex(position)}>
                      <FileText className="mt-0.5 size-4 shrink-0 text-muted" />
                      <span className="min-w-0">
                        <span className="block truncate text-sm font-medium text-foreground">{hit.node.title}</span>
                        {hit.trail && <span className="block truncate text-xs text-muted">{hit.trail}</span>}
                        {hit.node.seoDescription && <span className="mt-0.5 line-clamp-1 text-xs text-muted">{hit.node.seoDescription}</span>}
                      </span>
                    </a>
                  </li>,
                ];
              })}
            </ul>
          )}
      </div>
    </Dialog>
  );
}
