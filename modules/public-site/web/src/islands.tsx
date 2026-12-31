import {
  Button, Dialog, DialogActions, DialogBody, DialogContent, DialogSurface, DialogTitle, Menu, MenuButton, MenuItemLink, MenuItemRadio, MenuList, MenuPopover, MenuTrigger,
  Text, Tooltip, makeStyles, tokens,
} from '@fluentui/react-components';
import {
  ChatRegular as Chat, CodeRegular as Code, DesktopRegular as Display, LinkRegular, LocalLanguageRegular as Globe, NavigationRegular as Hamburger, OpenRegular as External,
  SearchRegular as Magnifier, WeatherMoonRegular as Moon, WeatherSunnyRegular as Sun,
} from '@fluentui/react-icons';
import { useMediaQuery } from '@ui/dom';
import { useTheme } from '@ui/theme-store';
import { rememberLanguage } from './enhance';
import type { DocConfig } from './doc-chrome';

export type Language = { tag: string; href: string; label: string; current: boolean; prompt?: Record<string, string> };
export type HeaderLink = { text: string; url: string; icon?: string; newTab?: boolean | null };
export type SiteInfo = { name: string; homeUrl: string; logoUrl?: string; markLetter?: string; links?: HeaderLink[] | null; homeIsDocument?: boolean };
export type Config = {
  welcome?: import('../../../qa/web/src/island/QaChat').QaWelcome; kind: string; locale: string; documentId: string; aiEnabled: boolean; indexingEnabled?: boolean;
  askUrl: string; languages: Language[] | null; ui: Record<string, string>; colorScheme?: string; forcedScheme?: string; site?: SiteInfo; doc?: DocConfig;
  announcement?: import('./doc-chrome').AnnouncementData | null; home?: import('./home').HomeData;
};
export type Translate = (key: string) => string;

const useStyles = makeStyles({
  bar: {
    display: 'flex', alignItems: 'center', gap: tokens.spacingHorizontalS, minWidth: 0,
    '@media (max-width: 480px)': { gap: tokens.spacingHorizontalXXS },
  },
  search: {
    width: 'clamp(11rem, 20vw, 16rem)', minHeight: '38px', justifyContent: 'flex-start', gap: tokens.spacingHorizontalS,
    color: tokens.colorNeutralForeground3, fontWeight: tokens.fontWeightRegular, backgroundColor: tokens.colorNeutralBackground1,
    ':hover': { backgroundColor: tokens.colorNeutralBackground1Hover, color: tokens.colorNeutralForeground2 },
  },
  searchKey: {
    marginInlineStart: 'auto', paddingInline: tokens.spacingHorizontalXS, borderRadius: tokens.borderRadiusSmall, fontSize: tokens.fontSizeBase100,
    border: `${tokens.strokeWidthThin} solid ${tokens.colorNeutralStroke2}`, color: tokens.colorNeutralForeground3,
  },
  language: { maxWidth: '12rem' },
});

// 语言名用该语言自己的写法（English、日本語…），浏览器不支持时退回服务端给的名字。
export function nativeName(language: Language): string {
  try { return new Intl.DisplayNames([language.tag], { type: 'language' }).of(language.tag) ?? language.label; } catch { return language.label; }
}

const isExternal = (url: string) => /^(https?:)?\/\//.test(url) || url.startsWith('mailto:');
const opensNewTab = (link: HeaderLink) => link.newTab ?? isExternal(link.url);

// 页头右侧：搜索、AI 问答、站长配置的菜单链接、语言、明暗。窄屏时链接收进一个菜单，搜索只留图标。
export function HeaderActions({ config, t, onAsk, onAskIntent, onSearch, onSearchIntent, onOpenNav, onNavIntent }: {
  config: Config; t: Translate; onAsk: () => void; onAskIntent?: () => void; onSearch: () => void; onSearchIntent: () => void; onOpenNav?: () => void; onNavIntent?: () => void;
}) {
  const styles = useStyles();
  const wide = useMediaQuery('(min-width: 768px)');
  const largeScreen = useMediaQuery('(min-width: 1024px)');
  const languages = config.languages ?? [];
  const current = languages.find((language) => language.current);
  const mac = /Mac|iPhone|iPad/.test(navigator.platform);
  const isHome = config.kind === 'home';
  const links = config.site?.links ?? [];
  const compactSearch = isHome || !largeScreen;
  const search = compactSearch
    ? <Tooltip content={t('搜索')} relationship="label"><Button appearance="subtle" icon={<Magnifier />} onClick={onSearch} onFocus={onSearchIntent} onMouseEnter={onSearchIntent} /></Tooltip>
    : (
      <Button appearance="subtle" className={styles.search} icon={<Magnifier />} onClick={onSearch} onFocus={onSearchIntent} onMouseEnter={onSearchIntent}>
        {t('搜索')}<kbd className={styles.searchKey}>{mac ? '⌘K' : 'Ctrl K'}</kbd>
      </Button>
    );
  return (
    <div className={styles.bar}>
      {search}
      {config.aiEnabled && !isHome && config.kind !== 'ask' && wide && (
        <Button appearance="subtle" icon={<Chat />} onClick={onAsk} onFocus={onAskIntent} onMouseEnter={onAskIntent}>{t('AI 问答')}</Button>
      )}
      {largeScreen ? links.map((link) => (
        link.icon === 'github'
          ? <Tooltip key={link.url} content={link.text} relationship="label"><Button as="a" href={link.url} appearance="subtle" icon={<Code />} {...(opensNewTab(link) ? { target: '_blank', rel: 'noopener noreferrer' } : {})} /></Tooltip>
          : <Button key={link.url} as="a" href={link.url} appearance="subtle" icon={link.icon === 'external' ? <External /> : undefined} iconPosition="after"
              {...(opensNewTab(link) ? { target: '_blank', rel: 'noopener noreferrer' } : {})}>{link.text}</Button>
      )) : links.length > 0 && (
        <Menu positioning={{ align: 'end' }}>
          <MenuTrigger disableButtonEnhancement><Button appearance="subtle" icon={<LinkRegular />} aria-label={t('链接')} /></MenuTrigger>
          <MenuPopover>
            <MenuList>
              {links.map((link) => <MenuItemLink key={link.url} href={link.url} {...(opensNewTab(link) ? { target: '_blank', rel: 'noopener noreferrer' } : {})}>{link.text}</MenuItemLink>)}
            </MenuList>
          </MenuPopover>
        </Menu>
      )}
      {languages.length > 1 && (
        <Menu positioning={{ align: 'end' }} checkedValues={{ language: [current?.tag ?? ''] }}
          onCheckedValueChange={(_, data) => {
            const target = languages.find((language) => language.tag === data.checkedItems[0]);
            if (!target) return;
            rememberLanguage(target.tag);
            if (!target.current) location.href = target.href;
          }}>
          <MenuTrigger disableButtonEnhancement>
            {wide
              ? <MenuButton appearance="subtle" icon={<Globe />} className={styles.language}>{current ? nativeName(current) : config.locale}</MenuButton>
              : <Tooltip content={t('语言')} relationship="label"><MenuButton appearance="subtle" icon={<Globe />} /></Tooltip>}
          </MenuTrigger>
          <MenuPopover>
            <MenuList>
              {languages.map((language) => <MenuItemRadio key={language.tag} name="language" value={language.tag} lang={language.tag}>{nativeName(language)}</MenuItemRadio>)}
            </MenuList>
          </MenuPopover>
        </Menu>
      )}
      {!config.forcedScheme && <ThemeSwitch defaultScheme={config.colorScheme || 'system'} t={t} />}
      {!largeScreen && onOpenNav && (
        <Tooltip content={t('打开文档树')} relationship="label"><Button appearance="subtle" icon={<Hamburger />} onClick={onOpenNav} onFocus={onNavIntent} onMouseEnter={onNavIntent} /></Tooltip>
      )}
    </div>
  );
}

// 外观只支持一种配色时不渲染（服务端已写好）；访客没选过时按站点设置的默认明暗。
function ThemeSwitch({ t, defaultScheme }: { t: Translate; defaultScheme: string }) {
  const { theme, resolvedTheme, setTheme } = useTheme(defaultScheme);
  return (
    <Menu positioning={{ align: 'end' }} hasIcons checkedValues={{ theme: [theme] }} onCheckedValueChange={(_, data) => setTheme(data.checkedItems[0])}>
      <MenuTrigger disableButtonEnhancement>
        <Tooltip content={t('亮 / 暗')} relationship="label"><Button appearance="subtle" icon={resolvedTheme === 'dark' ? <Moon /> : <Sun />} /></Tooltip>
      </MenuTrigger>
      <MenuPopover>
        <MenuList>
          <MenuItemRadio name="theme" value="light" icon={<Sun />}>{t('浅色')}</MenuItemRadio>
          <MenuItemRadio name="theme" value="dark" icon={<Moon />}>{t('深色')}</MenuItemRadio>
          <MenuItemRadio name="theme" value="system" icon={<Display />}>{t('跟随系统')}</MenuItemRadio>
        </MenuList>
      </MenuPopover>
    </Menu>
  );
}

// 决策模型给出的语言建议：居中弹窗，用建议语言和当前语言各写一遍，选“切换”或“保持”都会记住。
export function LanguageSuggestion({ config, t, target, onClose }: { config: Config; t: Translate; target: Language; onClose: () => void }) {
  const tt = (key: string) => target.prompt?.[key] ?? key;
  const current = (config.languages ?? []).find((language) => language.current);
  const stay = () => { if (current) rememberLanguage(current.tag); onClose(); };
  const go = () => { rememberLanguage(target.tag); location.href = target.href; };
  return (
    <Dialog open onOpenChange={(_, data) => { if (!data.open) stay(); }}>
      <DialogSurface style={{ width: 'min(24rem, 92vw)' }}>
        <DialogBody>
          <DialogTitle><span lang={target.tag}>{nativeName(target)}</span></DialogTitle>
          <DialogContent>
            <Text block lang={target.tag}>{tt('要切换到这种语言阅读吗？')}</Text>
            <Text block>{t('要切换到这种语言阅读吗？')}</Text>
          </DialogContent>
          <DialogActions>
            <Button appearance="secondary" onClick={stay}>{`${t('保持当前语言')} / ${tt('保持当前语言')}`}</Button>
            <Button appearance="primary" onClick={go}>{`${tt('切换')} / ${t('切换')}`}</Button>
          </DialogActions>
        </DialogBody>
      </DialogSurface>
    </Dialog>
  );
}
