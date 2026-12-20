import { FluentProvider, webDarkTheme, webLightTheme } from '@fluentui/react-components';
import { useSyncExternalStore, type ReactNode } from 'react';

// Fluent UI React v9 的主题外壳：明暗跟随根元素上的 dark 类（由 theme-store 或公开站页首脚本写入），
// 使用 Fluent 2 Web 默认主题；palette.css 里的变量取自同一套颜色，Tailwind 写的部分与 Fluent 组件因此一致。
function subscribe(listener: () => void) {
  const observer = new MutationObserver(listener);
  observer.observe(document.documentElement, { attributes: true, attributeFilter: ['class'] });
  return () => observer.disconnect();
}
const isDark = () => document.documentElement.classList.contains('dark');

export function KitProvider({ children, className }: { children: ReactNode; className?: string }) {
  const dark = useSyncExternalStore(subscribe, isDark, () => false);
  return (
    <FluentProvider theme={dark ? webDarkTheme : webLightTheme} dir={document.documentElement.dir === 'rtl' ? 'rtl' : 'ltr'}
      className={className} style={{ background: 'transparent', color: 'inherit', fontFamily: 'var(--font-sans)' }}>
      {children}
    </FluentProvider>
  );
}
