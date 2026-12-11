import { Banner } from '@astryxdesign/core/Banner';
import { Button } from '@astryxdesign/core/Button';
import { Card } from '@astryxdesign/core/Card';
import { Center } from '@astryxdesign/core/Center';
import { Dialog, DialogHeader } from '@astryxdesign/core/Dialog';
import { Divider } from '@astryxdesign/core/Divider';
import { EmptyState } from '@astryxdesign/core/EmptyState';
import { VStack, HStack } from '@astryxdesign/core/Layout';
import { Skeleton } from '@astryxdesign/core/Skeleton';
import { Spinner } from '@astryxdesign/core/Spinner';
import { Tab, TabList } from '@astryxdesign/core/TabList';
import { Heading, Text } from '@astryxdesign/core/Text';
import { Token } from '@astryxdesign/core/Token';
import { useId, type ReactNode } from 'react';
import { errorText } from './api';
import { cn } from './hooks';
import { t } from './i18n';

// 各后台页面共用的版式：页头、分区卡片、空状态、加载与错误。

export function PageHeader({ title, description, actions, children }: { title: ReactNode; description?: ReactNode; actions?: ReactNode; children?: ReactNode }) {
  return (
    <HStack as="header" gap={4} align="center" hAlign="between" wrap="wrap" className="min-w-0">
      <VStack gap={1} className="min-w-0">
        <Heading level={1}>{title}</Heading>
        {description && <Text color="secondary" className="max-w-3xl">{description}</Text>}
        {children}
      </VStack>
      {actions && <HStack gap={2} wrap="wrap" align="center" className="shrink-0">{actions}</HStack>}
    </HStack>
  );
}

export function PageTabs({ label, value, onChange, tabs }: {
  label: string; value: string; onChange: (value: string) => void;
  tabs: { id: string; label: string; content: ReactNode; endContent?: ReactNode; keepMounted?: boolean }[];
}) {
  const prefix = useId();
  return (
    <VStack gap={5} className="min-w-0">
      <TabList role="tablist" aria-label={label} value={value} onChange={onChange} hasDivider>
        {tabs.map((tab) => (
          <Tab key={tab.id} id={`${prefix}-${tab.id}`} panelId={`${prefix}-panel-${tab.id}`}
            value={tab.id} label={tab.label} endContent={tab.endContent} />
        ))}
      </TabList>
      {tabs.map((tab) => (
        <section key={tab.id} id={`${prefix}-panel-${tab.id}`} aria-labelledby={`${prefix}-${tab.id}`} role="tabpanel" hidden={tab.id !== value}>
          {(tab.id === value || tab.keepMounted) && tab.content}
        </section>
      ))}
    </VStack>
  );
}

export function FormSaveBar({ busy, dirty, canSave = dirty, label = t('保存更改') }: {
  busy: boolean; dirty: boolean; canSave?: boolean; label?: string;
}) {
  return (
    <HStack align="center" hAlign="end" gap={3} wrap="wrap">
      {dirty && <Text color="secondary" type="supporting">{t('有未保存的更改')}</Text>}
      <Button label={label} type="submit" variant="primary" isDisabled={!canSave} isLoading={busy} />
    </HStack>
  );
}

export function Panel({ title, description, actions, footer, children, className }: {
  title?: ReactNode; description?: ReactNode; actions?: ReactNode; footer?: ReactNode; children?: ReactNode; className?: string;
}) {
  return (
    <Card padding={0} className={className}>
      <VStack gap={5} padding={5}>
        {(title || description || actions) && (
          <HStack align="start" wrap="wrap" hAlign="between" gap={3}>
            {(title || description) && <VStack gap={1} className="min-w-0 flex-1">
              {title && <Heading level={3} accessibilityLevel={2}>{title}</Heading>}
              {description && <Text color="secondary">{description}</Text>}
            </VStack>}
            {actions && <HStack gap={2} wrap="wrap" align="center">{actions}</HStack>}
          </HStack>
        )}
        {children}
        {footer && <VStack gap={3}><Divider /><HStack gap={2} hAlign="end" wrap="wrap">{footer}</HStack></VStack>}
      </VStack>
    </Card>
  );
}

export function PageDialog({ title, children, onClose, width = 'min(32rem, 94vw)', isForm = false }: {
  title: ReactNode; children: ReactNode; onClose: () => void; width?: string; isForm?: boolean;
}) {
  const onOpenChange = (open: boolean) => { if (!open) onClose(); };
  return (
    <Dialog isOpen onOpenChange={onOpenChange} width={width} maxHeight="88dvh" purpose={isForm ? 'form' : 'info'} padding={5}>
      <VStack gap={4} className="min-h-0">
        <DialogHeader title={title} onOpenChange={onOpenChange} className="p-0 shrink-0" hasDivider={false} />
        {children}
      </VStack>
    </Dialog>
  );
}

export function EmptyBlock({ icon, title, description, action, className }: { icon?: ReactNode; title: string; description?: string; action?: ReactNode; className?: string }) {
  return <VStack className={className}><EmptyState icon={icon} title={title} description={description} actions={action} /></VStack>;
}

export function LoadingBlock({ lines = 4, className }: { lines?: number; className?: string }) {
  return <VStack gap={3} className={className} aria-busy="true" aria-label={t('加载中')}>
    {Array.from({ length: lines }, (_, index) => <Skeleton key={index} height="1rem" width={index === 0 ? '33%' : index % 3 === 2 ? '66%' : '100%'} />)}
  </VStack>;
}

export function CenteredSpinner({ label = t('加载中…') }: { label?: string }) {
  return <Center className="min-h-40"><Spinner label={label} /></Center>;
}

export function ErrorBlock({ error, title = t('加载失败'), onRetry }: { error: unknown; title?: ReactNode; onRetry?: () => void }) {
  return <Banner status="error" title={title} description={errorText(error)}
    endContent={onRetry && <Button label={t('重试')} variant="secondary" size="sm" onClick={onRetry} />} />;
}

export function Notice({ status = 'default', title, children, className }: { status?: 'default' | 'accent' | 'success' | 'warning' | 'danger'; title?: ReactNode; children?: ReactNode; className?: string }) {
  const tone = status === 'danger' ? 'error' : status === 'warning' || status === 'success' ? status : 'info';
  return <VStack className={className}><Banner status={tone} title={title ?? children} description={title ? children : undefined} /></VStack>;
}

type Tone = 'default' | 'accent' | 'success' | 'warning' | 'danger';
const tokenColor: Record<Tone, 'default' | 'blue' | 'green' | 'yellow' | 'red'> = {
  default: 'default', accent: 'blue', success: 'green', warning: 'yellow', danger: 'red',
};
export function StatusChip({ tone = 'default', children }: { tone?: Tone; children: ReactNode }) {
  return <Token color={tokenColor[tone]} label={typeof children === 'string' || typeof children === 'number' ? String(children) : ''} size="sm" endContent={typeof children === 'string' || typeof children === 'number' ? undefined : children} />;
}

export function Stat({ label, value, hint, icon }: { label: ReactNode; value: ReactNode; hint?: ReactNode; icon?: ReactNode }) {
  return (
    <Card className="gap-2 p-4 sm:p-5">
      <div className="flex items-center justify-between gap-2 text-sm text-muted">
        <span className="min-w-0 truncate">{label}</span>
        {icon && <span className="text-muted [&>svg]:size-4">{icon}</span>}
      </div>
      <div className="text-2xl font-semibold tracking-tight text-foreground tabular-nums sm:text-3xl">{value}</div>
      {hint && <div className="text-xs text-muted">{hint}</div>}
    </Card>
  );
}

// 小号计数块：放在卡片里的并排数字。
export function MiniStat({ label, value, tone = 'default' }: { label: ReactNode; value: ReactNode; tone?: Tone }) {
  const color = { default: 'text-foreground', accent: 'text-accent', success: 'text-success', warning: 'text-warning', danger: 'text-danger' }[tone];
  return (
    <div className="rounded-xl border border-border bg-surface-secondary/60 px-4 py-3">
      <div className="text-xs text-muted">{label}</div>
      <div className={cn('mt-1 text-2xl font-semibold tabular-nums', color)}>{value}</div>
    </div>
  );
}

// 键值对列表，用于详情区。
export function Details({ items, className }: { items: [ReactNode, ReactNode][]; className?: string }) {
  return (
    <dl className={cn('grid grid-cols-[minmax(6rem,auto)_1fr] gap-x-4 gap-y-2 text-sm', className)}>
      {items.map(([key, value], index) => (
        <div key={index} className="contents">
          <dt className="text-muted">{key}</dt>
          <dd className="min-w-0 break-words text-foreground">{value}</dd>
        </div>
      ))}
    </dl>
  );
}

export function Mono({ children, className }: { children: ReactNode; className?: string }) {
  return <code className={cn('rounded-md bg-default px-1.5 py-0.5 font-mono text-xs text-foreground break-all', className)}>{children}</code>;
}
