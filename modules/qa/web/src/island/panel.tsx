import { BottomSheet } from '@astryxdesign/core/BottomSheet';
import { Button } from '@astryxdesign/core/Button';
import { DialogHeader } from '@astryxdesign/core/Dialog';
import { InternationalizationProvider } from '@astryxdesign/core/i18n';
import { Icon } from '@astryxdesign/core/Icon';
import { VStack } from '@astryxdesign/core/Layout';
import { Theme } from '@astryxdesign/core/theme';
import { Tooltip } from '@astryxdesign/core/Tooltip';
import { neutralTheme } from '@astryxdesign/theme-neutral/built';
import { loadAstryxMessages } from '@ui/astryx-i18n';
import { cn, useMediaQuery } from '@ui/dom';
import { ChevronsCollapseUpRight, ChevronsExpandUpRight, Xmark } from '@gravity-ui/icons';
import { useEffect, useState, useSyncExternalStore, type ReactNode } from 'react';
import { Matrix } from './loader';
import { type QaWelcome, QaChat, type Translate } from './QaChat';

function observeMode(notify: () => void) {
  const observer = new MutationObserver(notify);
  observer.observe(document.documentElement, { attributeFilter: ['class'] });
  return () => observer.disconnect();
}

const readMode = () => document.documentElement.classList.contains('dark') ? 'dark' : 'light';

function ChatTheme({ locale, children }: { locale: string; children: ReactNode }) {
  const mode = useSyncExternalStore(observeMode, readMode);
  const [messages, setMessages] = useState<Record<string, Record<string, string>>>();
  useEffect(() => {
    let active = true;
    void loadAstryxMessages(locale).then((value) => { if (active) setMessages(value); });
    return () => { active = false; };
  }, [locale]);
  return (
    <InternationalizationProvider locale={locale} messages={messages}>
      <Theme theme={neutralTheme} mode={mode}>
        <VStack className="min-h-0 min-w-0 flex-1">{children}</VStack>
      </Theme>
    </InternationalizationProvider>
  );
}

type PanelProps = { open: boolean; onOpenChange: (open: boolean) => void; locale: string; t: Translate; documentId?: string; pageTitle?: string };

// 问答面板本体，由 index.tsx 按需加载：宽屏是右下角浮出的对话窗（不遮挡正文，可以边看边问），窄屏从底部弹出。
export function QaPanel(props: PanelProps) {
  const wide = useMediaQuery('(min-width: 640px)');
  return <ChatTheme locale={props.locale}>{wide ? <FloatingWindow {...props} /> : <MobileSheet {...props} />}</ChatTheme>;
}

// 放大状态在本标签页内记住，重新打开面板时保持。
const largeKey = 'nw-qa-large';

function FloatingWindow({ open, onOpenChange, locale, t, documentId, pageTitle }: PanelProps) {
  const [large, setLarge] = useState(() => { try { return sessionStorage.getItem(largeKey) === '1'; } catch { return false; } });
  const toggle = () => {
    setLarge(!large);
    try { sessionStorage.setItem(largeKey, large ? '0' : '1'); } catch { /* 隐私模式 */ }
  };
  useEffect(() => {
    if (!open) return;
    const onKey = (event: KeyboardEvent) => { if (event.key === 'Escape') onOpenChange(false); };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, [open, onOpenChange]);
  const label = large ? t('还原') : t('放大');
  return (
    <section
      aria-label={t('AI 问答')}
      className={cn(
        'nw-qa-window fixed bottom-5 end-5 z-50 flex max-h-[calc(100dvh-2.5rem)] max-w-[calc(100vw-2.5rem)] origin-bottom-right flex-col overflow-hidden rounded-3xl border border-border transition-[opacity,transform,width,height] duration-300 ease-[cubic-bezier(.2,.8,.2,1)] motion-reduce:transition-none rtl:origin-bottom-left',
        large ? 'h-[max(75dvh,min(44rem,calc(100dvh-2.5rem)))] w-[max(75vw,27rem)]' : 'h-[min(44rem,calc(100dvh-2.5rem))] w-[27rem]',
        open ? 'translate-y-0 scale-100 opacity-100' : 'pointer-events-none translate-y-4 scale-95 opacity-0',
      )}
      inert={!open}
      role="dialog"
    >
      <header className="flex items-center gap-2.5 border-b border-separator py-3 pe-4 ps-2.5">
        <Tooltip content={label} delay={400}>
          <Button
            icon={large ? <ChevronsCollapseUpRight className="-scale-x-100 rtl:scale-x-100" /> : <ChevronsExpandUpRight className="-scale-x-100 rtl:scale-x-100" />}
            isIconOnly
            label={label}
            size="sm"
            variant="ghost"
            onClick={toggle}
          />
        </Tooltip>
        <h2 className="flex flex-1 items-center gap-2 text-sm font-semibold text-foreground"><Matrix className="nw-ai-mark" />{t('AI 问答')}</h2>
        <Button icon={<Icon icon={Xmark} />} isIconOnly label={t('关闭')} size="sm" variant="ghost" onClick={() => onOpenChange(false)} />
      </header>
      <QaChat key={`${locale}:${documentId ?? ''}`} autoFocus={open} documentId={documentId} locale={locale} pageTitle={pageTitle} t={t} />
    </section>
  );
}

// 窄屏的底部面板，使用 Astryx BottomSheet。
function MobileSheet({ open, onOpenChange, locale, t, documentId, pageTitle }: PanelProps) {
  return (
    <BottomSheet height="tall" isOpen={open} label={t('AI 问答')} padding={0} onOpenChange={onOpenChange}>
      <VStack className="h-[80dvh] overflow-hidden">
        <DialogHeader title={t('AI 问答')} onOpenChange={onOpenChange} />
        <QaChat key={`${locale}:${documentId ?? ''}`} documentId={documentId} locale={locale} pageTitle={pageTitle} t={t} />
      </VStack>
    </BottomSheet>
  );
}

// 独立页与文档浮窗共享会话，正文和输入框直接布局在页面上。
export function QaInlineChat({ locale, t, welcome }: { locale: string; t: Translate; welcome?: QaWelcome }) {
  return (
    <ChatTheme locale={locale}><QaChat key={locale} fullPage locale={locale} t={t} welcome={welcome} /></ChatTheme>
  );
}
