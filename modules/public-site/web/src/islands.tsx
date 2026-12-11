import { Button } from '@astryxdesign/core/Button';
import { Dialog } from '@astryxdesign/core/Dialog';
import { DropdownMenu, DropdownMenuRadioGroup, DropdownMenuRadioItem } from '@astryxdesign/core/DropdownMenu';
import { Icon } from '@astryxdesign/core/Icon';
import { HStack, VStack } from '@astryxdesign/core/Layout';
import { Heading, Text } from '@astryxdesign/core/Text';
import { Display, Globe, Magnifier, Moon, Sun } from '@gravity-ui/icons';
import { useTheme } from '@ui/theme-store';
import { Matrix } from '@modules/qa/web/src/island/loader';
import { rememberLanguage } from './enhance';

export type Language = { tag: string; href: string; label: string; current: boolean; prompt?: Record<string, string> };
export type Config = { welcome?: import('../../../qa/web/src/island/QaChat').QaWelcome; kind: string; locale: string; documentId: string; aiEnabled: boolean; askUrl: string; languages: Language[] | null; ui: Record<string, string>; colorScheme?: string; forcedScheme?: string };
export type Translate = (key: string) => string;

// 语言名用该语言自己的写法（English、日本語…），浏览器不支持时退回服务端给的名字。
function nativeName(language: Language): string {
  try { return new Intl.DisplayNames([language.tag], { type: 'language' }).of(language.tag) ?? language.label; } catch { return language.label; }
}

export function HeaderActions({ config, t, onAsk, onAskIntent, onSearch, onSearchIntent }: { config: Config; t: Translate; onAsk: () => void; onAskIntent?: () => void; onSearch: () => void; onSearchIntent: () => void }) {
  const languages = config.languages ?? [];
  const current = languages.find((language) => language.current);
  const mac = /Mac|iPhone|iPad/.test(navigator.platform);
  return (
    <>
      {config.kind !== 'home' && (
        <div className="nw-header-context">
          <Button
            className="md:min-w-44 md:justify-start"
            endContent={<kbd className="ms-auto hidden rounded border border-border px-1 font-sans text-[11px] leading-4 text-muted md:inline">{mac ? '⌘K' : 'Ctrl K'}</kbd>}
            icon={<Icon icon={Magnifier} />}
            label={t('搜索')}
            size="sm"
            variant="secondary"
            onClick={onSearch}
            onFocus={onSearchIntent}
            onMouseEnter={onSearchIntent}
          />
          {config.aiEnabled && config.kind !== 'ask' && (
            <Button
              className="nw-ai-entry"
              icon={<Matrix className="nw-ai-mark" />}
              label={t('AI 问答')}
              size="sm"
              variant="secondary"
              onClick={onAsk}
              onFocus={onAskIntent}
              onMouseEnter={onAskIntent}
            />
          )}
        </div>
      )}
      <div className="nw-header-settings">
        {languages.length > 1 && (
          <DropdownMenu
            alignment="end"
            button={{
              className: 'nw-header-language',
              icon: <Icon icon={Globe} />,
              label: current ? nativeName(current) : config.locale,
              size: 'sm',
              variant: 'ghost',
            }}
          >
            <DropdownMenuRadioGroup
              label={t('语言')}
              value={current?.tag ?? ''}
              onChange={(key) => {
                const target = languages.find((language) => language.tag === key);
                if (!target) return;
                rememberLanguage(target.tag);
                if (!target.current) location.href = target.href;
              }}
            >
              {languages.map((language) => (
                <DropdownMenuRadioItem key={language.tag} label={nativeName(language)} value={language.tag} />
              ))}
            </DropdownMenuRadioGroup>
          </DropdownMenu>
        )}
        {!config.forcedScheme && <ThemeSwitch defaultScheme={config.colorScheme || 'system'} t={t} />}
      </div>
    </>
  );
}

// 决策模型给出的语言建议：居中弹窗，用建议语言和当前语言各写一遍，选“切换”或“保持”都会记住。
export function LanguageSuggestion({ config, t, target, onClose }: { config: Config; t: Translate; target: Language; onClose: () => void }) {
  const tt = (key: string) => target.prompt?.[key] ?? key;
  const current = (config.languages ?? []).find((language) => language.current);
  const stay = () => { if (current) rememberLanguage(current.tag); onClose(); };
  const go = () => { rememberLanguage(target.tag); location.href = target.href; };
  return (
    <Dialog isOpen padding={5} width="min(24rem, 92vw)" onOpenChange={(open) => { if (!open) stay(); }}>
      <VStack align="center" gap={4} className="text-center">
        <VStack align="center" gap={2}>
          <Globe className="size-6 text-accent" />
          <Heading level={3} accessibilityLevel={2}><span lang={target.tag}>{nativeName(target)}</span></Heading>
        </VStack>
        <VStack gap={1}>
          <Text><span lang={target.tag}>{tt('要切换到这种语言阅读吗？')}</span></Text>
          <Text color="secondary">{t('要切换到这种语言阅读吗？')}</Text>
        </VStack>
        <HStack gap={2} hAlign="center" wrap="wrap">
          <Button label={`${t('保持当前语言')} / ${tt('保持当前语言')}`} variant="secondary" onClick={stay} />
          <Button label={`${tt('切换')} / ${t('切换')}`} variant="primary" onClick={go} />
        </HStack>
      </VStack>
    </Dialog>
  );
}

// 外观只支持一种配色时不渲染（服务端已写好）；访客没选过时按站点设置的默认明暗。
function ThemeSwitch({ t, defaultScheme }: { t: Translate; defaultScheme: string }) {
  const { theme, resolvedTheme, setTheme } = useTheme(defaultScheme);
  return (
    <DropdownMenu
      alignment="end"
      button={{
        className: 'nw-header-theme',
        icon: <Icon icon={resolvedTheme === 'dark' ? Moon : Sun} />,
        isIconOnly: true,
        label: t('亮 / 暗'),
        size: 'sm',
        variant: 'ghost',
      }}
    >
      <DropdownMenuRadioGroup label={t('亮 / 暗')} value={theme} onChange={setTheme}>
        <DropdownMenuRadioItem icon={Sun} label={t('浅色')} value="light" />
        <DropdownMenuRadioItem icon={Moon} label={t('深色')} value="dark" />
        <DropdownMenuRadioItem icon={Display} label={t('跟随系统')} value="system" />
      </DropdownMenuRadioGroup>
    </DropdownMenu>
  );
}
