import { AppShell } from '@astryxdesign/core/AppShell';
import { Avatar } from '@astryxdesign/core/Avatar';
import { BreadcrumbItem, Breadcrumbs } from '@astryxdesign/core/Breadcrumbs';
import { Button } from '@astryxdesign/core/Button';
import { DropdownMenu, DropdownMenuItem } from '@astryxdesign/core/DropdownMenu';
import { Icon } from '@astryxdesign/core/Icon';
import { IconButton } from '@astryxdesign/core/IconButton';
import { HStack, VStack } from '@astryxdesign/core/Layout';
import { MobileNav, MobileNavToggle } from '@astryxdesign/core/MobileNav';
import { SideNav, SideNavHeading, SideNavItem, SideNavSection } from '@astryxdesign/core/SideNav';
import { TopNav } from '@astryxdesign/core/TopNav';
import { ArrowRightFromSquare, Person } from '@gravity-ui/icons';
import { CenteredSpinner, ErrorBlock, HeaderSlotContext, LanguageMenu, navigate, Notice, ResizeHandle, ThemeMenu, useGrants, usePath, useResizablePane, useStoredState, t } from '@ui';
import { Component, createContext, Suspense, useContext, useEffect, useMemo, useState, type ReactNode } from 'react';
import type { Account } from './App';
import { canOpen, legacyPath, pageFor, pages, sections, type Page } from './routes';
import { SiteMark, useSiteBrand } from './brand';

const AccountContext = createContext<Account | null>(null);
export const useAccount = () => useContext(AccountContext)!;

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

  const [slotElement, setSlotElement] = useState<HTMLElement | null>(null);
  const [claims, setClaims] = useState(0);
  const slot = useMemo(() => ({ element: slotElement, claim: (on: boolean) => setClaims((count) => count + (on ? 1 : -1)) }), [slotElement]);
  const brandHeading = <SideNavHeading heading={brand.name || 'nice-wiki'} headingHref="/admin/dashboard"
    className="min-h-14"
    icon={<SiteMark brand={brand} className="size-9 shrink-0 rounded-xl" />} />;
  const nav = <Navigation items={visible} current={page} />;
  const closeMobile = () => setMobileOpen(false);

  return (
    <AccountContext.Provider value={account}>
      <AppShell height="fill" variant="wash" className="nw-admin-shell"
        sideNav={<AdminSidebar header={brandHeading} footer={<AccountBox account={account} onSignOut={onSignOut} iconOnly={rail} />} rail={rail} setRail={setRail}>{nav}</AdminSidebar>}
        mobileNav={{ hasToggle: false, isOpen: mobileOpen, onOpenChange: setMobileOpen, content:
          <MobileNav side="start" label={t('后台导航')} header={brandHeading}>
            <Navigation items={visible} current={page} onSelect={closeMobile} />
            <AccountBox account={account} onSelect={closeMobile} onSignOut={onSignOut} />
          </MobileNav>,
        }}
      >
        <VStack className={page?.bleed ? 'h-full min-h-0' : 'min-h-full'}>
          <header className="sticky top-0 z-30 shrink-0 border-b border-[var(--color-border)] bg-[var(--color-background-surface)] px-4 sm:px-7">
            <TopNav
              label={t('后台页面')}
              className="min-h-12"
              startContent={<HStack gap={3} align="center">
                <MobileNavToggle label={t('打开导航')} />
                {!claims && page && <Breadcrumbs label={t('后台页面')}>
                  {page.section && <BreadcrumbItem>{page.section}</BreadcrumbItem>}
                  <BreadcrumbItem isCurrent>{page.label}</BreadcrumbItem>
                </Breadcrumbs>}
                <section ref={setSlotElement} className={claims ? 'flex min-w-0 items-center gap-2' : 'hidden'} />
              </HStack>}
              endContent={<HStack gap={2} align="center">
                <Button label={t('查看站点')} href="/" target="_blank" rel="noopener" variant="secondary" size="sm" icon={<Icon icon="externalLink" />} />
                <LanguageMenu />
                <ThemeMenu />
              </HStack>}
            />
          </header>
          <HeaderSlotContext.Provider value={slot}>
            <VStack as="section" gap={page?.bleed ? 0 : 6}
              className={page?.bleed ? 'min-h-0 flex-1' : 'mx-auto w-full max-w-7xl px-5 py-6 sm:px-8 lg:px-12 lg:py-8'}>
              {account.mustChangePassword && page?.key !== 'me' && <Notice status="warning">{t('请先在个人设置里修改初始口令。')}</Notice>}
              {page && (
                <PageBoundary key={page.key}>
                  <Suspense fallback={<CenteredSpinner />}>
                    <page.component />
                  </Suspense>
                </PageBoundary>
              )}
            </VStack>
          </HeaderSlotContext.Provider>
        </VStack>
      </AppShell>
    </AccountContext.Provider>
  );
}

function AdminSidebar({ header, footer, rail, setRail, children }: { header: ReactNode; footer: ReactNode; rail: boolean; setRail: (value: boolean) => void; children: ReactNode }) {
  const pane = useResizablePane({ widthKey: 'nw-admin-navigation-width', initial: 248, min: 200, max: 360, collapsedWidth: 56, collapsed: rail,
    canDragWhenCollapsed: true, onCollapsedChange: setRail });
  const toggleLabel = rail ? t('展开侧栏') : t('收起侧栏');
  return (
    <aside className={`nw-admin-navigation-pane relative h-full border-e border-border bg-surface ${pane.dragging ? '' : 'transition-[width] duration-200 motion-reduce:transition-none'}`} style={{ width: pane.width }}>
      <SideNav
        id="nw-admin-navigation"
        className="w-full"
        header={header}
        footer={footer}
        collapsible={{ isCollapsed: rail, onCollapsedChange: setRail, hasButton: false }}
      >{children}</SideNav>
      <ResizeHandle pane={pane} label={t('调整侧边栏尺寸')} />
      <IconButton label={toggleLabel} tooltip={toggleLabel} aria-controls="nw-admin-navigation" aria-expanded={!rail}
        icon={<Icon icon={rail ? 'chevronRight' : 'chevronLeft'} className="rtl:-scale-x-100" />}
        size="sm" variant="secondary" onClick={() => setRail(!rail)}
        className="absolute end-0 top-1/2 z-30 -translate-y-1/2 translate-x-1/2 border border-border shadow-sm rtl:-translate-x-1/2" />
    </aside>
  );
}

function Navigation({ items, current, onSelect }: { items: Page[]; current?: Page; onSelect?: () => void }) {
  return sections.map((section) => {
    const links = items.filter((page) => (page.navigation || items.length === 1) && page.section === section);
    if (!links.length) return null;
    const entries = links.map((page) => (
      <SideNavItem key={page.key} href={page.path} label={page.label} icon={<Icon icon={page.icon} />} size="md" isSelected={current?.key === page.key}
        className="aria-[current=page]:font-semibold"
        onClick={(event) => {
          if (event.metaKey || event.ctrlKey || event.shiftKey || event.button !== 0) return;
          event.preventDefault();
          onSelect?.();
          navigate(page.path);
        }} />
    ));
    return section ? <SideNavSection key={section} title={section}>{entries}</SideNavSection> : entries;
  });
}

function AccountBox({ account, onSignOut, onSelect, iconOnly = false }: { account: Account; onSignOut: () => void; onSelect?: () => void; iconOnly?: boolean }) {
  return <DropdownMenu button={{ label: account.accountName, isIconOnly: iconOnly, variant: 'ghost', size: 'md', width: '100%', icon: <Avatar name={account.accountName} size="sm" tooltip={false} aria-hidden /> }} placement="above">
    <DropdownMenuItem label={t('个人设置')} icon={<Person />} onClick={() => { onSelect?.(); navigate('/admin/me'); }} />
    <DropdownMenuItem label={t('退出登录')} icon={<ArrowRightFromSquare />} onClick={onSignOut} />
  </DropdownMenu>;
}

class PageBoundary extends Component<{ children: ReactNode }, { error: unknown }> {
  state = { error: null as unknown };
  static getDerivedStateFromError(error: unknown) { return { error }; }
  render() {
    if (this.state.error) {
      return (
        <VStack padding={6} gap={3}>
          <ErrorBlock error={this.state.error} title={t('页面出错了')} onRetry={() => this.setState({ error: null })} />
        </VStack>
      );
    }
    return this.props.children;
  }
}
