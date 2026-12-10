import './styles.css';
import { Theme } from '@astryxdesign/core/theme';
import { InternationalizationProvider } from '@astryxdesign/core/i18n';
import { useTheme } from '@heroui/react';
import { themes, defaultThemeSlug } from '../../../../astryx-themes';
import { adminLanguage, loadAdminLanguage } from '@ui/i18n';
import { installExternalLinks } from '@ui/links';
import { StrictMode, type ReactNode } from 'react';
import { createRoot } from 'react-dom/client';

installExternalLinks();

const astryxLocales: Record<string, () => Promise<{ default: Record<string, string> }>> = {
  'zh-Hans': () => import('@astryxdesign/core/locales/zh-CN.generated.js'),
  'zh-Hant': () => import('@astryxdesign/core/locales/zh-TW.generated.js'),
  ja: () => import('@astryxdesign/core/locales/ja-JP.generated.js'),
  ko: () => import('@astryxdesign/core/locales/ko-KR.generated.js'),
  fr: () => import('@astryxdesign/core/locales/fr-FR.generated.js'),
  de: () => import('@astryxdesign/core/locales/de-DE.generated.js'),
  es: () => import('@astryxdesign/core/locales/es-ES.generated.js'),
  pt: () => import('@astryxdesign/core/locales/pt-BR.generated.js'),
  ru: () => import('@astryxdesign/core/locales/ru-RU.generated.js'),
  it: () => import('@astryxdesign/core/locales/it-IT.generated.js'),
  vi: () => import('@astryxdesign/core/locales/vi-VN.generated.js'),
  ar: () => import('@astryxdesign/core/locales/ar-SA.generated.js'),
};

function AdminTheme({ children }: { children: ReactNode }) {
  const { resolvedTheme } = useTheme();
  return <Theme theme={themes[defaultThemeSlug]} mode={resolvedTheme === 'dark' ? 'dark' : 'light'}>{children}</Theme>;
}

// 先载入界面语言的译文，再加载后台：各模块里预先算好的文字和格式器都要用到它。
void loadAdminLanguage().then(async () => {
  const locale = adminLanguage();
  const [{ App }, astryx] = await Promise.all([import('./App'), astryxLocales[locale]?.()]);
  createRoot(document.getElementById('root')!).render(
    <StrictMode>
      <InternationalizationProvider locale={locale} messages={astryx ? { [locale]: astryx.default } : undefined}>
        <AdminTheme><App /></AdminTheme>
      </InternationalizationProvider>
    </StrictMode>,
  );
});
