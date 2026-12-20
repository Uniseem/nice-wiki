import { type CSSProperties, type ElementType, type HTMLAttributes, type ReactNode, type Ref } from 'react';
import { cn } from '../dom';

// 间距按 4px 一档，写成完整类名让 Tailwind 扫描得到。
const gaps: Record<number, string> = { 0: 'gap-0', 0.5: 'gap-0.5', 1: 'gap-1', 1.5: 'gap-1.5', 2: 'gap-2', 2.5: 'gap-2.5', 3: 'gap-3', 4: 'gap-4', 5: 'gap-5', 6: 'gap-6', 8: 'gap-8', 10: 'gap-10' };
const paddings: Record<number, string> = { 0: 'p-0', 1: 'p-1', 2: 'p-2', 3: 'p-3', 4: 'p-4', 5: 'p-5', 6: 'p-6', 8: 'p-8' };
const paddingsX: Record<number, string> = { 0: 'px-0', 1: 'px-1', 2: 'px-2', 3: 'px-3', 4: 'px-4', 5: 'px-5', 6: 'px-6', 8: 'px-8' };
const paddingsY: Record<number, string> = { 0: 'py-0', 1: 'py-1', 2: 'py-2', 3: 'py-3', 4: 'py-4', 5: 'py-5', 6: 'py-6', 8: 'py-8' };
const items = { start: 'items-start', center: 'items-center', end: 'items-end', stretch: 'items-stretch', baseline: 'items-baseline' } as const;
const justify = { start: 'justify-start', center: 'justify-center', end: 'justify-end', between: 'justify-between' } as const;

type StackProps = Omit<HTMLAttributes<HTMLElement>, 'align'> & {
  as?: ElementType;
  gap?: number;
  padding?: number;
  paddingInline?: number;
  paddingBlock?: number;
  wrap?: 'wrap' | 'nowrap';
  width?: string;
  maxWidth?: string;
  isScrollable?: boolean;
  ref?: Ref<HTMLElement>;
  children?: ReactNode;
};

function stackClass({ gap, padding, paddingInline, paddingBlock, wrap, isScrollable }: StackProps) {
  return cn(
    gap !== undefined && gaps[gap],
    padding !== undefined && paddings[padding],
    paddingInline !== undefined && paddingsX[paddingInline],
    paddingBlock !== undefined && paddingsY[paddingBlock],
    wrap === 'wrap' && 'flex-wrap',
    isScrollable && 'min-h-0 overflow-auto',
  );
}

function sizeStyle(style: CSSProperties | undefined, width?: string, maxWidth?: string): CSSProperties | undefined {
  if (!width && !maxWidth) return style;
  return { ...style, ...(width ? { width } : {}), ...(maxWidth ? { maxWidth } : {}) };
}

// 横排：align 管上下对齐，hAlign 管左右分布。
export function HStack({ as: Tag = 'div', align, hAlign, className, style, gap, padding, paddingInline, paddingBlock, wrap, width, maxWidth, isScrollable, ...rest }: StackProps & {
  align?: keyof typeof items; hAlign?: keyof typeof justify;
}) {
  return <Tag {...rest} style={sizeStyle(style, width, maxWidth)}
    className={cn('flex flex-row', stackClass({ gap, padding, paddingInline, paddingBlock, wrap, isScrollable }), align && items[align], hAlign && justify[hAlign], className)} />;
}

// 竖排：align / hAlign 都管左右对齐，vAlign 管上下分布。
export function VStack({ as: Tag = 'div', align, hAlign, vAlign, className, style, gap, padding, paddingInline, paddingBlock, wrap, width, maxWidth, isScrollable, ...rest }: StackProps & {
  align?: keyof typeof items; hAlign?: keyof typeof items; vAlign?: keyof typeof justify;
}) {
  const cross = hAlign ?? align;
  return <Tag {...rest} style={sizeStyle(style, width, maxWidth)}
    className={cn('flex flex-col', stackClass({ gap, padding, paddingInline, paddingBlock, wrap, isScrollable }), cross && items[cross], vAlign && justify[vAlign], className)} />;
}

export function Center({ as: Tag = 'div', className, minHeight, padding, axis: _axis, style, ...rest }: HTMLAttributes<HTMLElement> & {
  as?: ElementType; minHeight?: string; padding?: number; axis?: 'both' | 'horizontal' | 'vertical'; children?: ReactNode;
}) {
  return <Tag {...rest} style={minHeight ? { ...style, minHeight } : style}
    className={cn('flex items-center justify-center', padding !== undefined && paddings[padding], className)} />;
}

const columnClasses: Record<number, string> = { 1: 'sm:grid-cols-1', 2: 'sm:grid-cols-2', 3: 'sm:grid-cols-2 lg:grid-cols-3', 4: 'sm:grid-cols-2 lg:grid-cols-4' };

// 网格：columns 传数字是固定列数；传 { minWidth, max } 时按最小列宽自动换行，最多 max 列。
export function Grid({ columns = 2, gap = 4, className, children }: {
  columns?: number | { minWidth: number; max?: number }; gap?: number; className?: string; children?: ReactNode;
}) {
  if (typeof columns === 'number') return <div className={cn('grid grid-cols-1', columnClasses[columns], gaps[gap], className)}>{children}</div>;
  const { minWidth, max = 12 } = columns;
  const style = { gridTemplateColumns: `repeat(auto-fill, minmax(min(100%, max(${minWidth}px, calc((100% - ${max - 1} * var(--nw-grid-gap)) / ${max}))), 1fr))`, '--nw-grid-gap': `${gap * 0.25}rem` } as CSSProperties;
  return <div className={cn('grid', gaps[gap], className)} style={style}>{children}</div>;
}

export function Divider({ className, orientation = 'horizontal' }: { className?: string; orientation?: 'horizontal' | 'vertical' }) {
  return orientation === 'vertical'
    ? <span role="separator" aria-orientation="vertical" className={cn('w-px self-stretch bg-separator', className)} />
    : <hr className={cn('border-0 border-t border-separator', className)} />;
}

export function Card({ padding = 5, width, height, className, children, ...rest }: HTMLAttributes<HTMLElement> & {
  padding?: number; width?: string; height?: string; children?: ReactNode;
}) {
  return <section {...rest} style={width || height ? { width, height } : undefined}
    className={cn('nw-card flex flex-col border border-transparent bg-surface shadow-[0_0_2px_rgb(0_0_0/0.12),0_2px_4px_rgb(0_0_0/0.14)] dark:border-border dark:shadow-none', paddings[padding], className)}>{children}</section>;
}

export function ClickableCard({ label, onClick, padding = 0, className, children }: {
  label: string; onClick: () => void; padding?: number; className?: string; children?: ReactNode;
}) {
  return (
    <button type="button" aria-label={label} onClick={onClick}
      className={cn('nw-card flex flex-col overflow-hidden border border-transparent bg-surface text-start shadow-[0_0_2px_rgb(0_0_0/0.12),0_2px_4px_rgb(0_0_0/0.14)] transition-[background-color,box-shadow] hover:bg-surface-secondary hover:shadow-[0_0_2px_rgb(0_0_0/0.12),0_4px_8px_rgb(0_0_0/0.14)] dark:border-border dark:shadow-none', paddings[padding], className)}>
      {children}
    </button>
  );
}
