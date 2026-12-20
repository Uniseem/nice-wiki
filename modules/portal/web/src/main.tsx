import './styles.css';
import { adminLanguage, loadAdminLanguage } from '@ui/i18n';
import { KitProvider } from '@ui/kit/provider';
import { installExternalLinks } from '@ui/links';
import { StrictMode } from 'react';
import { I18nProvider } from 'react-aria-components';
import { createRoot } from 'react-dom/client';

installExternalLinks();

// 先载入界面语言的译文，再加载后台：各模块里预先算好的文字和格式器都要用到它。
void loadAdminLanguage().then(async () => {
  const { App } = await import('./App');
  createRoot(document.getElementById('root')!).render(
    <StrictMode>
      <I18nProvider locale={adminLanguage()}>
        <KitProvider><App /></KitProvider>
      </I18nProvider>
    </StrictMode>,
  );
});
