import { FluentProvider, webDarkTheme, webLightTheme, type Theme } from '@fluentui/react-components';
import { useInsertionEffect, useSyncExternalStore, type ReactNode } from 'react';

// 将 Fluent 原生控件映射到站点变量，公开站的外观包、后台和挂在 body 下的浮层使用同一套值。
const wikiTokens = {
  fontFamilyBase: 'var(--font-sans)',
  fontFamilyMonospace: 'var(--font-mono)',
  fontFamilyNumeric: 'var(--font-sans)',
  fontSizeBase200: '0.8125rem',
  fontSizeBase300: '0.9375rem',
  lineHeightBase200: '1.125rem',
  lineHeightBase300: '1.375rem',
  borderRadiusSmall: 'var(--radius-md)',
  borderRadiusMedium: 'var(--nw-radius-control)',
  borderRadiusLarge: 'var(--nw-radius-card)',
  borderRadiusXLarge: 'var(--nw-radius-page)',
  colorNeutralForeground1: 'var(--foreground)',
  colorNeutralForeground2: 'var(--foreground)',
  colorNeutralForeground3: 'var(--muted)',
  colorNeutralForegroundOnBrand: 'var(--accent-foreground)',
  colorNeutralForeground2BrandHover: 'var(--accent-soft-foreground)',
  colorNeutralForeground2BrandPressed: 'var(--accent-soft-foreground)',
  colorNeutralBackground1: 'var(--surface)',
  colorNeutralBackground1Hover: 'var(--surface-secondary)',
  colorNeutralBackground1Pressed: 'var(--surface-tertiary)',
  colorNeutralBackground2: 'var(--surface-secondary)',
  colorNeutralBackground3: 'var(--default)',
  colorNeutralStroke1: 'var(--border)',
  colorNeutralStroke2: 'var(--separator)',
  colorSubtleBackgroundHover: 'var(--default)',
  colorSubtleBackgroundPressed: 'var(--accent-soft)',
  colorBrandBackground: 'var(--accent)',
  colorBrandBackgroundHover: 'var(--accent-hover)',
  colorBrandBackgroundPressed: 'var(--accent-pressed)',
  colorBrandBackgroundSelected: 'var(--accent)',
  colorBrandBackground2: 'var(--accent-soft)',
  colorBrandBackground2Hover: 'var(--surface-tertiary)',
  colorBrandForeground1: 'var(--accent-soft-foreground)',
  colorBrandForeground2: 'var(--accent-soft-foreground)',
  colorBrandForegroundLink: 'var(--accent-soft-foreground)',
  colorBrandForegroundLinkHover: 'var(--foreground)',
  colorBrandForegroundLinkPressed: 'var(--muted)',
  colorBrandStroke1: 'var(--accent)',
  colorCompoundBrandBackground: 'var(--accent)',
  colorCompoundBrandBackgroundHover: 'var(--accent-hover)',
  colorCompoundBrandBackgroundPressed: 'var(--accent-pressed)',
  colorCompoundBrandForeground1: 'var(--accent-soft-foreground)',
  colorCompoundBrandStroke: 'var(--accent)',
  colorCompoundBrandStrokeHover: 'var(--accent-hover)',
  colorCompoundBrandStrokePressed: 'var(--accent-pressed)',
  colorStrokeFocus2: 'var(--focus)',
  shadow2: 'var(--surface-shadow)',
  shadow4: 'var(--surface-shadow)',
  shadow8: 'var(--overlay-shadow)',
  shadow16: 'var(--overlay-shadow)',
} satisfies Partial<Theme>;

const lightTheme: Theme = { ...webLightTheme, ...wikiTokens };
const darkTheme: Theme = { ...webDarkTheme, ...wikiTokens };

// 明暗跟随根元素上的 dark 类（由 theme-store 或公开站页首脚本写入）。
function subscribe(listener: () => void) {
  const observer = new MutationObserver(listener);
  observer.observe(document.documentElement, { attributes: true, attributeFilter: ['class'] });
  return () => observer.disconnect();
}
const isDark = () => document.documentElement.classList.contains('dark');

// FluentProvider 只在自己的节点上声明主题变量；Tailwind 写的部分和挂在 body 下的内容也要用到这些变量，所以同一份变量也写到 :root 上。
function useRootTheme(theme: Theme) {
  useInsertionEffect(() => {
    let style = document.getElementById('nw-fluent-theme') as HTMLStyleElement | null;
    if (!style) {
      style = document.createElement('style');
      style.id = 'nw-fluent-theme';
      document.head.appendChild(style);
    }
    style.textContent = `:root{${Object.entries(theme).map(([name, value]) => `--${name}:${value};`).join('')}}`;
  }, [theme]);
}

export function KitProvider({ children, className }: { children: ReactNode; className?: string }) {
  const dark = useSyncExternalStore(subscribe, isDark, () => false);
  const theme = dark ? darkTheme : lightTheme;
  useRootTheme(theme);
  return (
    <FluentProvider theme={theme} dir={document.documentElement.dir === 'rtl' ? 'rtl' : 'ltr'}
      className={className} style={{ background: 'transparent', color: 'inherit', fontFamily: 'var(--font-sans)' }}>
      {children}
    </FluentProvider>
  );
}
