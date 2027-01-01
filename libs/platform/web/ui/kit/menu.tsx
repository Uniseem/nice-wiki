import {
  Menu, MenuDivider, MenuGroup, MenuGroupHeader, MenuItem, MenuItemRadio, MenuList, MenuPopover, MenuTrigger,
  Tooltip as FluentTooltip, Button as FluentButton, makeStyles, mergeClasses, tokens,
} from '@fluentui/react-components';
import { ChevronDownRegular as ChevronDown, MoreHorizontalRegular as Ellipsis } from '@fluentui/react-icons';
import { createContext, useContext, type ReactNode } from 'react';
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
  row: { display: 'flex', flexDirection: 'row', flexWrap: 'wrap', gap: '2px', padding: '0 2px' },
  rowItem: { minWidth: '28px', width: '28px', justifyContent: 'center', paddingInline: 0 },
  label: { minWidth: 0, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap', flex: 1, textAlign: 'start' },
});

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

// MenuTrigger 会克隆子元素并注入事件和 ref，直接给它 Fluent 按钮或带 Tooltip 的按钮。
export function DropdownMenu({ button, items, children, selection, alignment = 'start', placement = 'below', menuWidth, hasChevron = false }: {
  button: MenuButton; items?: DropdownMenuOption[]; children?: ReactNode;
  selection?: { value: string; onChange: (value: string) => void };
  alignment?: 'start' | 'end'; placement?: 'above' | 'below'; menuWidth?: string; hasChevron?: boolean;
}) {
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
  return (
    <Menu positioning={{ position: placement, align: alignment }} hasIcons={hasAnyIcon(items, children)}
      hasCheckmarks={!!selection} checkedValues={selection ? { radio: [selection.value] } : undefined}
      onCheckedValueChange={(_, { checkedItems }) => {
        if (checkedItems.length) selection?.onChange(checkedItems[0]);
      }}>
      <MenuTrigger disableButtonEnhancement>
        {button.isIconOnly
          ? <FluentTooltip content={button.label} relationship="description" withArrow showDelay={500} hideDelay={0}>{trigger}</FluentTooltip>
          : trigger}
      </MenuTrigger>
      <MenuPopover style={menuWidth ? { width: menuWidth, maxWidth: 'calc(100vw - 1rem)' } : undefined}>
        <MenuList aria-label={button.label}>{items ? renderOptions(items) : children}</MenuList>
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

// 每个菜单独立保存单选状态，所有选项共用同一个 MenuList 和键盘焦点组。
export function DropdownMenuRadioItem({ value, label, icon }: { value: string; label: ReactNode; icon?: IconSource }) {
  return <MenuItemRadio name="radio" value={value} icon={icon ? <IconSlot icon={icon} /> : undefined}>{label}</MenuItemRadio>;
}

// 右键菜单：在 children 区域内按右键时，于指针处打开 Fluent 菜单。
export function ContextMenu({ label, menuWidth = '15rem', isDisabled, onOpenChange, menuContent, children }: {
  label: string; menuWidth?: string; isDisabled?: boolean; onOpenChange?: (open: boolean) => void; menuContent: ReactNode; children: ReactNode;
}) {
  return (
    <Menu openOnContext onOpenChange={(_, data) => onOpenChange?.(data.open)}>
      <MenuTrigger disableButtonEnhancement>
        <div className="contents" aria-disabled={isDisabled || undefined}>{children}</div>
      </MenuTrigger>
      <MenuPopover style={{ width: menuWidth, maxWidth: 'calc(100vw - 1rem)' }}>
        <MenuList aria-label={label}>{menuContent}</MenuList>
      </MenuPopover>
    </Menu>
  );
}
