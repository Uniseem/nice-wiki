import { newKey } from '@ui/key';
import type { Config, Language } from './islands';
import { mountAnnotations } from '@ui/annotation-layer';

// 不需要界面的小增强：批注、公式、访问信标、语言建议；都作用在服务端已经输出的 HTML 上，脚本失败也不影响阅读。

// 文档树里的当前项不在左栏可视范围内时，把左栏滚到它（只滚左栏）。
export function revealCurrent(behavior: ScrollBehavior = 'instant') {
  const item = document.querySelector<HTMLElement>('#nw-tree [aria-current="page"]')?.closest<HTMLElement>('[role="treeitem"]');
  const box = item?.closest<HTMLElement>('.nw-sidebar');
  if (!item || !box) return;
  const top = item.getBoundingClientRect().top - box.getBoundingClientRect().top + box.scrollTop;
  if (top < box.scrollTop + 16 || top + item.offsetHeight > box.scrollTop + box.clientHeight - 16) {
    box.scrollTo({ top: top - box.clientHeight / 3, behavior });
  }
}

// 公式：页面里有公式时才加载 KaTeX（整个标签页只加载一次）；失败时保留 LaTeX 源码。
type Katex = { render(source: string, element: HTMLElement, options: object): void };
let katex: Promise<Katex | undefined> | undefined;
function math() {
  const nodes = document.querySelectorAll<HTMLElement>('.math-source');
  if (!nodes.length) return;
  katex ??= new Promise((resolve) => {
    const style = document.createElement('link');
    style.rel = 'stylesheet';
    style.href = '/_site/katex/katex.min.css';
    document.head.append(style);
    const script = document.createElement('script');
    script.src = '/_site/katex/katex.min.js';
    script.onload = () => resolve((window as unknown as { katex?: Katex }).katex);
    script.onerror = () => resolve(undefined);
    document.head.append(script);
  });
  void katex.then((engine) => {
    nodes.forEach((node) => { try { engine?.render(node.textContent ?? '', node, { displayMode: node.tagName === 'DIV', throwOnError: false }); } catch { /* 保留源码 */ } });
  });
}

// 访问统计信标：只报文档、语言、来源域名，不报完整地址。站内无刷新跳转时来源是本站，耗时是这次换页用的时间。
function beacon(from?: { referrer: string; elapsedMs: number }) {
  const documentId = document.body.dataset.doc || 'home';
  let referrer = from?.referrer ?? '';
  if (!from) try { referrer = new URL(document.referrer).hostname; } catch { /* 无来源 */ }
  if (/^[0-9.]+$/.test(referrer) || referrer.includes(':')) referrer = '';
  const payload = {
    beaconId: newKey(), documentId, locale: document.body.dataset.locale, eventType: 'page-view', status: 200,
    elapsedMs: Math.min(60000, Math.round(from?.elapsedMs ?? performance.now())), referrerDomain: referrer, userAgent: navigator.userAgent.slice(0, 1000),
  };
  fetch('/v1/beacons', { method: 'POST', keepalive: true, headers: { 'Content-Type': 'application/json', 'Idempotency-Key': payload.beaconId }, body: JSON.stringify(payload) }).catch(() => {});
}

// 访客自己选的语言记在 lang cookie（一年）：之后打开根路径按它跳转，不再按浏览器语言。
export function rememberLanguage(tag: string) {
  document.cookie = `lang=${encodeURIComponent(tag)}; path=/; max-age=31536000; samesite=lax`;
}

type Suggestion = { language: Language; reason: string };

// 问服务端要语言建议：访客选过语言（有 lang cookie）、本会话关过提示或站点只有一种语言时不问；结果在本会话内复用。
export async function suggestLanguage(config: Config): Promise<Suggestion | null> {
  const languages = config.languages ?? [];
  if (languages.length < 2 || /(?:^|;\s*)lang=/.test(document.cookie)) return null;
  const key = `nw-lang-suggest:${config.locale}`;
  let result: { suggestedLanguage?: string; reason: string } | null = null;
  try {
    if (sessionStorage.getItem('nw-lang-hint')) return null;
    result = JSON.parse(sessionStorage.getItem(key) ?? 'null');
  } catch { return null; }
  if (!result) {
    try {
      const response = await fetch('/v1/language-suggestions', {
        method: 'POST', headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          browserLanguages: [...(navigator.languages ?? [navigator.language])].slice(0, 10),
          timeZone: Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC', currentLanguage: config.locale, previouslyRejected: false,
        }),
      });
      if (!response.ok) return null;
      result = await response.json();
      try { sessionStorage.setItem(key, JSON.stringify(result)); } catch { /* 隐私模式 */ }
    } catch { return null; }
  }
  const wanted = result?.suggestedLanguage?.toLowerCase();
  const target = languages.find((language) => !language.current && language.tag.toLowerCase() === wanted);
  return target && result ? { language: target, reason: result.reason } : null;
}

// 每一页正文上的增强：首次加载和站内无刷新跳转换页后都要跑一遍。正文里的按钮由 content-controls.tsx 用 Fluent 渲染。
let stopAnnotations = () => {};
export function enhancePage(from?: { referrer: string; elapsedMs: number }) {
  stopAnnotations();
  const content = document.getElementById('nw-content');
  if (content?.querySelector('[data-mark]')) stopAnnotations = mountAnnotations(content);
  math();
  beacon(from);
}

export function enhance() {
  enhancePage();
}
