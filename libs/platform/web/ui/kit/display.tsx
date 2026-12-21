import { DocumentTextRegular as FileText, DismissRegular as Xmark } from '@fluentui/react-icons';
import {
  Avatar as FluentAvatar, Badge as FluentBadge, Button as FluentButton, CounterBadge, MessageBar, MessageBarActions, MessageBarBody, MessageBarTitle,
  ProgressBar as FluentProgressBar, Skeleton as FluentSkeleton, SkeletonItem, Spinner as FluentSpinner, mergeClasses,
} from '@fluentui/react-components';
import { type MouseEvent, type ReactNode } from 'react';
import { cn } from '../dom';
import { kt as t } from './strings';
import { IconSlot, type IconSource } from './icon';
import { useRowButtonClass } from './row';

// 转圈（Fluent 2 Spinner）：sm 用在按钮里，md 是默认，lg 用在整块加载。
export function Spinner({ size = 'md', label, className, 'aria-hidden': hidden }: { size?: 'sm' | 'md' | 'lg'; label?: string; className?: string; 'aria-hidden'?: boolean }) {
  return (
    <span role={hidden ? undefined : 'status'} aria-hidden={hidden} className={cn('inline-flex items-center gap-2', className)}>
      <FluentSpinner size={size === 'sm' ? 'extra-tiny' : size === 'lg' ? 'small' : 'tiny'} aria-hidden />
      {label && <span className="sr-only">{label}</span>}
    </span>
  );
}

export function Skeleton({ width = '100%', height = '1rem', className }: { width?: string; height?: string; className?: string }) {
  return <FluentSkeleton aria-hidden className={className} style={{ width }}><SkeletonItem style={{ height, width: '100%' }} /></FluentSkeleton>;
}

export type TokenColor = 'default' | 'green' | 'orange' | 'yellow' | 'red' | 'blue';

const tokenBadge = { default: 'informative', green: 'success', orange: 'warning', yellow: 'warning', red: 'danger', blue: 'brand' } as const;

// 小标记（Fluent 2 Badge，浅色描边）：状态、类别。数量用 Badge。
export function Token({ label, color = 'default', icon, endContent, size = 'sm', className }: {
  label: ReactNode; color?: TokenColor; icon?: IconSource; endContent?: ReactNode; size?: 'sm' | 'md'; className?: string;
}) {
  return (
    <FluentBadge appearance="tint" shape="rounded" color={tokenBadge[color]} size={size === 'sm' ? 'medium' : 'large'}
      icon={icon ? <IconSlot icon={icon} /> : undefined} className={cn('max-w-full shrink-0 whitespace-nowrap', className)}>
      {label !== '' && <span className="truncate">{label}</span>}
      {endContent}
    </FluentBadge>
  );
}

export function Badge({ label, className }: { label: ReactNode; className?: string }) {
  return <CounterBadge count={typeof label === 'number' ? label : undefined} appearance="ghost" color="informative" size="small" className={className}>{typeof label === 'number' ? undefined : label}</CounterBadge>;
}

const dotColors = { success: 'bg-success', warning: 'bg-warning', error: 'bg-danger', danger: 'bg-danger', neutral: 'bg-muted/60', accent: 'bg-foreground', info: 'bg-foreground' } as const;

export function StatusDot({ variant = 'neutral', label, isPulsing, 'aria-hidden': hidden }: { variant?: keyof typeof dotColors; label?: string; isPulsing?: boolean; 'aria-hidden'?: boolean }) {
  return (
    <span aria-hidden={hidden} role={hidden || !label ? undefined : 'img'} aria-label={hidden ? undefined : label} className="relative inline-flex size-2 shrink-0">
      {isPulsing && <span className={cn('absolute inset-0 animate-ping rounded-full opacity-60 motion-reduce:hidden', dotColors[variant])} />}
      <span className={cn('relative size-2 rounded-full', dotColors[variant])} />
    </span>
  );
}

export function Avatar({ name, size = 'sm', className }: { name: string; size?: 'sm' | 'md'; className?: string; tooltip?: boolean; 'aria-hidden'?: boolean }) {
  return <FluentAvatar aria-hidden name={name} size={size === 'sm' ? 24 : 32} color="colorful" className={className} />;
}

export function Thumbnail({ src, alt = '', className }: { src?: string; alt?: string; className?: string; 'aria-hidden'?: boolean }) {
  if (!src) return <span aria-hidden className={cn('flex size-10 shrink-0 items-center justify-center rounded-md border border-border bg-default text-muted', className)}><FileText className="size-4" /></span>;
  return <img src={src} alt={alt} loading="lazy" className={cn('size-10 shrink-0 rounded-md border border-border bg-default object-cover', className)} />;
}

export function ProgressBar({ value, label, isLabelHidden, variant = 'default', className }: { value: number; label: string; isLabelHidden?: boolean; variant?: 'default' | 'accent' | 'success' | 'warning' | 'error'; className?: string }) {
  const clamped = Math.max(0, Math.min(100, value));
  return (
    <span className={cn('flex flex-col gap-1', className)}>
      {!isLabelHidden && <span className="flex justify-between text-xs text-muted"><span>{label}</span><span className="tabular-nums">{Math.round(clamped)}%</span></span>}
      <FluentProgressBar aria-label={label} value={clamped / 100} thickness="large" color={variant === 'success' ? 'success' : variant === 'warning' ? 'warning' : variant === 'error' ? 'error' : 'brand'} />
    </span>
  );
}

const intents = { info: 'info', success: 'success', warning: 'warning', error: 'error' } as const;

// 页内提示条（Fluent 2 MessageBar）：图标表明性质，标题一句话说清，说明和操作可选。
export function Banner({ status = 'info', title, description, endContent, isDismissable, onDismiss, dismissLabel = t('关闭'), className }: {
  status?: 'info' | 'success' | 'warning' | 'error'; title: ReactNode; description?: ReactNode; endContent?: ReactNode;
  isDismissable?: boolean; onDismiss?: () => void; dismissLabel?: string; className?: string; container?: 'section' | 'div';
}) {
  return (
    <MessageBar intent={intents[status]} layout={description ? 'multiline' : 'auto'} politeness={status === 'error' ? 'assertive' : 'polite'} className={cn('min-w-0', className)}>
      <MessageBarBody>
        {description ? <><MessageBarTitle>{title}</MessageBarTitle><span className="block">{description}</span></> : title}
      </MessageBarBody>
      {(endContent || isDismissable) && (
        <MessageBarActions containerAction={isDismissable ? <FluentButton aria-label={dismissLabel} appearance="transparent" size="small" icon={<Xmark />} onClick={onDismiss} /> : undefined}>
          {endContent}
        </MessageBarActions>
      )}
    </MessageBar>
  );
}

// 空状态：说明这里会出现什么、下一步做什么。
export function EmptyState({ icon, title, description, actions, isCompact, className }: {
  icon?: IconSource; title: ReactNode; description?: ReactNode; actions?: ReactNode; isCompact?: boolean; className?: string;
}) {
  return (
    <section className={cn('flex flex-col items-center text-center', isCompact ? 'gap-2 py-6' : 'gap-3 py-12', className)}>
      {icon && <span className="flex size-10 items-center justify-center rounded-[var(--nw-radius-control)] bg-default text-muted"><IconSlot icon={icon} className="size-5" /></span>}
      <span className="flex max-w-sm flex-col gap-1">
        <span className="text-sm font-semibold text-foreground">{title}</span>
        {description && <span className="text-sm text-muted text-pretty">{description}</span>}
      </span>
      {actions && <span className="mt-1 flex flex-wrap items-center justify-center gap-2">{actions}</span>}
    </section>
  );
}

export function MetadataList({ className, children }: { className?: string; children?: ReactNode }) {
  return <dl className={cn('grid grid-cols-[minmax(6rem,auto)_1fr] gap-x-4 gap-y-2 text-sm', className)}>{children}</dl>;
}

export function MetadataListItem({ label, children }: { label: ReactNode; children?: ReactNode }) {
  return <div className="contents"><dt className="text-muted">{label}</dt><dd className="min-w-0 break-words text-foreground">{children}</dd></div>;
}

export function List({ 'aria-label': label, hasDividers, density = 'default', className, children }: {
  'aria-label'?: string; hasDividers?: boolean; density?: 'default' | 'compact'; className?: string; children?: ReactNode;
}) {
  return <ul aria-label={label} data-density={density} className={cn('group/list flex flex-col', hasDividers && 'divide-y divide-separator', className)}>{children}</ul>;
}

// 列表行：有 href 或 onClick 时整行可点。
export function ListItem({ label, description, startContent, endContent, onClick, href, isSelected, align = 'center', className }: {
  label: ReactNode; description?: ReactNode; startContent?: ReactNode; endContent?: ReactNode; onClick?: (event: MouseEvent<HTMLElement>) => void;
  href?: string; isSelected?: boolean; align?: 'center' | 'first-line'; className?: string;
}) {
  const row = useRowButtonClass();
  const body = <>
    {startContent && <span className={cn('flex shrink-0 text-muted', align === 'first-line' && 'mt-0.5')}>{startContent}</span>}
    <span className="flex min-w-0 flex-1 flex-col gap-0.5">
      <span className="truncate text-sm text-foreground">{label}</span>
      {description && <span className="truncate text-xs text-muted">{description}</span>}
    </span>
    {endContent && <span className="flex shrink-0 items-center gap-2 text-muted">{endContent}</span>}
  </>;
  const rowClass = cn('flex w-full gap-3 px-2 py-2.5 text-start group-data-[density=compact]/list:py-1.5', align === 'center' ? 'items-center' : 'items-start',
    (href || onClick) && 'rounded-[var(--nw-radius-control)] transition-colors hover:bg-foreground/[0.05]', isSelected && 'bg-foreground/[0.07]', className);
  return (
    <li className="min-w-0">
      {href ? <a href={href} onClick={onClick} aria-current={isSelected ? 'page' : undefined} className={rowClass}>{body}</a>
        : onClick ? <FluentButton appearance="transparent" onClick={onClick} aria-pressed={isSelected} className={mergeClasses(row, rowClass)}>{body}</FluentButton>
          : <span className={rowClass}>{body}</span>}
    </li>
  );
}
