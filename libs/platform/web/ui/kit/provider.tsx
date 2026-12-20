import { FluentProvider, webDarkTheme, webLightTheme, type Theme } from '@fluentui/react-components';
import { useInsertionEffect, useSyncExternalStore, type ReactNode } from 'react';

// Fluent UI React v9 的主题外壳：明暗跟随根元素上的 dark 类（由 theme-store 或公开站页首脚本写入），
// 使用 Fluent 2 Web 默认主题；palette.css 里的变量取自同一套颜色，Tailwind 写的部分与 Fluent 组件因此一致。
function subscribe(listener: () => void) {
  const observer = new MutationObserver(listener);
  observer.observe(document.documentElement, { attributes: true, attributeFilter: ['class'] });
  return () => observer.disconnect();
}
const isDark = () => document.documentElement.classList.contains('dark');

// FluentProvider 只在自己的节点上声明主题变量；react-aria 的对话框、抽屉和弹层挂在 body 下，
// 拿不到这些变量，里面的输入框、下拉框和按钮就没有边框和底色。所以同一份变量也写到 :root 上。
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
  const theme = dark ? webDarkTheme : webLightTheme;
  useRootTheme(theme);
  return (
    <FluentProvider theme={theme} dir={document.documentElement.dir === 'rtl' ? 'rtl' : 'ltr'}
      className={className} style={{ background: 'transparent', color: 'inherit', fontFamily: 'var(--font-sans)' }}>
      {children}
    </FluentProvider>
  );
}
