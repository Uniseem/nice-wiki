import { ArrowDownRegular as ArrowDown, ArrowUpRegular as ArrowUp, OpenRegular as ArrowUpRightFromSquare, CheckmarkRegular as Check, ChevronDownRegular as ChevronDown, ChevronLeftRegular as ChevronLeft, ChevronRightRegular as ChevronRight, ChevronUpRegular as ChevronUp, CopyRegular as Copy, SearchRegular as Magnifier, DismissRegular as Xmark } from '@fluentui/react-icons';
import { isValidElement, type ComponentType, type ReactNode, type SVGProps } from 'react';
import { cn } from '../dom';

export type IconComponent = ComponentType<SVGProps<SVGSVGElement>>;
export type IconName = 'chevronRight' | 'chevronLeft' | 'chevronDown' | 'chevronUp' | 'externalLink' | 'arrowUp' | 'arrowDown' | 'search' | 'check' | 'close' | 'copy';

const named: Record<IconName, IconComponent> = {
  chevronRight: ChevronRight, chevronLeft: ChevronLeft, chevronDown: ChevronDown, chevronUp: ChevronUp,
  externalLink: ArrowUpRightFromSquare, arrowUp: ArrowUp, arrowDown: ArrowDown, search: Magnifier, check: Check, close: Xmark, copy: Copy,
};

const sizes = { xs: 'size-3', sm: 'size-4', md: 'size-5', lg: 'size-6' } as const;
const colors = { inherit: '', secondary: 'text-muted', accent: 'text-accent', danger: 'text-danger', success: 'text-success', warning: 'text-warning' } as const;

export type IconSource = IconComponent | IconName | ReactNode;

// 图标统一来自 Fluent System Icons（@fluentui/react-icons）；可以传组件、内置名字或现成的元素。
export function Icon({ icon, size = 'md', color = 'inherit', className }: {
  icon: IconSource; size?: keyof typeof sizes; color?: keyof typeof colors; className?: string;
}) {
  const classes = cn('shrink-0', sizes[size], colors[color], className);
  if (typeof icon === 'string' && icon in named) {
    const Named = named[icon as IconName];
    return <Named aria-hidden className={classes} />;
  }
  if (isValidElement(icon) || icon === null || icon === undefined || typeof icon !== 'function' && typeof icon !== 'object') {
    return <span aria-hidden className={cn('inline-flex [&>svg]:size-full', classes)}>{icon as ReactNode}</span>;
  }
  const Component = icon as IconComponent;
  return <Component aria-hidden className={classes} />;
}

// 按钮、菜单项里的图标位：元素原样放进固定尺寸的槽，组件和名字交给 Icon。
export function IconSlot({ icon, className }: { icon?: IconSource; className?: string }) {
  if (!icon) return null;
  if (isValidElement(icon)) return <span aria-hidden className={cn('inline-flex shrink-0 items-center justify-center [&>svg]:size-full', className)}>{icon}</span>;
  return <Icon icon={icon} className={className} />;
}
