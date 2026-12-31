import {
  Accordion, AccordionHeader, AccordionItem, AccordionPanel, Breadcrumb, BreadcrumbButton, BreadcrumbDivider, BreadcrumbItem, Button,
  Caption1, Card, CardHeader, Link, MessageBar, MessageBarActions, MessageBarBody, Tree, TreeItem, TreeItemLayout,
  makeStyles, mergeClasses, tokens, type TreeOpenChangeData,
} from '@fluentui/react-components';
import { ArrowLeftRegular, ArrowRightRegular, CopyRegular, DismissRegular, DocumentRegular, EditRegular, GlobeRegular } from '@fluentui/react-icons';
import { Fragment, useEffect, useMemo, useRef, useState } from 'react';
import { rememberLanguage } from './enhance';
import type { Language, Translate } from './islands';

// 文档页的框架部件全部用 Fluent 2 原生组件：文档树（Tree）、面包屑（Breadcrumb）、上一篇 / 下一篇（Card）、
// 页面工具（Button）、本页目录（Link 列表 / 窄屏 Accordion）、公告与提示（MessageBar）。
// 服务端在同样的位置输出同一份链接，只在脚本加载前和不运行脚本时显示。

export type TreeNode = { title: string; url: string; current?: boolean; open?: boolean; children?: TreeNode[] };
export type Crumb = { label: string; url: string; current?: boolean };
export type TocItem = { label: string; anchor: string; level: number };
export type DocConfig = {
  tree?: TreeNode[] | null; breadcrumbs?: Crumb[] | null; toc?: TocItem[] | null; previous?: Crumb | null; next?: Crumb | null;
  markdownUrl?: string; updated?: string; updatedIso?: string; title?: string; untranslated?: boolean;
};

const useStyles = makeStyles({
  // 文档树的长标题换行，保留展开箭头与首行文字的对齐。
  treeItem: { height: 'auto', minHeight: '38px', paddingBlock: '8px', alignItems: 'flex-start', borderRadius: tokens.borderRadiusLarge },
  treeMain: { whiteSpace: 'normal', minWidth: 0 },
  treeLink: { display: 'block', whiteSpace: 'normal', overflowWrap: 'anywhere', color: tokens.colorNeutralForeground3, fontSize: tokens.fontSizeBase300, lineHeight: tokens.lineHeightBase300 },
  treeCurrent: { color: tokens.colorNeutralForeground1, fontWeight: tokens.fontWeightSemibold, ':hover': { color: tokens.colorNeutralForeground1 } },
  treeItemCurrent: { backgroundColor: tokens.colorNeutralBackground1, boxShadow: tokens.shadow4, ':hover': { backgroundColor: tokens.colorNeutralBackground1Hover } },
  crumbs: { marginBottom: tokens.spacingVerticalM },
  adjacent: { display: 'grid', gridTemplateColumns: 'repeat(2, minmax(0, 1fr))', gap: tokens.spacingHorizontalL, marginTop: tokens.spacingVerticalXXXL },
  adjacentLink: { display: 'block', color: 'inherit', textDecorationLine: 'none', borderRadius: tokens.borderRadiusMedium },
  adjacentCard: { height: '100%', overflowWrap: 'anywhere', ':hover': { backgroundColor: tokens.colorSubtleBackgroundHover } },
  next: { textAlign: 'end' },
  nextHeader: { justifyItems: 'end' },
  tools: { display: 'flex', flexWrap: 'wrap', alignItems: 'center', gap: tokens.spacingHorizontalXS, marginTop: tokens.spacingVerticalL, marginInlineStart: `calc(-1 * ${tokens.spacingHorizontalS})` },
  updated: { marginInlineStart: 'auto', color: tokens.colorNeutralForeground3 },
  tocTitle: { display: 'block', marginBottom: tokens.spacingVerticalM, color: tokens.colorNeutralForeground3, fontWeight: tokens.fontWeightSemibold, letterSpacing: '.02em' },
  tocList: { display: 'flex', flexDirection: 'column', listStyleType: 'none', margin: 0, padding: 0 },
  tocLink: {
    display: 'block', paddingBlock: '5px', paddingInline: '12px', fontSize: tokens.fontSizeBase300, lineHeight: tokens.lineHeightBase300, overflowWrap: 'anywhere',
    borderInlineStartWidth: tokens.strokeWidthThick, borderInlineStartStyle: 'solid', borderInlineStartColor: tokens.colorNeutralStroke2,
  },
  tocActive: { borderInlineStartColor: tokens.colorBrandStroke1, fontWeight: tokens.fontWeightSemibold },
  tocLevel3: { paddingInlineStart: '24px' },
  tocLevel4: { paddingInlineStart: '36px' },
  tocNav: { position: 'relative' },
  tocParent: { color: tokens.colorNeutralForeground1 },
  // 子目录收起 / 展开：高度在 0 和内容高度之间过渡（grid 0fr → 1fr）。
  tocCollapse: { display: 'grid', gridTemplateRows: '0fr', transitionProperty: 'grid-template-rows', transitionDuration: tokens.durationNormal, transitionTimingFunction: tokens.curveEasyEase,
    '@media (prefers-reduced-motion: reduce)': { transitionDuration: '0.01ms' } },
  tocCollapseOpen: { gridTemplateRows: '1fr' },
  tocCollapseInner: { minHeight: 0, overflow: 'hidden' },
  mobileToc: { marginTop: tokens.spacingVerticalL, borderRadius: tokens.borderRadiusMedium, border: `${tokens.strokeWidthThin} solid ${tokens.colorNeutralStroke2}` },
  notice: { marginTop: tokens.spacingVerticalL },
});

// 文档树：分组的展开状态由访客控制，换页时当前页所在的分组自动展开。点文字打开文档，点箭头只展开收起。
export function DocTree({ nodes, t, onNavigate }: { nodes: TreeNode[]; t: Translate; onNavigate?: () => void }) {
  const styles = useStyles();
  const wanted = useMemo(() => {
    const open: string[] = [];
    const walk = (list: TreeNode[]) => list.forEach((node) => { if (node.open && node.children?.length) open.push(node.url); if (node.children) walk(node.children); });
    walk(nodes);
    return open;
  }, [nodes]);
  const [open, setOpen] = useState(() => new Set(wanted));
  useEffect(() => setOpen((current) => new Set([...current, ...wanted])), [wanted]);
  const render = (list: TreeNode[]) => list.map((node) => (
    <TreeItem key={node.url} value={node.url} itemType={node.children?.length ? 'branch' : 'leaf'}>
      <TreeItemLayout className={mergeClasses(styles.treeItem, node.current && styles.treeItemCurrent)} main={{ className: styles.treeMain }}>
        <Link appearance="subtle" href={node.url} aria-current={node.current ? 'page' : undefined} tabIndex={-1}
          className={mergeClasses(styles.treeLink, node.current && styles.treeCurrent)} onClick={onNavigate}>{node.title}</Link>
      </TreeItemLayout>
      {node.children?.length ? <Tree>{render(node.children)}</Tree> : null}
    </TreeItem>
  ));
  return (
    <Tree aria-label={t('文档树')} openItems={open}
      onOpenChange={(event, data: TreeOpenChangeData) => {
        // 点在文字（链接）上是打开文档、按回车也是打开文档，都不改展开状态；点箭头、按左右键才展开收起。
        if (data.type === 'Enter' || (data.type === 'Click' && (event.target as Element | null)?.closest('a'))) return;
        setOpen(new Set(data.openItems as Iterable<string>));
      }}
      onKeyDown={(event) => {
        if (event.key !== 'Enter') return;
        (event.target as Element).closest('[role="treeitem"]')?.querySelector<HTMLAnchorElement>('a')?.click();
      }}>
      {render(nodes)}
    </Tree>
  );
}

export function DocBreadcrumb({ crumbs, t }: { crumbs: Crumb[]; t: Translate }) {
  const styles = useStyles();
  // 第一项是“首页”，设计稿只显示文档自己的层级。
  const items = crumbs.slice(1);
  if (!items.length) return null;
  return (
    <Breadcrumb aria-label={t('面包屑')} size="small" className={styles.crumbs}>
      {items.map((crumb, index) => (
        <Fragment key={crumb.url}>
          {index > 0 && <BreadcrumbDivider />}
          <BreadcrumbItem>
            <BreadcrumbButton as="a" href={crumb.url} current={crumb.current}>{crumb.label}</BreadcrumbButton>
          </BreadcrumbItem>
        </Fragment>
      ))}
    </Breadcrumb>
  );
}

export function DocNotice({ t }: { t: Translate }) {
  const styles = useStyles();
  return (
    <MessageBar intent="warning" className={styles.notice}>
      <MessageBarBody>{t('当前语言的译文尚未完成，部分内容显示旧译文或原文。')}</MessageBarBody>
    </MessageBar>
  );
}

export function DocFooter({ doc, t }: { doc: DocConfig; t: Translate }) {
  const styles = useStyles();
  const [copy, setCopy] = useState<'idle' | 'done' | 'failed'>('idle');
  useEffect(() => setCopy('idle'), [doc]);
  const canEdit = useMemo(() => {
    try { return (JSON.parse(localStorage.getItem('nw_grants') || '[]') as string[]).includes('content.edit'); } catch { return false; }
  }, []);
  const documentId = document.body.dataset.doc;
  const copyMarkdown = async () => {
    try {
      const response = await fetch(doc.markdownUrl!, { cache: 'no-store' });
      if (!response.ok) throw new Error();
      await navigator.clipboard.writeText(await response.text());
      setCopy('done');
      window.setTimeout(() => setCopy('idle'), 2000);
    } catch { setCopy('failed'); }
  };
  return (
    <>
      {(doc.previous || doc.next) && (
        <nav aria-label={t('相邻文档')} className={styles.adjacent}>
          {doc.previous ? (
            <a href={doc.previous.url} className={styles.adjacentLink} data-prefetch="">
              <Card appearance="outline" className={styles.adjacentCard}>
                <CardHeader header={<Caption1>{t('上一篇')}</Caption1>} description={<Link as="span"><ArrowLeftRegular aria-hidden /> {doc.previous.label}</Link>} />
              </Card>
            </a>
          ) : <span />}
          {doc.next && (
            <a href={doc.next.url} className={styles.adjacentLink} data-prefetch="">
              <Card appearance="outline" className={mergeClasses(styles.adjacentCard, styles.next)}>
                <CardHeader className={styles.nextHeader} header={<Caption1>{t('下一篇')}</Caption1>} description={<Link as="span">{doc.next.label} <ArrowRightRegular aria-hidden /></Link>} />
              </Card>
            </a>
          )}
        </nav>
      )}
      <div className={styles.tools}>
        {canEdit && documentId && <Button as="a" href={`/admin/content?doc=${encodeURIComponent(documentId)}`} appearance="transparent" size="small" icon={<EditRegular />}>{t('编辑此页')}</Button>}
        {doc.markdownUrl && <Button as="a" href={doc.markdownUrl} appearance="transparent" size="small" icon={<DocumentRegular />} data-markdown="">{t('Markdown 版本')}</Button>}
        {doc.markdownUrl && (
          <Button appearance="transparent" size="small" icon={<CopyRegular />} onClick={() => { void copyMarkdown(); }}>
            {copy === 'done' ? t('已复制') : copy === 'failed' ? t('复制失败，请打开 Markdown 版本') : t('复制为 Markdown')}
          </Button>
        )}
        {doc.updated && <Caption1 className={styles.updated}>{t('最后更新')} <time dateTime={doc.updatedIso}>{doc.updated}</time></Caption1>}
      </div>
    </>
  );
}

// 当前小节：跳转后标题停在页头下方那条线上（页面的 scroll-padding-top），线以下第一个标题进入视口上部三分之一就算读到它；
// 滚到页面底部时取最后一节。
function useActiveAnchor(items: TocItem[]) {
  const [active, setActive] = useState(items[0]?.anchor);
  useEffect(() => {
    const targets = items.map((item) => document.getElementById(item.anchor)).filter((node): node is HTMLElement => !!node);
    if (!targets.length) return;
    let frame = 0;
    const update = () => {
      frame = 0;
      const line = parseFloat(getComputedStyle(document.documentElement).scrollPaddingTop) || 0;
      const reach = line + (window.innerHeight - line) / 3;
      let current = targets[0];
      if (window.innerHeight + window.scrollY >= document.documentElement.scrollHeight - 4) current = targets[targets.length - 1];
      else for (const target of targets) {
        const y = target.getBoundingClientRect().top;
        if (y < line - 8) { current = target; continue; }
        if (y <= reach) current = target;
        break;
      }
      setActive(current.id);
    };
    const schedule = () => { if (!frame) frame = requestAnimationFrame(update); };
    update();
    window.addEventListener('scroll', schedule, { passive: true });
    window.addEventListener('resize', schedule);
    return () => { window.removeEventListener('scroll', schedule); window.removeEventListener('resize', schedule); cancelAnimationFrame(frame); };
  }, [items]);
  return [active, setActive] as const;
}

function TocLinks({ items, active, onPick }: { items: TocItem[]; active?: string; onPick: (anchor: string) => void }) {
  const styles = useStyles();
  // 缩进按本页最高一级标题算起：只有 ### 的页面不会整体缩进。
  const top = Math.min(...items.map((item) => item.level));
  return (
    <ul className={styles.tocList}>
      {items.map((item) => (
        <li key={item.anchor}>
          <Link appearance={active === item.anchor ? undefined : 'subtle'} href={`#${item.anchor}`}
            className={mergeClasses(styles.tocLink, item.level - top === 1 && styles.tocLevel3, item.level - top >= 2 && styles.tocLevel4, active === item.anchor && styles.tocActive)}
            aria-current={active === item.anchor ? 'location' : undefined} onClick={() => onPick(item.anchor)}>{item.label}</Link>
        </li>
      ))}
    </ul>
  );
}

type TocNode = { item: TocItem; children: TocNode[] };

// 把平铺的标题按级别排成树：每个标题挂在它前面最近的更高一级标题下面。
function buildToc(items: TocItem[]) {
  const roots: TocNode[] = [];
  const stack: TocNode[] = [];
  for (const item of items) {
    const node = { item, children: [] };
    while (stack.length && stack[stack.length - 1].item.level >= item.level) stack.pop();
    (stack.length ? stack[stack.length - 1].children : roots).push(node);
    stack.push(node);
  }
  return roots;
}

// 当前小节和它的各级上级：这些节点的子目录展开，其余收起。
function activePath(nodes: TocNode[], active?: string): Set<string> {
  for (const node of nodes) {
    if (node.item.anchor === active) return new Set([node.item.anchor]);
    const inner = activePath(node.children, active);
    if (inner.size) return inner.add(node.item.anchor);
  }
  return new Set();
}

// 右侧本页目录（GitBook 式）：只展开正在读的章节，读到别的章节时自动收起上一节、展开这一节；
// 当前小节用品牌色竖线和文字标出，目录比屏幕长时自动滚到当前小节。
export function DocToc({ items, t }: { items: TocItem[]; t: Translate }) {
  const styles = useStyles();
  const tree = useMemo(() => buildToc(items), [items]);
  const [active, setActive] = useActiveAnchor(items);
  const path = useMemo(() => activePath(tree, active), [tree, active]);
  const nav = useRef<HTMLElement>(null);
  useEffect(() => {
    const aside = nav.current?.closest<HTMLElement>('.nw-toc-aside');
    const link = nav.current?.querySelector<HTMLElement>('[aria-current="location"]');
    if (!aside || !link || aside.scrollHeight <= aside.clientHeight) return;
    // 等展开动画走完再算位置，只滚动目录自己，不动页面。
    const timer = window.setTimeout(() => {
      const box = aside.getBoundingClientRect();
      const at = link.getBoundingClientRect();
      if (at.top >= box.top + 48 && at.bottom <= box.bottom - 48) return;
      aside.scrollTo({ top: aside.scrollTop + at.top - box.top - aside.clientHeight / 3, behavior: 'smooth' });
    }, 260);
    return () => window.clearTimeout(timer);
  }, [active]);
  const render = (nodes: TocNode[], depth: number) => (
    <ul className={styles.tocList}>
      {nodes.map(({ item, children }) => {
        const current = active === item.anchor;
        const open = path.has(item.anchor);
        return (
          <li key={item.anchor}>
            <Link appearance={current ? undefined : 'subtle'} href={`#${item.anchor}`}
              className={mergeClasses(styles.tocLink, depth === 1 && styles.tocLevel3, depth >= 2 && styles.tocLevel4, open && !current && styles.tocParent, current && styles.tocActive)}
              aria-current={current ? 'location' : undefined} aria-expanded={children.length ? open : undefined} onClick={() => setActive(item.anchor)}>{item.label}</Link>
            {children.length > 0 && (
              <div className={mergeClasses(styles.tocCollapse, open && styles.tocCollapseOpen)} inert={!open}>
                <div className={styles.tocCollapseInner}>{render(children, depth + 1)}</div>
              </div>
            )}
          </li>
        );
      })}
    </ul>
  );
  return (
    <nav aria-label={t('本页目录')} ref={nav} className={styles.tocNav}>
      <Caption1 className={styles.tocTitle}>{t('本页目录')}</Caption1>
      {render(tree, 0)}
    </nav>
  );
}

// 窄屏的本页目录：正文上方一个可折叠的面板，点目录项后收起。
export function MobileToc({ items, t }: { items: TocItem[]; t: Translate }) {
  const styles = useStyles();
  const [open, setOpen] = useState(false);
  return (
    <Accordion collapsible className={styles.mobileToc} openItems={open ? ['toc'] : []} onToggle={(_, data) => setOpen(data.openItems.includes('toc'))}>
      <AccordionItem value="toc">
        <AccordionHeader size="small" expandIconPosition="end">{t('本页目录')}</AccordionHeader>
        <AccordionPanel>
          <nav aria-label={t('本页目录')}><TocLinks items={items} onPick={() => setOpen(false)} /></nav>
        </AccordionPanel>
      </AccordionItem>
    </Accordion>
  );
}

export type AnnouncementData = { id: string; text: string; link?: { href: string; label: string; external: boolean } };

// 站点公告：Fluent MessageBar；关闭状态只记在本机。
export function Announcement({ data, t }: { data: AnnouncementData; t: Translate }) {
  const [closed, setClosed] = useState(false);
  if (closed) return null;
  return (
    <MessageBar intent="info" shape="square" layout="singleline">
      <MessageBarBody>
        {data.text}{' '}
        {data.link && <Link href={data.link.href} {...(data.link.external ? { target: '_blank', rel: 'noopener noreferrer' } : {})}>{data.link.label}</Link>}
      </MessageBarBody>
      <MessageBarActions containerAction={
        <Button appearance="transparent" size="small" icon={<DismissRegular />} aria-label={t('关闭')} onClick={() => {
          setClosed(true);
          try { localStorage.setItem(`announcement:${data.id}`, 'closed'); } catch { /* 隐私模式 */ }
        }} />
      } />
    </MessageBar>
  );
}

// 规则给出的语言建议：页首一条可关闭的提示，绝不自动跳转。语言名用目标语言自己的写法。
export function LanguageHint({ target, t, onClose }: { target: Language; t: Translate; onClose: () => void }) {
  let name = target.label;
  try { name = new Intl.DisplayNames([target.tag], { type: 'language' }).of(target.tag) ?? name; } catch { /* 用服务端名字 */ }
  return (
    <MessageBar intent="info" shape="square" layout="singleline" icon={<GlobeRegular />}>
      <MessageBarBody>
        <Link href={target.href} lang={target.tag} onClick={() => rememberLanguage(target.tag)}>{name} →</Link>
      </MessageBarBody>
      <MessageBarActions containerAction={
        <Button appearance="transparent" size="small" icon={<DismissRegular />} aria-label={t('关闭')} onClick={() => {
          try { sessionStorage.setItem('nw-lang-hint', '1'); } catch { /* 隐私模式 */ }
          onClose();
        }} />
      } />
    </MessageBar>
  );
}
