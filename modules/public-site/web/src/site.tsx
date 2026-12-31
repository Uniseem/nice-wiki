import { configureKit } from '@ui/kit';
import { KitProvider } from '@ui/kit/provider';
import { installExternalLinks } from '@ui/links';
import { preloadQa, QaFloating, QaInline } from '@modules/qa/web/src/island';
import { lazy, Suspense, useEffect, useState, type ReactNode } from 'react';
import { createPortal } from 'react-dom';
import { createRoot } from 'react-dom/client';
import { enhanceBackdrop } from './backdrop';
import { ContentControls, ToTop } from './content-controls';
import { Announcement, type AnnouncementData, DocBreadcrumb, DocFooter, DocNotice, DocToc, DocTree, LanguageHint, MobileToc } from './doc-chrome';
import { enhance, revealCurrent, suggestLanguage } from './enhance';
import { Home } from './home';
import { HeaderActions, LanguageSuggestion, type Config, type Language } from './islands';
import { startNavigation } from './navigate';
import './site.css';

// 公开页的交互岛：页面由 Go 完整输出（无脚本时也能读、能点），这里用一个 React 根，通过 portal 把页头、公告、文档树、
// 面包屑、本页目录、上一篇 / 下一篇、首页卡片、正文小控件和问答区都换成 Fluent 2 原生组件，它们之间因此能共享状态。
// 抽屉类部件（问答面板、窄屏文档树、搜索）第一次打开时才下载。
// 文档页之间站内跳转不刷新页面（navigate.ts），换页后新页面的配置经 nw:navigate 事件传进来。

const readConfig = (): Config => {
  try { return JSON.parse(document.getElementById('nw-islands')?.dataset.config ?? '{}') as Config; } catch { return {} as Config; }
};
// 公告由服务端输出成普通文字和链接（无脚本时也能看到），这里读出来交给 Fluent MessageBar；访客关过的不再显示。
const readAnnouncement = (): AnnouncementData | null => {
  const bar = document.querySelector<HTMLElement>('#nw-announcement [data-announcement]');
  if (!bar || bar.hidden) return null;
  const link = bar.querySelector('a');
  return {
    id: bar.dataset.announcement ?? '', text: bar.querySelector('span')?.textContent ?? '',
    link: link ? { href: link.href, label: link.textContent ?? '', external: link.target === '_blank' } : undefined,
  };
};
const initialConfig: Config = { ...readConfig(), announcement: readAnnouncement() };
// 站内跳转只在同语言的页面之间发生，界面文字不随换页变化。
const t = (key: string) => initialConfig.ui?.[key] ?? key;
configureKit({ translate: t });
// 当前文档页的标题（问答窗口里提示 AI 正在读哪一页）；首页、问答页等没有文档时为空。
const pageTitle = (config: Config) => (config.documentId ? config.doc?.title || document.querySelector('main h1')?.textContent?.trim() || undefined : undefined);
const loadNav = () => import('./nav-drawer');
const MobileNav = lazy(loadNav);
const loadSearch = () => import('./search');
const Search = lazy(loadSearch);

// 页面上的挂载点：服务端在这些位置输出的退路内容由 React 接管时清掉。
type MountKey = 'header' | 'ask' | 'announcement' | 'tree' | 'crumbs' | 'notice' | 'tocMobile' | 'footer' | 'toc' | 'home';
type Mounts = Record<MountKey, HTMLElement | null>;
const ids: Record<MountKey, string> = {
  header: 'nw-header', ask: 'nw-ask', announcement: 'nw-announcement', tree: 'nw-tree', crumbs: 'nw-crumbs', notice: 'nw-notice',
  tocMobile: 'nw-toc-mobile', footer: 'nw-doc-footer', toc: 'nw-toc', home: 'nw-home',
};
// 换页时正文区（面包屑、提示、目录、页尾）整块换成新页面的 HTML，这些挂载点要重新接管。
const pageMounts: MountKey[] = ['crumbs', 'notice', 'tocMobile', 'footer', 'toc'];
function takeMounts(keys = Object.keys(ids) as MountKey[]): Partial<Mounts> {
  const mounts: Partial<Mounts> = {};
  for (const key of keys) {
    const node = document.getElementById(ids[key]);
    node?.replaceChildren();
    mounts[key] = node;
  }
  return mounts;
}

function Portal({ into, children }: { into: HTMLElement | null; children: ReactNode }) {
  return into ? createPortal(<KitProvider>{children}</KitProvider>, into) : null;
}

function Islands({ initialMounts }: { initialMounts: Mounts }) {
  const [config, setConfig] = useState(initialConfig);
  const [mounts, setMounts] = useState(initialMounts);
  const [askOpen, setAskOpen] = useState(false);
  const [navOpen, setNavOpen] = useState(false);
  const [navUsed, setNavUsed] = useState(false);
  const [suggested, setSuggested] = useState<Language | null>(null);
  const [hint, setHint] = useState<Language | null>(null);
  const [searchOpen, setSearchOpen] = useState(false);
  const [searchUsed, setSearchUsed] = useState(false);
  if (navOpen && !navUsed) setNavUsed(true);
  if (searchOpen && !searchUsed) setSearchUsed(true);
  const doc = config.doc;
  const tree = doc?.tree ?? [];

  // 站内换页：换上新页面的配置并接管新正文里的挂载点，关掉文档树抽屉和搜索；问答面板保持打开。
  useEffect(() => {
    const onNavigate = (event: Event) => {
      setMounts((current) => ({ ...current, ...takeMounts(pageMounts) }));
      setConfig({ ...initialConfig, ...(event as CustomEvent<Config>).detail });
      setNavOpen(false);
      setSearchOpen(false);
    };
    window.addEventListener('nw:navigate', onNavigate);
    return () => window.removeEventListener('nw:navigate', onNavigate);
  }, []);

  // 文档树里的当前项滚进左栏可视范围。
  useEffect(() => { requestAnimationFrame(() => revealCurrent(config === initialConfig ? 'instant' : 'smooth')); }, [config]);

  // ⌘K / Ctrl+K 打开快速搜索（常见文档站的习惯）。
  useEffect(() => {
    const onKey = (event: KeyboardEvent) => {
      if ((event.metaKey || event.ctrlKey) && !event.altKey && event.key.toLowerCase() === 'k') { event.preventDefault(); setSearchOpen(true); }
    };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, []);

  // 语言建议：决策模型判断的用居中弹窗，规则判断的用页首提示条。
  useEffect(() => {
    void suggestLanguage(initialConfig).then((result) => {
      if (result?.reason === 'model') setSuggested(result.language);
      else if (result) setHint(result.language);
    });
  }, []);

  const onAsk = () => {
    if (mounts.ask) mounts.ask.querySelector<HTMLElement>('[contenteditable="true"], textarea')?.focus();
    else setAskOpen(true);
  };
  const openSearch = () => setSearchOpen(true);
  const preloadSearch = () => { void loadSearch(); };

  return (
    <>
      <Portal into={mounts.header}>
        <HeaderActions config={config} t={t} onAsk={onAsk} onAskIntent={mounts.ask ? undefined : preloadQa} onSearch={openSearch} onSearchIntent={preloadSearch}
          onOpenNav={tree.length ? () => setNavOpen(true) : undefined} onNavIntent={() => { void loadNav(); }} />
      </Portal>
      <Portal into={mounts.announcement}>
        {hint && <LanguageHint target={hint} t={t} onClose={() => setHint(null)} />}
        {config.announcement && <Announcement data={config.announcement} t={t} />}
      </Portal>
      {tree.length > 0 && <Portal into={mounts.tree}><DocTree nodes={tree} t={t} /></Portal>}
      {doc?.breadcrumbs && <Portal into={mounts.crumbs}><DocBreadcrumb crumbs={doc.breadcrumbs} t={t} /></Portal>}
      {doc?.untranslated && <Portal into={mounts.notice}><DocNotice t={t} /></Portal>}
      {doc?.toc?.length ? <Portal into={mounts.tocMobile}><MobileToc items={doc.toc} t={t} /></Portal> : null}
      {doc?.toc?.length ? <Portal into={mounts.toc}><DocToc items={doc.toc} t={t} /></Portal> : null}
      {doc && config.kind === 'doc' && <Portal into={mounts.footer}><DocFooter doc={doc} t={t} /></Portal>}
      {config.home && <Portal into={mounts.home}><Home data={config.home} t={t} onSearch={openSearch} onSearchIntent={preloadSearch} /></Portal>}
      <ContentControls page={config} t={t} />
      {config.kind === 'doc' && <ToTop t={t} />}
      {searchUsed && <Suspense fallback={null}><Search deep={config.aiEnabled && config.indexingEnabled !== false} locale={config.locale || document.documentElement.lang} open={searchOpen} t={t} onOpenChange={setSearchOpen} /></Suspense>}
      {navUsed && <Suspense fallback={null}><MobileNav open={navOpen} t={t} tree={tree} onOpenChange={setNavOpen} /></Suspense>}
      {config.aiEnabled && !mounts.ask && config.kind !== 'home' && <QaFloating documentId={config.documentId || undefined} locale={config.locale} open={askOpen} pageTitle={pageTitle(config)} t={t} onOpenChange={setAskOpen} />}
      {config.aiEnabled && <Portal into={mounts.ask}><QaInline locale={config.locale} t={t} welcome={config.welcome} /></Portal>}
      {suggested && <LanguageSuggestion config={config} t={t} target={suggested} onClose={() => setSuggested(null)} />}
    </>
  );
}

const host = document.createElement('div');
host.id = 'nw-qa-root';
document.body.append(host);
const root = createRoot(host);
let generation = 0;
const mount = () => {
  generation += 1;
  root.render(<KitProvider><Islands key={generation} initialMounts={takeMounts() as Mounts} /></KitProvider>);
};
mount();
// 页内换成问答页时（nw:page），交互岛重新接管新的页头和问答区。
window.addEventListener('nw:page', mount);
enhance();
enhanceBackdrop();
installExternalLinks();
startNavigation();
