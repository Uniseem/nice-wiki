import type { Config, Language, Translate } from './islands';
import { mountAnnotations } from '@ui/annotation-layer';

// 不需要 React 的小增强：都作用在服务端已经输出的 HTML 上，脚本失败也不影响阅读。

const copyIcon = '<svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linejoin="round"><rect x="5.25" y="5.25" width="8.5" height="8.5" rx="1.75"/><path d="M10.75 5.25V3.5a1.75 1.75 0 0 0-1.75-1.75H3.5A1.75 1.75 0 0 0 1.75 3.5V9c0 .97.78 1.75 1.75 1.75h1.75"/></svg>';
const checkIcon = '<svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"><path d="m3 8.5 3.2 3L13 4.5"/></svg>';

// 代码块右上角的复制按钮。
function codeCopy(t: Translate) {
  document.querySelectorAll<HTMLElement>('#nw-content .code-block').forEach((block) => {
    const button = document.createElement('button');
    button.type = 'button';
    button.className = 'nw-copy button button--tertiary button--sm button--icon-only';
    button.setAttribute('aria-label', t('复制代码'));
    button.innerHTML = copyIcon;
    button.addEventListener('click', async () => {
      try {
        await navigator.clipboard.writeText(block.querySelector('pre')?.innerText ?? '');
        button.innerHTML = checkIcon;
        button.setAttribute('data-copied', '');
        button.setAttribute('aria-label', t('已复制'));
        setTimeout(() => { button.innerHTML = copyIcon; button.removeAttribute('data-copied'); button.setAttribute('aria-label', t('复制代码')); }, 2000);
      } catch { /* 剪贴板不可用时什么也不做 */ }
    });
    block.append(button);
  });
}

function readingEffects(t: Translate) {
  for (const block of document.querySelectorAll<HTMLElement>('#nw-content .code-block')) {
    const code = block.querySelector('pre');
    if (!code || (code.textContent?.split('\n').length ?? 0) < 18) continue;
    const toggle = document.createElement('button');
    toggle.type = 'button';
    toggle.className = 'nw-code-toggle button button--ghost button--sm';
    const setExpanded = (expanded: boolean) => {
      block.toggleAttribute('data-compact', !expanded);
      toggle.textContent = t(expanded ? '收起代码' : '展开代码');
      toggle.setAttribute('aria-expanded', String(expanded));
    };
    setExpanded(false);
    toggle.addEventListener('click', () => setExpanded(block.hasAttribute('data-compact')));
    block.append(toggle);
  }

  for (const image of document.querySelectorAll<HTMLImageElement>('#nw-content figure > img')) {
    const open = document.createElement('button');
    open.type = 'button';
    open.className = 'nw-image-zoom button button--secondary button--sm';
    open.textContent = t('放大');
    const zoom = () => {
      const dialog = document.createElement('dialog');
      dialog.className = 'nw-reading-lightbox';
      dialog.setAttribute('aria-label', image.alt || t('放大'));
      const close = document.createElement('button');
      close.type = 'button';
      close.className = 'button button--secondary button--sm';
      close.textContent = t('关闭');
      close.addEventListener('click', () => dialog.close());
      const full = document.createElement('img');
      full.alt = image.alt;
      full.src = image.currentSrc || image.src;
      dialog.append(close, full);
      dialog.addEventListener('click', (event) => { if (event.target === dialog) dialog.close(); });
      dialog.addEventListener('close', () => { dialog.remove(); open.focus(); }, { once: true });
      document.body.append(dialog);
      dialog.showModal();
    };
    open.addEventListener('click', zoom);
    image.addEventListener('click', zoom);
    // 按钮贴着图片右上角，而不是整栏的右边：图片包一层和图片一样宽的框，显示宽度挪到框上。
    const frame = document.createElement('span');
    frame.className = 'nw-zoomable';
    frame.style.maxWidth = image.style.maxWidth || '100%';
    image.style.maxWidth = '100%';
    image.replaceWith(frame);
    frame.append(image, open);
  }
}

const linkIcon = '<svg viewBox="0 0 16 16" fill="currentColor" aria-hidden="true"><path d="M9.5 4h1a4 4 0 0 1 .2 8h-1.2a.5.5 0 0 1-.09-1h1.09a3 3 0 0 0 .18-6H9.5a.5.5 0 0 1-.09-1zm-4 0h1a.5.5 0 0 1 .09 1H5.5a3 3 0 0 0-.18 6H6.5a.5.5 0 0 1 .09 1H5.5a4 4 0 0 1-.2-8zm0 3.5h5a.5.5 0 0 1 .09 1H5.5a.5.5 0 0 1-.09-1z"/></svg>';

// 标题旁的锚点：点击定位到该节并顺手把完整链接复制进剪贴板。
function headingAnchors(t: Translate) {
  document.querySelectorAll<HTMLElement>('#nw-content :is(h2, h3, h4)[id]').forEach((heading) => {
    const anchor = document.createElement('a');
    anchor.className = 'nw-anchor';
    anchor.href = `#${heading.id}`;
    anchor.innerHTML = linkIcon;
    anchor.title = t('复制链接');
    anchor.setAttribute('aria-label', t('复制链接'));
    let timer = 0;
    anchor.addEventListener('click', () => {
      const url = new URL(`#${heading.id}`, location.href).toString();
      void navigator.clipboard?.writeText(url).then(() => {
        window.clearTimeout(timer);
        anchor.innerHTML = checkIcon;
        anchor.title = t('已复制');
        anchor.setAttribute('aria-label', t('已复制'));
        timer = window.setTimeout(() => {
          anchor.innerHTML = linkIcon;
          anchor.title = t('复制链接');
          anchor.setAttribute('aria-label', t('复制链接'));
        }, 1600);
      }).catch(() => {});
    });
    heading.append(anchor);
  });
  document.querySelectorAll<HTMLDetailsElement>('details.nw-toc-mobile').forEach((details) => {
    details.querySelectorAll('a[href^="#"]').forEach((link) => {
      link.addEventListener('click', () => { details.open = false; });
    });
  });
}

// 本页目录：只常显最高一级标题（通常是 ##），下级标题只在所属一级小节是当前小节时展开，读到哪节自动展开哪节；
// 当前项由玻璃高亮块滑过去。当前小节的判定参照 Docusaurus 等文档站：跳转后标题停在页头下方那条线上
// （页面的 scroll-padding-top），线以下第一个标题进入视口上部三分之一就算读到它，否则仍是线以上的最后一个标题；
// 滚到页面底部时取最后一节。点目录时立即高亮被点的项，平滑滚动停下前不按滚动位置改判。
// 目录比屏幕长时，目录自己滚动让当前项保持在中间附近（只滚目录这一栏，不动页面）。返回清理函数，站内换页时先清掉上一页的监听。
function tocSpy(): () => void {
  const nav = document.querySelector<HTMLElement>('[data-toc]');
  const links = nav ? Array.from(nav.querySelectorAll<HTMLAnchorElement>('a[href^="#"]')) : [];
  if (!nav || !links.length) return () => {};
  const pill = nav.querySelector<HTMLElement>('.nw-toc-pill');
  const level = (link: HTMLAnchorElement) => Number(link.dataset.level) || 2;
  const top = Math.min(...links.map(level));
  // 每个下级项归属它前面最近的一级标题；排在第一个一级标题之前的下级项没有归属，始终显示。
  type Item = { link: HTMLAnchorElement; group?: HTMLAnchorElement; target: HTMLElement };
  let group: HTMLAnchorElement | undefined;
  const items: Item[] = [];
  for (const link of links) {
    const head = level(link) === top;
    if (head) group = link;
    const target = document.getElementById(decodeURIComponent(link.hash.slice(1)));
    if (target) items.push({ link, group: head ? undefined : group, target });
  }
  if (!items.length) return () => {};
  let current: HTMLAnchorElement | undefined;
  let open: HTMLAnchorElement | undefined;
  const show = (item: Item, instant: boolean) => {
    if (item.link === current && !instant) return;
    current = item.link;
    const expand = item.group ?? item.link;
    if (expand !== open || instant) {
      open = expand;
      for (const other of items) {
        const visible = !other.group || other.group === open;
        if (visible && other.link.hidden && !instant) other.link.classList.add('nw-toc-in');
        other.link.hidden = !visible;
      }
    }
    links.forEach((link) => link.toggleAttribute('data-active', link === current));
    if (pill) {
      pill.style.transform = `translateY(${current.offsetTop}px)`;
      pill.style.height = `${current.offsetHeight}px`;
      pill.style.insetInlineStart = getComputedStyle(current).marginInlineStart;
      pill.style.opacity = '1';
    }
    const start = current.offsetTop;
    const end = start + current.offsetHeight;
    if (start < nav.scrollTop + 32 || end > nav.scrollTop + nav.clientHeight - 32) {
      nav.scrollTo({ top: start - (nav.clientHeight - current.offsetHeight) / 2, behavior: instant ? 'instant' : 'smooth' });
    }
  };
  let frame = 0;
  const update = (instant = false) => {
    frame = 0;
    const line = parseFloat(getComputedStyle(document.documentElement).scrollPaddingTop) || 0;
    const reach = line + (window.innerHeight - line) / 3;
    let active = items[0];
    if (window.innerHeight + window.scrollY >= document.documentElement.scrollHeight - 4) active = items[items.length - 1];
    else for (const item of items) {
      const y = item.target.getBoundingClientRect().top;
      // 留 8 像素余量：跳转停下的位置可能有一两像素误差。
      if (y < line - 8) { active = item; continue; }
      if (y <= reach) active = item;
      break;
    }
    show(active, instant);
  };
  // 点目录：立即高亮；滚动持续时一直锁定，停下 150 毫秒后解锁（没有触发滚动时 1 秒后解锁），之后再按滚动位置判定。
  let locked = false;
  let settle = 0;
  const unlock = (delay: number) => { window.clearTimeout(settle); settle = window.setTimeout(() => { locked = false; }, delay); };
  const click = (event: MouseEvent) => {
    const link = (event.target as Element | null)?.closest('a');
    const item = items.find((candidate) => candidate.link === link);
    if (!item) return;
    locked = true;
    unlock(1000);
    show(item, false);
  };
  const scroll = () => {
    if (locked) unlock(150);
    else if (!frame) frame = requestAnimationFrame(() => update());
  };
  const resize = () => update(true);
  // 第一次定位不要动画，高亮块直接出现在当前项上。
  if (pill) pill.style.transition = 'none';
  update(true);
  requestAnimationFrame(() => { if (pill) pill.style.transition = ''; });
  nav.addEventListener('click', click);
  window.addEventListener('scroll', scroll, { passive: true });
  window.addEventListener('resize', resize);
  return () => {
    cancelAnimationFrame(frame);
    window.clearTimeout(settle);
    nav.removeEventListener('click', click);
    window.removeEventListener('scroll', scroll);
    window.removeEventListener('resize', resize);
  };
}

// 文档树里的当前项不在左栏可视范围内时，把左栏滚到它（只滚左栏）。
export function revealCurrent(behavior: ScrollBehavior = 'instant') {
  const item = document.querySelector<HTMLElement>('#nw-tree .nw-current');
  const box = item?.closest<HTMLElement>('.nw-sidebar');
  if (!item || !box) return;
  const top = item.getBoundingClientRect().top - box.getBoundingClientRect().top + box.scrollTop;
  if (top < box.scrollTop + 16 || top + item.offsetHeight > box.scrollTop + box.clientHeight - 16) {
    box.scrollTo({ top: top - box.clientHeight / 3, behavior });
  }
}

// 复制整页 Markdown。
function copyMarkdown(t: Translate) {
  const button = document.querySelector<HTMLButtonElement>('[data-copy-markdown]');
  const link = document.querySelector<HTMLAnchorElement>('[data-markdown]');
  if (!button || !link) return;
  const label = button.querySelector('span');
  button.addEventListener('click', async () => {
    try {
      const response = await fetch(link.href, { cache: 'no-store' });
      if (!response.ok) throw new Error();
      await navigator.clipboard.writeText(await response.text());
      if (label) label.textContent = t('已复制');
      setTimeout(() => { if (label) label.textContent = t('复制为 Markdown'); }, 2000);
    } catch {
      if (label) label.textContent = t('复制失败，请打开 Markdown 版本');
    }
  });
}

const pencilIcon = '<svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linejoin="round"><path d="M10.5 2.5 13.5 5.5 5.5 13.5H2.5V10.5Z"/><path d="m9 4 3 3"/></svg>';

// 本浏览器登录过后台、并且能编辑文档时，页尾多一个“编辑此页”：读着读着发现错字可以直接去改。
// 只看后台存在本地的授权项，不为普通访客多发请求；会话过期时后台会先要求登录。
function editLink(t: Translate) {
  const tools = document.querySelector<HTMLElement>('[data-page-tools]');
  const documentId = tools?.dataset.pageTools;
  if (!tools || !documentId || tools.querySelector('[data-edit-page]')) return;
  let grants: string[] = [];
  try { grants = JSON.parse(localStorage.getItem('nw_grants') || '[]') as string[]; } catch { /* 隐私模式 */ }
  if (!grants.includes('content.edit')) return;
  const link = document.createElement('a');
  link.className = 'button button--ghost button--sm';
  link.href = `/admin/content?doc=${encodeURIComponent(documentId)}`;
  link.setAttribute('data-edit-page', '');
  link.innerHTML = pencilIcon;
  link.append(t('编辑此页'));
  tools.querySelector('[data-copy-markdown]')?.after(link);
}

// 窄屏页头“链接”折叠菜单：点空白处、点菜单内链接或按 Escape 时自动收起。
function headerMenus() {
  document.addEventListener('click', (event) => {
    const target = event.target as Element | null;
    document.querySelectorAll<HTMLDetailsElement>('details.nw-home-links-menu[open]').forEach((menu) => {
      if (!target || !menu.contains(target) || target.closest('nav a')) menu.open = false;
    });
  });
  document.addEventListener('keydown', (event) => {
    if (event.key !== 'Escape') return;
    document.querySelectorAll<HTMLDetailsElement>('details.nw-home-links-menu[open]').forEach((menu) => {
      menu.open = false;
      menu.querySelector('summary')?.focus();
    });
  });
}

// 公告横幅的关闭按钮：关闭状态只记在本机。
function announcement() {
  document.querySelectorAll<HTMLElement>('[data-dismiss-announcement]').forEach((button) => {
    button.addEventListener('click', () => {
      const bar = button.closest<HTMLElement>('[data-announcement]');
      if (!bar) return;
      bar.hidden = true;
      try { localStorage.setItem(`announcement:${bar.dataset.announcement}`, 'closed'); } catch { /* 隐私模式 */ }
    });
  });
}

// 平台视频：点击后才加载第三方播放器。
function embeds(t: Translate) {
  document.querySelectorAll<HTMLButtonElement>('[data-embed]').forEach((button) => {
    button.className = 'button button--secondary button--sm';
    button.addEventListener('click', () => {
      const frame = document.createElement('iframe');
      frame.src = button.dataset.embed ?? '';
      frame.title = button.dataset.title || t('视频播放器');
      frame.allowFullscreen = true;
      frame.referrerPolicy = 'no-referrer';
      frame.setAttribute('sandbox', 'allow-scripts allow-same-origin allow-presentation');
      button.closest('figure')?.querySelector('img')?.remove();
      button.replaceWith(frame);
    });
  });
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
    beaconId: crypto.randomUUID().split('-').join(''), documentId, locale: document.body.dataset.locale, eventType: 'page-view', status: 200,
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

// 规则给出的建议：页首一条可关闭的提示，绝不自动跳转。
export function languageHint(target: Language, t: Translate) {
  let name = target.label;
  try { name = new Intl.DisplayNames([target.tag], { type: 'language' }).of(target.tag) ?? name; } catch { /* 用服务端名字 */ }
  const bar = document.createElement('div');
  bar.setAttribute('role', 'note');
  bar.className = 'nw-lang-hint flex items-center justify-center gap-3 border-b border-separator bg-surface-secondary px-4 py-2 text-sm';
  // 用目标语言自己的写法显示语言名，偏好该语言的访客一眼能认出来。
  const link = document.createElement('a');
  link.href = target.href;
  link.lang = target.tag;
  link.addEventListener('click', () => rememberLanguage(target.tag));
  link.className = 'inline-flex items-center gap-1.5 font-medium text-accent hover:underline';
  link.innerHTML = '<svg aria-hidden="true" class="size-4" fill="none" stroke="currentColor" stroke-width="1.6" viewBox="0 0 24 24"><circle cx="12" cy="12" r="9"/><path d="M3 12h18M12 3c2.5 2.7 3.8 5.7 3.8 9s-1.3 6.3-3.8 9c-2.5-2.7-3.8-5.7-3.8-9S9.5 5.7 12 3z"/></svg>';
  link.append(`${name} →`);
  const close = document.createElement('button');
  close.type = 'button';
  close.className = 'button button--ghost button--sm button--icon-only';
  const closeLabel = t('关闭');
  close.setAttribute('aria-label', closeLabel);
  close.title = closeLabel;
  close.textContent = '×';
  close.addEventListener('click', () => { try { sessionStorage.setItem('nw-lang-hint', '1'); } catch { /* 隐私模式 */ } bar.remove(); });
  bar.append(link, close);
  document.body.prepend(bar);
}

// 每一页正文上的增强：首次加载和站内无刷新跳转换页后都要跑一遍。
let stopTocSpy = () => {};
let stopAnnotations = () => {};
export function enhancePage(t: Translate, from?: { referrer: string; elapsedMs: number }) {
  stopTocSpy();
  stopAnnotations();
  const content = document.getElementById('nw-content');
  if (content?.querySelector('[data-mark]')) stopAnnotations = mountAnnotations(content);
  codeCopy(t);
  readingEffects(t);
  headingAnchors(t);
  stopTocSpy = tocSpy();
  copyMarkdown(t);
  editLink(t);
  embeds(t);
  math();
  revealCurrent(from ? 'smooth' : 'instant');
  beacon(from);
}

// 长文读到下面时，左下角给一个“回到顶部”（右下角留给 AI 问答）；只在正文页、滚过两屏后出现。
function toTop(t: Translate) {
  const button = document.createElement('button');
  button.type = 'button';
  button.className = 'nw-to-top button button--secondary button--sm button--icon-only';
  button.setAttribute('aria-label', t('回到顶部'));
  button.title = t('回到顶部');
  button.innerHTML = '<svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"><path d="M8 13V3M3.5 7.5 8 3l4.5 4.5"/></svg>';
  button.hidden = true;
  button.addEventListener('click', () => {
    window.scrollTo({ top: 0, behavior: matchMedia('(prefers-reduced-motion: reduce)').matches ? 'instant' : 'smooth' });
    document.querySelector<HTMLElement>('#nw-main h1')?.focus({ preventScroll: true });
  });
  document.body.append(button);
  let frame = 0;
  const update = () => {
    frame = 0;
    button.hidden = !document.getElementById('nw-content') || window.scrollY < window.innerHeight * 2;
  };
  addEventListener('scroll', () => { frame ||= requestAnimationFrame(update); }, { passive: true });
  addEventListener('nw:navigate', () => requestAnimationFrame(update));
}

export function enhance(t: Translate) {
  headerMenus();
  announcement();
  toTop(t);
  enhancePage(t);
}
