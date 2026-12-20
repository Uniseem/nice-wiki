import { DropdownMenu, DropdownMenuRadioGroup, DropdownMenuRadioItem, Icon } from './kit';
import { DesktopRegular as Display, GlobeRegular as Globe, WeatherMoonRegular as Moon, WeatherSunnyRegular as Sun } from '@fluentui/react-icons';
import { adminLanguage, setAdminLanguage, t } from './i18n';
import { siteLanguages } from './languages';
import { useTheme } from './theme-store';

export { setAppTheme, useTheme, type ThemeChoice } from './theme-store';

// 后台和公开站共用保存在浏览器里的主题偏好。
export function ThemeMenu({ size = 'sm' }: { size?: 'sm' | 'md' }) {
  const { theme, resolvedTheme, setTheme } = useTheme();
  const label = t('切换明暗主题');
  return (
    <DropdownMenu button={{ label, size, variant: 'ghost', isIconOnly: true, icon: <Icon icon={resolvedTheme === 'dark' ? Moon : Sun} /> }} alignment="end">
      <DropdownMenuRadioGroup label={label} value={theme} onChange={setTheme}>
        <DropdownMenuRadioItem value="light" label={t('浅色')} icon={Sun} />
        <DropdownMenuRadioItem value="dark" label={t('深色')} icon={Moon} />
        <DropdownMenuRadioItem value="system" label={t('跟随系统')} icon={Display} />
      </DropdownMenuRadioGroup>
    </DropdownMenu>
  );
}

export function LanguageMenu({ size = 'sm' }: { size?: 'sm' | 'md' }) {
  const language = adminLanguage();
  const label = t('切换界面语言');
  return (
    <DropdownMenu button={{ label, size, variant: 'ghost', isIconOnly: true, icon: <Icon icon={Globe} /> }} alignment="end">
      <DropdownMenuRadioGroup label={label} value={language} onChange={(value) => { if (value !== language) setAdminLanguage(value); }}>
        {siteLanguages.map(({ tag, native }) => <DropdownMenuRadioItem key={tag} value={tag} label={native} />)}
      </DropdownMenuRadioGroup>
    </DropdownMenu>
  );
}
