import { CheckmarkRegular as Check, ChevronRightRegular as ChevronRight, MoreHorizontalRegular as Ellipsis } from '@fluentui/react-icons';
import { useRef, useState, type CSSProperties, type ReactNode } from 'react';
import { Button as AriaButton, Header, Menu, MenuItem, MenuSection, MenuTrigger, Popover, Separator, SubmenuTrigger, Tooltip as AriaTooltip, TooltipTrigger, type Key, type Selection } from 'react-aria-components';
import { cn } from '../dom';
import { buttonProps, type ButtonSize, type ButtonVariant } from './button';
import { IconSlot, type IconSource } from './icon';

export type DropdownMenuItemData = {
  label: ReactNode;
  icon?: IconSource;
  onClick?: () => void;
  isDisabled?: boolean;
  variant?: 'default' | 'destructive';
  items?: DropdownMenuOption[];
  type?: undefined;
};
export type DropdownMenuOption = DropdownMenuItemData | { type: 'divider' } | { type: 'section'; title?: ReactNode; items: DropdownMenuOption[] };

// 弹出菜单按 Fluent 2 Menu 的外观：4px 内边距、8px 圆角、细边框和 16 级阴影，悬停时用中性浅底。
const popoverClass = 'nw-pop z-[65] min-w-44 max-w-[calc(100vw-1rem)] overflow-auto rounded-[var(--nw-radius-card)] border border-transparent bg-overlay p-1 text-foreground shadow-overlay outline-none dark:border-border';
const itemClass = ({ isFocused, isDisabled }: { isFocused: boolean; isDisabled: boolean }) => cn(
  'group/item flex min-h-8 cursor-default items-center gap-2 rounded-[var(--nw-radius-control)] px-2 py-1.5 text-sm outline-none select-none',
  isFocused && 'bg-surface-secondary text-foreground', isDisabled && 'opacity-45',
);
const menuClass = 'outline-none [&:not(:has([data-menu-icon]))_[data-menu-icon-placeholder]]:hidden';
const labelText = (label: ReactNode) => (typeof label === 'string' || typeof label === 'number' ? String(label) : undefined);

// 同一个菜单里有的项带图标、有的不带时，不带的留出图标位，文字左缘对齐；整个菜单都没图标就不留。
function ItemBody({ icon, label, end }: { icon?: IconSource; label: ReactNode; end?: ReactNode }) {
  return <>
    {icon ? <span data-menu-icon="" className="inline-flex"><IconSlot icon={icon} className="size-4 text-muted group-data-[destructive]/item:text-danger" /></span>
      : <span aria-hidden data-menu-icon-placeholder="" className="size-4 shrink-0" />}
    <span className="min-w-0 flex-1 truncate">{label}</span>
    {end}
  </>;
}

function SubmenuPopover({ children }: { children: ReactNode }) {
  return <Popover offset={-4} crossOffset={-5} className={popoverClass}><Menu className={menuClass}>{children}</Menu></Popover>;
}

function renderOptions(options: DropdownMenuOption[], prefix = ''): ReactNode[] {
  return options.map((option, index) => {
    const key = `${prefix}${index}`;
    if (option.type === 'divider') return <Separator key={key} className="mx-1 my-1 border-t border-separator" />;
    if (option.type === 'section') return (
      <MenuSection key={key} className="flex flex-col">
        {option.title && <Header className="px-2 pb-1 pt-2 text-xs font-medium text-muted">{option.title}</Header>}
        {renderOptions(option.items, `${key}-`)}
      </MenuSection>
    );
    if (option.items) return (
      <SubmenuTrigger key={key}>
        <MenuItem textValue={labelText(option.label)} isDisabled={option.isDisabled} className={itemClass}>
          <ItemBody icon={option.icon} label={option.label} end={<ChevronRight aria-hidden className="size-3.5 text-muted rtl:-scale-x-100" />} />
        </MenuItem>
        <SubmenuPopover>{renderOptions(option.items, `${key}-`)}</SubmenuPopover>
      </SubmenuTrigger>
    );
    return <DropdownMenuItem key={key} label={option.label} icon={option.icon} onClick={option.onClick} isDisabled={option.isDisabled} variant={option.variant} />;
  });
}

export type MenuButton = { label: string; icon?: IconSource; variant?: ButtonVariant; size?: ButtonSize; isIconOnly?: boolean; width?: string; isDisabled?: boolean; className?: string };

function Trigger({ button, hasChevron }: { button: MenuButton; hasChevron: boolean }) {
  const trigger = (
    <AriaButton aria-label={button.label} isDisabled={button.isDisabled} {...buttonProps(button.variant ?? 'secondary', button.size ?? 'md', button.isIconOnly)} className={cn('nw-button', button.className)}
      style={button.width ? { width: button.width, justifyContent: 'flex-start' } : undefined}>
      <IconSlot icon={button.icon} />
      {!button.isIconOnly && <span data-slot="label" className="min-w-0 flex-1 truncate text-start">{button.label}</span>}
      {hasChevron && !button.isIconOnly && <ChevronRight aria-hidden className="size-3.5 rotate-90 text-muted" />}
    </AriaButton>
  );
  if (!button.isIconOnly) return trigger;
  return (
    <TooltipTrigger delay={500} closeDelay={0}>
      {trigger}
      <AriaTooltip offset={6} className="nw-pop z-[70] rounded-md bg-foreground px-2 py-1 text-xs font-medium text-background shadow-overlay">{button.label}</AriaTooltip>
    </TooltipTrigger>
  );
}

// 下拉菜单：按钮由 button 描述；内容用 items 数据，或直接写 DropdownMenuItem 等子元素。
export function DropdownMenu({ button, items, children, alignment = 'start', placement = 'below', menuWidth, hasChevron = false }: {
  button: MenuButton; items?: DropdownMenuOption[]; children?: ReactNode; alignment?: 'start' | 'end'; placement?: 'above' | 'below'; menuWidth?: string; hasChevron?: boolean;
}) {
  return (
    <MenuTrigger>
      <Trigger button={button} hasChevron={hasChevron} />
      <Popover placement={`${placement === 'above' ? 'top' : 'bottom'} ${alignment}`} offset={4} className={popoverClass} style={menuWidth ? { width: menuWidth } as CSSProperties : undefined}>
        <Menu aria-label={button.label} className={menuClass}>{items ? renderOptions(items) : children}</Menu>
      </Popover>
    </MenuTrigger>
  );
}

export function MoreMenu({ label, items, size = 'sm', alignment = 'end', isDisabled }: { label: string; items: DropdownMenuOption[]; size?: ButtonSize; alignment?: 'start' | 'end'; isDisabled?: boolean }) {
  return <DropdownMenu button={{ label, icon: <Ellipsis />, isIconOnly: true, variant: 'ghost', size, isDisabled }} alignment={alignment} items={items} />;
}

export function DropdownMenuItem({ label, icon, onClick, isDisabled, variant, id, 'aria-label': ariaLabel }: { label: ReactNode; icon?: IconSource; onClick?: () => void; isDisabled?: boolean; variant?: 'default' | 'destructive'; id?: Key; 'aria-label'?: string }) {
  return (
    <MenuItem id={id} aria-label={ariaLabel} textValue={ariaLabel ?? labelText(label)} isDisabled={isDisabled} onAction={onClick} data-destructive={variant === 'destructive' || undefined}
      className={(state) => cn(itemClass(state), variant === 'destructive' && 'text-danger')}>
      <ItemBody icon={icon} label={label} />
    </MenuItem>
  );
}

export const ContextMenuItem = DropdownMenuItem;

export function DropdownMenuDivider() {
  return <Separator className="mx-1 my-1 border-t border-separator" />;
}

// 一组菜单项。layout="row" 时横排（如右键菜单顶部的格式图标）。
export function DropdownMenuSection({ title, layout = 'column', 'aria-label': label, children }: { title?: ReactNode; layout?: 'column' | 'row'; 'aria-label'?: string; children: ReactNode }) {
  return (
    <MenuSection aria-label={label} className={cn('flex', layout === 'row' ? 'flex-row gap-0.5 px-0.5 [&>[role=menuitem]]:size-8 [&>[role=menuitem]]:justify-center [&>[role=menuitem]]:px-0' : 'flex-col')}>
      {title && <Header className="px-2 pb-1 pt-2 text-xs font-medium text-muted">{title}</Header>}
      {children}
    </MenuSection>
  );
}

export function DropdownMenuSubMenu({ label, icon, children }: { label: ReactNode; icon?: IconSource; children: ReactNode }) {
  return (
    <SubmenuTrigger>
      <MenuItem textValue={labelText(label)} className={itemClass}>
        <ItemBody icon={icon} label={label} end={<ChevronRight aria-hidden className="size-3.5 text-muted rtl:-scale-x-100" />} />
      </MenuItem>
      <SubmenuPopover>{children}</SubmenuPopover>
    </SubmenuTrigger>
  );
}

// 单选组：选中项右侧打勾。
export function DropdownMenuRadioGroup({ label, value, onChange, children }: { label: string; value: string; onChange: (value: string) => void; children: ReactNode }) {
  return (
    <MenuSection aria-label={label} selectionMode="single" selectedKeys={[value]} disallowEmptySelection
      onSelectionChange={(keys: Selection) => { if (keys !== 'all') { const [next] = [...keys]; if (next !== undefined) onChange(String(next)); } }} className="flex flex-col">
      {children}
    </MenuSection>
  );
}

export function DropdownMenuRadioItem({ value, label, icon }: { value: string; label: ReactNode; icon?: IconSource }) {
  return (
    <MenuItem id={value} textValue={labelText(label)} className={itemClass}>
      {({ isSelected }) => <ItemBody icon={icon} label={label} end={<Check aria-hidden className={cn('size-3.5', isSelected ? 'opacity-100' : 'opacity-0')} />} />}
    </MenuItem>
  );
}

// 右键菜单：在 children 区域内按右键时，于指针处打开菜单。
export function ContextMenu({ label, menuWidth = '15rem', isDisabled, onOpenChange, menuContent, children }: {
  label: string; menuWidth?: string; isDisabled?: boolean; onOpenChange?: (open: boolean) => void; menuContent: ReactNode; children: ReactNode;
}) {
  const anchor = useRef<HTMLSpanElement>(null);
  const [position, setPosition] = useState<{ x: number; y: number } | null>(null);
  const open = position !== null;
  const change = (next: boolean) => {
    if (!next) setPosition(null);
    onOpenChange?.(next);
  };
  return (
    <div className="contents" onContextMenu={(event) => {
      if (isDisabled || event.defaultPrevented) return;
      event.preventDefault();
      setPosition({ x: event.clientX, y: event.clientY });
      onOpenChange?.(true);
    }}>
      {children}
      <span ref={anchor} aria-hidden className="pointer-events-none fixed size-0" style={position ? { left: position.x, top: position.y } : undefined} />
      <Popover triggerRef={anchor} isOpen={open} onOpenChange={change} placement="bottom start" offset={2} className={popoverClass} style={{ width: menuWidth }}>
        <Menu aria-label={label} autoFocus="first" className={menuClass} onClose={() => change(false)}>{menuContent}</Menu>
      </Popover>
    </div>
  );
}
