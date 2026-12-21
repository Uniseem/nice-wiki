import {
  Menu, MenuDivider, MenuGroup, MenuGroupHeader, MenuItem, MenuItemRadio, MenuList, MenuPopover, MenuTrigger,
  Tooltip as FluentTooltip, Button as FluentButton, makeStyles, mergeClasses, tokens, type MenuProps, type PositioningImperativeRef,
} from '@fluentui/react-components';
import { ChevronDownRegular as ChevronDown, MoreHorizontalRegular as Ellipsis } from '@fluentui/react-icons';
import { createContext, useContext, useEffect, useId, useRef, useState, type ReactNode } from 'react';
import { type ButtonSize, type ButtonVariant } from './button';
import { IconSlot, type IconSource } from './icon';

// 菜单全部用 Fluent 2 原生 Menu：触发按钮、弹层、菜单项、分组、单选项和子菜单都由 Fluent 渲染。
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

const appearance = { primary: 'primary', secondary: 'secondary', ghost: 'subtle', outline: 'outline', destructive: 'primary' } as const;
const fluentSize = { sm: 'small', md: 'medium', lg: 'large' } as const;

const useStyles = makeStyles({
  danger: { color: tokens.colorPaletteRedForeground1, ':hover': { color: tokens.colorPaletteRedForeground1 } },
  row: { display: 'flex', flexDirection: 'row', gap: '2px', padding: '0 2px' },
  rowItem: { minWidth: '32px', width: '32px', justifyContent: 'center', paddingInline: 0 },
  label: { minWidth: 0, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap', flex: 1, textAlign: 'start' },
});

// 单选组把选中值和回调交给内部的单选项。
const RadioContext = createContext<{ name: string } | null>(null);

function renderOptions(options: DropdownMenuOption[], prefix = ''): ReactNode[] {
  return options.map((option, index) => {
    const key = `${prefix}${index}`;
    if (option.type === 'divider') return <MenuDivider key={key} />;
    if (option.type === 'section') return (
      <MenuGroup key={key}>
        {option.title && <MenuGroupHeader>{option.title}</MenuGroupHeader>}
        {renderOptions(option.items, `${key}-`)}
      </MenuGroup>
    );
    if (option.items) return <DropdownMenuSubMenu key={key} label={option.label} icon={option.icon}>{renderOptions(option.items, `${key}-`)}</DropdownMenuSubMenu>;
    return <DropdownMenuItem key={key} label={option.label} icon={option.icon} onClick={option.onClick} isDisabled={option.isDisabled} variant={option.variant} />;
  });
}

export type MenuButton = { label: string; icon?: IconSource; variant?: ButtonVariant; size?: ButtonSize; isIconOnly?: boolean; width?: string; isDisabled?: boolean; className?: string };

function Trigger({ button, hasChevron }: { button: MenuButton; hasChevron: boolean }) {
  const styles = useStyles();
  const icon = button.icon ? <IconSlot icon={button.icon} /> : undefined;
  const trigger = (
    <FluentButton
      appearance={appearance[button.variant ?? 'secondary']}
      size={fluentSize[button.size ?? 'md']}
      icon={icon}
      disabled={button.isDisabled}
      aria-label={button.isIconOnly ? button.label : undefined}
      className={button.className}
      style={button.width ? { width: button.width, justifyContent: 'flex-start' } : undefined}
      iconPosition="before"
    >
      {!button.isIconOnly && <span data-slot="label" className={styles.label}>{button.label}</span>}
      {hasChevron && !button.isIconOnly && <ChevronDown aria-hidden fontSize={12} />}
    </FluentButton>
  );
  if (!button.isIconOnly) return trigger;
  return <FluentTooltip content={button.label} relationship="description" withArrow showDelay={500} hideDelay={0}>{trigger}</FluentTooltip>;
}

// 下拉菜单：按钮由 button 描述；内容用 items 数据，或直接写 DropdownMenuItem 等子元素。
export function DropdownMenu({ button, items, children, alignment = 'start', placement = 'below', menuWidth, hasChevron = false }: {
  button: MenuButton; items?: DropdownMenuOption[]; children?: ReactNode; alignment?: 'start' | 'end'; placement?: 'above' | 'below'; menuWidth?: string; hasChevron?: boolean;
}) {
  return (
    <Menu positioning={{ position: placement, align: alignment === 'end' ? 'end' : 'start' }} hasIcons={hasAnyIcon(items, children)}>
      <MenuTrigger disableButtonEnhancement>
        <Trigger button={button} hasChevron={hasChevron} />
      </MenuTrigger>
      <MenuPopover style={menuWidth ? { width: menuWidth, maxWidth: 'calc(100vw - 1rem)' } : undefined}>
        <MenuList>{items ? renderOptions(items) : children}</MenuList>
      </MenuPopover>
    </Menu>
  );
}

// 同一个菜单里有的项带图标、有的不带时，Fluent 的 hasIcons 让不带的留出图标位，文字左缘对齐。
function hasAnyIcon(items?: DropdownMenuOption[], children?: ReactNode): boolean | undefined {
  if (!items) return children ? undefined : false;
  const walk = (list: DropdownMenuOption[]): boolean => list.some((item) => (item.type === 'section' ? walk(item.items) : item.type !== 'divider' && (!!item.icon || (item.items ? walk(item.items) : false))));
  return walk(items);
}

export function MoreMenu({ label, items, size = 'sm', alignment = 'end', isDisabled }: { label: string; items: DropdownMenuOption[]; size?: ButtonSize; alignment?: 'start' | 'end'; isDisabled?: boolean }) {
  return <DropdownMenu button={{ label, icon: <Ellipsis />, isIconOnly: true, variant: 'ghost', size, isDisabled }} alignment={alignment} items={items} />;
}

export function DropdownMenuItem({ label, icon, onClick, isDisabled, variant, 'aria-label': ariaLabel }: { label: ReactNode; icon?: IconSource; onClick?: () => void; isDisabled?: boolean; variant?: 'default' | 'destructive'; id?: string | number; 'aria-label'?: string }) {
  const styles = useStyles();
  const row = useContext(RowContext);
  return (
    <MenuItem
      aria-label={ariaLabel}
      icon={icon ? <IconSlot icon={icon} /> : undefined}
      disabled={isDisabled}
      onClick={onClick}
      className={mergeClasses(variant === 'destructive' && styles.danger, row && styles.rowItem)}
    >
      {label}
    </MenuItem>
  );
}

export const ContextMenuItem = DropdownMenuItem;

export function DropdownMenuDivider() {
  return <MenuDivider />;
}

const RowContext = createContext(false);

// 一组菜单项。layout="row" 时横排（如右键菜单顶部的格式图标）。
export function DropdownMenuSection({ title, layout = 'column', 'aria-label': label, children }: { title?: ReactNode; layout?: 'column' | 'row'; 'aria-label'?: string; children: ReactNode }) {
  const styles = useStyles();
  return (
    <MenuGroup aria-label={label} className={layout === 'row' ? styles.row : undefined}>
      {title && <MenuGroupHeader>{title}</MenuGroupHeader>}
      <RowContext.Provider value={layout === 'row'}>{children}</RowContext.Provider>
    </MenuGroup>
  );
}

export function DropdownMenuSubMenu({ label, icon, children }: { label: ReactNode; icon?: IconSource; children: ReactNode }) {
  return (
    <Menu>
      <MenuTrigger disableButtonEnhancement>
        <MenuItem icon={icon ? <IconSlot icon={icon} /> : undefined}>{label}</MenuItem>
      </MenuTrigger>
      <MenuPopover>
        <MenuList>{children}</MenuList>
      </MenuPopover>
    </Menu>
  );
}

// 单选组：Fluent 的 MenuItemRadio，选中值由这一层 MenuList 的 checkedValues 管理，选中项带勾。
export function DropdownMenuRadioGroup({ label, value, onChange, children }: { label: string; value: string; onChange: (value: string) => void; children: ReactNode }) {
  const name = useId();
  return (
    <RadioContext.Provider value={{ name }}>
      <MenuList aria-label={label} hasCheckmarks checkedValues={{ [name]: [value] }} onCheckedValueChange={(_, data) => { const [next] = data.checkedItems; if (next !== undefined) onChange(next); }}>
        {children}
      </MenuList>
    </RadioContext.Provider>
  );
}

export function DropdownMenuRadioItem({ value, label, icon }: { value: string; label: ReactNode; icon?: IconSource }) {
  const radio = useContext(RadioContext);
  return <MenuItemRadio name={radio?.name ?? 'radio'} value={value} icon={icon ? <IconSlot icon={icon} /> : undefined}>{label}</MenuItemRadio>;
}

// 右键菜单：在 children 区域内按右键时，于指针处打开 Fluent 菜单。
export function ContextMenu({ label, menuWidth = '15rem', isDisabled, onOpenChange, menuContent, children }: {
  label: string; menuWidth?: string; isDisabled?: boolean; onOpenChange?: (open: boolean) => void; menuContent: ReactNode; children: ReactNode;
}) {
  const [open, setOpen] = useState(false);
  const positioning = useRef<PositioningImperativeRef>(null);
  const point = useRef({ x: 0, y: 0 });
  useEffect(() => {
    if (!open) return;
    const { x, y } = point.current;
    positioning.current?.setTarget({ getBoundingClientRect: () => ({ x, y, top: y, left: x, bottom: y, right: x, width: 0, height: 0, toJSON: () => ({}) }) });
  }, [open]);
  const change: MenuProps['onOpenChange'] = (_, data) => {
    setOpen(data.open);
    onOpenChange?.(data.open);
  };
  return (
    <div className="contents" onContextMenu={(event) => {
      if (isDisabled || event.defaultPrevented) return;
      event.preventDefault();
      point.current = { x: event.clientX, y: event.clientY };
      setOpen(true);
      onOpenChange?.(true);
    }}>
      {children}
      <Menu open={open} onOpenChange={change} positioning={{ positioningRef: positioning, position: 'below', align: 'start' }} openOnContext>
        <MenuPopover aria-label={label} style={{ width: menuWidth, maxWidth: 'calc(100vw - 1rem)' }}>
          <MenuList>{menuContent}</MenuList>
        </MenuPopover>
      </Menu>
    </div>
  );
}
