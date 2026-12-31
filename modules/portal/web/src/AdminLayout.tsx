import { SignOutRegular as ArrowRightFromSquare, NavigationRegular as Bars, PanelLeftRegular as LayoutSideContentLeft, PersonRegular as Person, DismissRegular as Xmark } from '@fluentui/react-icons';
import { CenteredSpinner, cn, ErrorBlock, HeaderSlotContext, LanguageMenu, navigate, Notice, ResizeHandle, ThemeMenu, useGrants, usePath, useResizablePane, useStoredState, t } from '@ui';
import { Avatar, BreadcrumbItem, Breadcrumbs, Button, Drawer, DropdownMenu, DropdownMenuItem, Icon, Tooltip } from '@ui/kit';
import { Component, createContext, Suspense, useContext, useEffect, useMemo, useState, type MouseEvent, type ReactNode } from 'react';
import type { Account } from './App';
import { SiteMark, useSiteBrand } from './brand';
import { canOpen, legacyPath, pageFor, pages, sections, type Page } from './routes';

const AccountContext = createContext<Account | null>(null);
export const useAccount = () => useContext(AccountContext)!;

// 后台外壳：左侧导航（可拖宽、可收成图标栏），顶栏放位置和站点级操作，正文区单独滚动。
// 整屏页面（文档编辑）在宽屏时把自己的工具栏放进顶栏插槽，只留一层顶栏。
export function AdminLayout({ account, onSignOut }: { account: Account; onAccountChange: (account: Account) => void; onSignOut: () => void }) {
  const path = usePath();
  const grants = useGrants();
  const brand = useSiteBrand();
  const visible = useMemo(() => account.mustChangePassword ? pages.filter((page) => page.key === 'me') : pages.filter((page) => canOpen(page, grants)), [account.mustChangePassword, grants]);
  const current = pageFor(path);
  const page = current && visible.includes(current) ? current : undefined;
  const [railOther, setRailOther] = useStoredState('nw-admin-rail', false);
  const [railDocuments, setRailDocuments] = useStoredState('nw-admin-rail-documents', false);
  const [mobileOpen, setMobileOpen] = useState(false);
  const documents = page?.key === 'content';
  const rail = documents ? railDocuments : railOther;
  const setRail = documents ? setRailDocuments : setRailOther;

  useEffect(() => {
    const moved = legacyPath(path);
    if (moved) { navigate(moved, true); return; }
    if (!page && visible.length) navigate(account.mustChangePassword ? '/admin/me' : visible[0].path, true);
  }, [path, page, visible, account.mustChangePassword]);
  useEffect(() => setMobileOpen(false), [path]);

  const [slotElement, setSlotElement] = useState<HTMLElement | null>(null);
  const [claims, setClaims] = useState(0);
  const slot = useMemo(() => ({ element: slotElement, claim: (on: boolean) => setClaims((count) => count + (on ? 1 : -1)) }), [slotElement]);
  const siteName = brand.name || 'nice-wiki';

  return (
    <AccountContext.Provider value={account}>
      <a href="#nw-main" className="sr-only z-[90] rounded-md bg-accent px-3 py-2 text-sm font-medium text-accent-foreground focus:not-sr-only focus:fixed focus:start-3 focus:top-3">{t('跳到正文')}</a>
      <div className="nw-admin-shell flex h-dvh min-h-0 bg-background text-foreground">
        <Sidebar rail={rail} setRail={setRail} header={<Brand name={siteName} brand={brand} iconOnly={rail} />}
          footer={<AccountMenu account={account} onSignOut={onSignOut} iconOnly={rail} />}>
          <Navigation items={visible} current={page} iconOnly={rail} />
        </Sidebar>
        <Drawer isOpen={mobileOpen} onOpenChange={setMobileOpen} label={t('后台导航')} side="start" width={288} padding={0}>
          <div className="flex h-full flex-col">
            <div className="flex h-12 items-center justify-between gap-2 border-b border-separator px-2">
              <Brand name={siteName} brand={brand} />
              <Button label={t('关闭')} icon={<Xmark />} isIconOnly variant="ghost" size="sm" tooltip={false} onClick={() => setMobileOpen(false)} />
            </div>
            <nav aria-label={t('后台导航')} className="min-h-0 flex-1 overflow-y-auto px-2 py-3"><Navigation items={visible} current={page} /></nav>
            <div className="border-t border-separator p-2"><AccountMenu account={account} onSignOut={onSignOut} /></div>
          </div>
        </Drawer>
        <div className="flex min-w-0 flex-1 flex-col">
          <header className="flex h-12 shrink-0 items-center gap-2 border-b border-separator bg-surface px-2 sm:px-4">
            <Button label={t('打开导航')} icon={<Bars />} isIconOnly variant="ghost" size="sm" className="md:hidden" onClick={() => setMobileOpen(true)} />
            {!claims && page && (
              <Breadcrumbs label={t('当前位置')} className="min-w-0 flex-1">
                {page.section ? <BreadcrumbItem>{page.section}</BreadcrumbItem> : null}
                <BreadcrumbItem isCurrent>{page.label}</BreadcrumbItem>
              </Breadcrumbs>
            )}
            <section ref={setSlotElement} className={claims ? '@container flex h-full min-w-0 flex-1 items-center gap-2 [&>header]:contents' : 'hidden'} />
            <div className="ms-auto flex shrink-0 items-center gap-0.5">
              <Button label={t('查看站点')} href="/" target="_blank" rel="noopener" variant="ghost" size="sm" icon={<Icon icon="externalLink" />} isIconOnly={claims > 0}
                className={claims ? undefined : 'max-sm:hidden'} />
              <LanguageMenu />
              <ThemeMenu />
            </div>
          </header>
          <HeaderSlotContext.Provider value={slot}>
            <main id="nw-main" tabIndex={-1} className={cn('min-h-0 flex-1 outline-none', page?.bleed ? 'flex flex-col' : 'overflow-y-auto')}>
              <div className={page?.bleed ? 'flex min-h-0 flex-1 flex-col' : 'mx-auto flex w-full max-w-6xl flex-col gap-6 px-4 py-6 sm:px-8 lg:py-8'}>
                {account.mustChangePassword && page?.key !== 'me' && <Notice status="warning">{t('请先在个人设置里修改初始密码。')}</Notice>}
                {page && (
                  <PageBoundary key={page.key}>
                    <Suspense fallback={<CenteredSpinner />}>
                      <page.component />
                    </Suspense>
                  </PageBoundary>
                )}
              </div>
            </main>
          </HeaderSlotContext.Provider>
        </div>
      </div>
    </AccountContext.Provider>
  );
}

function Brand({ name, brand, iconOnly = false }: { name: string; brand: ReturnType<typeof useSiteBrand>; iconOnly?: boolean }) {
  const link = (
    <a href="/admin/dashboard" onClick={(event) => follow(event, '/admin/dashboard')} aria-label={iconOnly ? name : undefined}
      className={cn('flex min-w-0 items-center gap-2.5 rounded-[var(--nw-radius-control)] p-1 transition-colors hover:bg-surface-tertiary/50', iconOnly && 'justify-center')}>
      <SiteMark brand={brand} className="size-7 shrink-0 rounded-md" />
      {!iconOnly && <span className="truncate text-sm font-semibold">{name}</span>}
    </a>
  );
  return iconOnly ? <Tooltip content={name} placement="end">{link}</Tooltip> : link;
}

function Sidebar({ header, footer, rail, setRail, children }: { header: ReactNode; footer: ReactNode; rail: boolean; setRail: (value: boolean) => void; children: ReactNode }) {
  const pane = useResizablePane({ widthKey: 'nw-admin-navigation-width', initial: 232, min: 200, max: 320, collapsedWidth: 56, collapsed: rail,
    canDragWhenCollapsed: true, onCollapsedChange: setRail });
  const toggleLabel = rail ? t('展开侧栏') : t('收起侧栏');
  const toggle = <Button label={toggleLabel} icon={<LayoutSideContentLeft />} isIconOnly variant="ghost" size="sm" aria-controls="nw-admin-navigation" aria-expanded={!rail} onClick={() => setRail(!rail)} />;
  return (
    <aside id="nw-admin-navigation" className={cn('relative hidden h-full shrink-0 flex-col border-e border-separator bg-surface-secondary md:flex', !pane.dragging && 'transition-[width] duration-200 motion-reduce:transition-none')}
      style={{ width: pane.width }}>
      <div className={cn('flex h-12 shrink-0 items-center gap-1 px-2', rail ? 'justify-center' : 'justify-between')}>
        {rail ? toggle : <>{header}{toggle}</>}
      </div>
      {rail && <div className="flex justify-center pb-1">{header}</div>}
      <nav aria-label={t('后台导航')} className="min-h-0 flex-1 overflow-y-auto overflow-x-hidden px-2 pb-3 pt-1">{children}</nav>
      <div className="shrink-0 border-t border-separator p-2">{footer}</div>
      <ResizeHandle pane={pane} label={t('调整侧边栏尺寸')} />
    </aside>
  );
}

function follow(event: MouseEvent, path: string, onSelect?: () => void) {
  if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) return;
  event.preventDefault();
  onSelect?.();
  navigate(path);
}

function Navigation({ items, current, iconOnly = false }: { items: Page[]; current?: Page; iconOnly?: boolean }) {
  return sections.map((section) => {
    const links = items.filter((page) => (page.navigation || items.length === 1) && page.section === section);
    if (!links.length) return null;
    return (
      <section key={section || 'home'} aria-label={section || undefined} className={cn('flex flex-col gap-px', section && 'mt-4 first:mt-0')}>
        {section && (iconOnly ? <span aria-hidden className="mx-3 mb-1 border-t border-separator" /> : <span aria-hidden className="px-2.5 pb-1 pt-1 text-xs font-semibold text-muted">{section}</span>)}
        {links.map((page) => {
          const selected = current?.key === page.key;
          const link = (
            <a key={page.key} href={page.path} aria-current={selected ? 'page' : undefined} aria-label={iconOnly ? page.label : undefined}
              onClick={(event) => follow(event, page.path)}
              className={cn('relative flex h-9 items-center gap-2.5 rounded-[var(--nw-radius-control)] px-2.5 text-sm transition-colors',
                iconOnly && 'justify-center px-0',
                selected
                  ? 'bg-surface-tertiary/70 font-semibold text-foreground before:absolute before:start-0 before:top-1/2 before:h-4 before:w-[3px] before:-translate-y-1/2 before:rounded-full before:bg-accent'
                  : 'text-foreground hover:bg-surface-tertiary/50')}>
              <page.icon aria-hidden className={cn('size-5 shrink-0', selected ? 'text-accent' : 'text-muted')} />
              {!iconOnly && <span className="truncate">{page.label}</span>}
            </a>
          );
          return iconOnly ? <Tooltip key={page.key} content={page.label} placement="end">{link}</Tooltip> : link;
        })}
      </section>
    );
  });
}

function AccountMenu({ account, onSignOut, iconOnly = false }: { account: Account; onSignOut: () => void; iconOnly?: boolean }) {
  return (
    <DropdownMenu placement="above" menuWidth="12rem"
      button={{ label: account.accountName, isIconOnly: iconOnly, variant: 'ghost', size: 'md', width: iconOnly ? undefined : '100%', icon: <Avatar name={account.accountName} size="sm" /> }}>
      <DropdownMenuItem label={t('个人设置')} icon={<Person />} onClick={() => navigate('/admin/me')} />
      <DropdownMenuItem label={t('退出登录')} icon={<ArrowRightFromSquare />} onClick={onSignOut} />
    </DropdownMenu>
  );
}

class PageBoundary extends Component<{ children: ReactNode }, { error: unknown }> {
  state = { error: null as unknown };
  static getDerivedStateFromError(error: unknown) { return { error }; }
  render() {
    if (this.state.error) {
      return (
        <div className="p-6">
          <ErrorBlock error={this.state.error} title={t('页面出错了')} onRetry={() => this.setState({ error: null })} />
        </div>
      );
    }
    return this.props.children;
  }
}
