import { CircleCheck, CircleExclamation, CircleInfo, FileText, TriangleExclamation, Xmark } from '@gravity-ui/icons';
import { type MouseEvent, type ReactNode } from 'react';
import { cn } from '../dom';
import { kt as t } from './strings';
import { Icon, IconSlot, type IconSource } from './icon';

export function Spinner({ size = 'md', label, className, 'aria-hidden': hidden }: { size?: 'sm' | 'md' | 'lg'; label?: string; className?: string; 'aria-hidden'?: boolean }) {
  const dimension = size === 'sm' ? 'size-3.5' : size === 'lg' ? 'size-6' : 'size-4';
  return (
    <span role={hidden ? undefined : 'status'} aria-hidden={hidden} className={cn('inline-flex items-center gap-2 text-muted', className)}>
      <svg viewBox="0 0 16 16" fill="none" className={cn(dimension, 'animate-spin')} aria-hidden>
        <circle cx="8" cy="8" r="6.5" stroke="currentColor" strokeOpacity=".22" strokeWidth="2" />
        <path d="M14.5 8A6.5 6.5 0 0 0 8 1.5" stroke="currentColor" strokeWidth="2" strokeLinecap="round" />
      </svg>
      {label && <span className="sr-only">{label}</span>}
    </span>
  );
}

export function Skeleton({ width = '100%', height = '1rem', className }: { width?: string; height?: string; className?: string }) {
  return <span aria-hidden className={cn('block animate-pulse rounded bg-default', className)} style={{ width, height }} />;
}

export type TokenColor = 'default' | 'green' | 'orange' | 'yellow' | 'red' | 'blue';

// 小标记：状态、类别。数量用 Badge。
export function Token({ label, color = 'default', icon, endContent, size = 'sm', className }: {
  label: ReactNode; color?: TokenColor; icon?: IconSource; endContent?: ReactNode; size?: 'sm' | 'md'; className?: string;
}) {
  return (
    <span data-color={color} className={cn('nw-token inline-flex w-fit max-w-full shrink-0 items-center gap-1 whitespace-nowrap rounded-[5px] font-medium',
      size === 'sm' ? 'h-5 px-1.5 text-xs' : 'h-6 px-2 text-[13px]', className)}>
      <IconSlot icon={icon} className="size-3" />
      {label !== '' && <span className="truncate">{label}</span>}
      {endContent}
    </span>
  );
}

export function Badge({ label, className }: { label: ReactNode; className?: string }) {
  return <span className={cn('inline-flex h-[18px] min-w-[18px] items-center justify-center rounded-full bg-default px-1.5 text-[11px] font-semibold tabular-nums text-default-foreground', className)}>{label}</span>;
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
  const initial = [...name.trim()][0]?.toUpperCase() ?? '?';
  return <span aria-hidden className={cn('inline-flex shrink-0 items-center justify-center rounded-full bg-foreground font-semibold text-background', size === 'sm' ? 'size-6 text-[11px]' : 'size-8 text-xs', className)}>{initial}</span>;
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
      <span role="progressbar" aria-label={label} aria-valuemin={0} aria-valuemax={100} aria-valuenow={Math.round(clamped)} className="block h-1.5 overflow-hidden rounded-full bg-default">
        <span className={cn('block h-full rounded-full transition-[width] duration-300', variant === 'success' ? 'bg-success' : variant === 'warning' ? 'bg-warning' : variant === 'error' ? 'bg-danger' : 'bg-foreground')} style={{ width: `${clamped}%` }} />
      </span>
    </span>
  );
}

const bannerIcons = { info: CircleInfo, success: CircleCheck, warning: TriangleExclamation, error: CircleExclamation } as const;

// 页内提示条：图标表明性质，标题一句话说清，说明和操作可选。
export function Banner({ status = 'info', title, description, endContent, isDismissable, onDismiss, dismissLabel = t('关闭'), className }: {
  status?: 'info' | 'success' | 'warning' | 'error'; title: ReactNode; description?: ReactNode; endContent?: ReactNode;
  isDismissable?: boolean; onDismiss?: () => void; dismissLabel?: string; className?: string; container?: 'section' | 'div';
}) {
  return (
    <section role={status === 'error' ? 'alert' : 'status'} data-status={status} className={cn('nw-banner flex items-start gap-2.5 rounded-[var(--nw-radius-control)] border px-3 py-2.5 text-sm', className)}>
      <Icon icon={bannerIcons[status]} className="mt-0.5 text-[var(--nw-banner-ink)]" />
      <span className="flex min-w-0 flex-1 flex-col gap-0.5">
        <span className="font-medium text-foreground">{title}</span>
        {description && <span className="text-muted">{description}</span>}
      </span>
      {endContent && <span className="flex shrink-0 items-center gap-2 self-center">{endContent}</span>}
      {isDismissable && (
        <button type="button" aria-label={dismissLabel} onClick={onDismiss} className="nw-button -my-1 -me-1" data-variant="ghost" data-size="sm" data-icon-only>
          <Xmark />
        </button>
      )}
    </section>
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
        : onClick ? <button type="button" onClick={onClick} aria-pressed={isSelected} className={rowClass}>{body}</button>
          : <span className={rowClass}>{body}</span>}
    </li>
  );
}
