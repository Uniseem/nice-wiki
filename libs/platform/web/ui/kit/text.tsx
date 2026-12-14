import { Children, type ElementType, type HTMLAttributes, type MouseEvent, type ReactNode } from 'react';
import { cn } from '../dom';
import { kitFormats } from './strings';

const types = {
  body: 'text-sm',
  supporting: 'text-xs',
  label: 'text-[13px] font-medium',
  code: 'font-mono text-[12.5px]',
} as const;

// 正文与说明文字。maxLines 截断，secondary 用次要文字色。
export function Text({ as: Tag = 'span', type = 'body', color, weight, maxLines, hasTabularNumbers, justify, wordBreak, className, ...rest }: HTMLAttributes<HTMLElement> & {
  as?: ElementType; type?: keyof typeof types; color?: 'primary' | 'secondary' | 'danger' | 'success' | 'warning'; weight?: 'normal' | 'medium' | 'semibold';
  maxLines?: number; hasTabularNumbers?: boolean; justify?: 'start' | 'center' | 'end'; wordBreak?: 'break-all' | 'break-word'; children?: ReactNode;
}) {
  return <Tag {...rest} className={cn(
    types[type],
    color === 'secondary' && 'text-muted', color === 'danger' && 'text-danger', color === 'success' && 'text-success', color === 'warning' && 'text-warning',
    weight === 'semibold' && 'font-semibold', weight === 'medium' && 'font-medium',
    maxLines === 1 && 'block truncate', maxLines !== undefined && maxLines > 1 && 'line-clamp-2',
    hasTabularNumbers && 'tabular-nums', justify === 'center' && 'text-center', justify === 'end' && 'text-end',
    wordBreak === 'break-all' && 'break-all', wordBreak === 'break-word' && 'break-words',
    className,
  )} />;
}

const headingSizes: Record<number, string> = {
  1: 'text-xl font-semibold tracking-tight',
  2: 'text-lg font-semibold tracking-tight',
  3: 'text-[15px] font-semibold',
  4: 'text-sm font-semibold',
  5: 'text-[13px] font-semibold',
  6: 'text-xs font-semibold text-muted',
};

// level 决定字号，accessibilityLevel 决定标题层级（默认相同）。
export function Heading({ level = 2, accessibilityLevel, maxLines, className, ...rest }: HTMLAttributes<HTMLHeadingElement> & {
  level?: 1 | 2 | 3 | 4 | 5 | 6; accessibilityLevel?: 1 | 2 | 3 | 4 | 5 | 6; maxLines?: number; children?: ReactNode;
}) {
  const Tag = `h${accessibilityLevel ?? level}` as ElementType;
  return <Tag {...rest} className={cn('text-foreground text-balance', headingSizes[level], maxLines === 1 && 'truncate', className)} />;
}

export function Link({ href, onClick, download, className, children, target, rel }: {
  href: string; onClick?: (event: MouseEvent<HTMLAnchorElement>) => void; download?: string | boolean; className?: string; children?: ReactNode; target?: string; rel?: string;
}) {
  return <a href={href} onClick={onClick} download={download === true ? '' : download || undefined} target={target} rel={rel}
    className={cn('font-medium text-foreground underline decoration-foreground/30 underline-offset-4 transition-colors hover:decoration-foreground', className)}>{children}</a>;
}

export function Timestamp({ value, format = 'datetime', className }: { value: string | number | Date; format?: 'relative' | 'date' | 'time' | 'datetime'; className?: string }) {
  const formats = kitFormats();
  const text = format === 'relative' ? formats.relative(value) : format === 'date' ? formats.date(value) : format === 'time' ? formats.time(value) : formats.dateTime(value);
  const iso = new Date(value).toISOString();
  return <time dateTime={iso} title={formats.dateTime(value)} className={cn('whitespace-nowrap text-xs text-muted tabular-nums', className)}>{text}</time>;
}

export function Breadcrumbs({ label, className, children }: { label: string; className?: string; children?: ReactNode }) {
  const items = Children.toArray(children).filter((child) => child !== '');
  return (
    <nav aria-label={label} className={cn('min-w-0', className)}>
      <ol className="flex min-w-0 items-center gap-1.5 text-sm">
        {items.map((item, index) => (
          <li key={index} className={cn('flex min-w-0 items-center gap-1.5', index < items.length - 1 && 'shrink-0')}>
            {index > 0 && <span aria-hidden className="text-muted/60">/</span>}
            {item}
          </li>
        ))}
      </ol>
    </nav>
  );
}

export function BreadcrumbItem({ href, onClick, isCurrent, children }: {
  href?: string; onClick?: (event: MouseEvent<HTMLAnchorElement>) => void; isCurrent?: boolean; children?: ReactNode;
}) {
  if (isCurrent || !href) return <span aria-current={isCurrent ? 'page' : undefined} className={cn('min-w-0 truncate', isCurrent ? 'font-medium text-foreground' : 'text-muted')}>{children}</span>;
  return <a href={href} onClick={onClick} className="min-w-0 truncate text-muted transition-colors hover:text-foreground">{children}</a>;
}
