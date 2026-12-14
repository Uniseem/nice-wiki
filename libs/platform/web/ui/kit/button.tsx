import { type AriaAttributes, type FocusEventHandler, type MouseEventHandler, type ReactElement, type ReactNode, type Ref } from 'react';
import { Focusable, OverlayArrow, Tooltip as AriaTooltip, TooltipTrigger } from 'react-aria-components';
import { cn } from '../dom';
import { IconSlot, type IconSource } from './icon';
import { Spinner } from './display';

export type ButtonVariant = 'primary' | 'secondary' | 'ghost' | 'outline' | 'destructive';
export type ButtonSize = 'sm' | 'md' | 'lg';

// 给 react-aria 的触发按钮（菜单、弹层）套同一套外观。
export function buttonProps(variant: ButtonVariant = 'secondary', size: ButtonSize = 'md', iconOnly = false) {
  return { className: 'nw-button', 'data-variant': variant, 'data-size': size, 'data-icon-only': iconOnly || undefined } as const;
}

type ButtonProps = AriaAttributes & {
  label: ReactNode;
  icon?: IconSource;
  endContent?: ReactNode;
  children?: ReactNode;
  variant?: ButtonVariant;
  size?: ButtonSize;
  isDisabled?: boolean;
  isLoading?: boolean;
  isIconOnly?: boolean;
  type?: 'button' | 'submit' | 'reset';
  onClick?: MouseEventHandler<HTMLElement>;
  onFocus?: FocusEventHandler<HTMLElement>;
  onMouseEnter?: MouseEventHandler<HTMLElement>;
  href?: string;
  target?: string;
  rel?: string;
  download?: string;
  width?: string;
  className?: string;
  id?: string;
  form?: string;
  title?: string;
  tooltip?: ReactNode | false;
  ref?: Ref<HTMLButtonElement | HTMLAnchorElement>;
};

// 按钮：图标只放 16px 的位，忙碌时换成转圈并禁止重复点击。只有图标时文字用作读屏名称和悬停提示。
export function Button({ label, icon, endContent, children, variant = 'secondary', size = 'md', isDisabled, isLoading, isIconOnly, type = 'button', onClick, href, target, rel, download, width, className, tooltip, ref, ...rest }: ButtonProps) {
  const disabled = isDisabled || isLoading;
  const content = <>
    {isLoading ? <Spinner size="sm" /> : <IconSlot icon={icon} />}
    {isIconOnly ? null : <span data-slot="label">{label}</span>}
    {children}
    {endContent}
  </>;
  const common = {
    ...buttonProps(variant, size, isIconOnly),
    ...rest,
    'aria-label': rest['aria-label'] ?? (isIconOnly && typeof label === 'string' ? label : undefined),
    'aria-busy': isLoading || undefined,
    className: cn('nw-button', width === '100%' && 'w-full', className),
    style: width && width !== '100%' ? { width } : undefined,
  };
  const element = href && !disabled
    ? <a {...common} ref={ref as Ref<HTMLAnchorElement>} href={href} target={target} rel={rel} download={download} onClick={onClick}>{content}</a>
    : <button {...common} ref={ref as Ref<HTMLButtonElement>} type={type} disabled={disabled} onClick={onClick}>{content}</button>;
  const hint = tooltip === false ? null : tooltip ?? (isIconOnly ? label : null);
  return hint ? <Tooltip content={hint}>{element}</Tooltip> : element;
}

export function IconButton({ label, icon, ...rest }: Omit<ButtonProps, 'isIconOnly' | 'label'> & { label: string }) {
  return <Button {...rest} label={label} icon={icon} isIconOnly />;
}

// 悬停或键盘聚焦时出现的短提示。
export function Tooltip({ content, delay = 500, placement = 'top', children }: { content: ReactNode; delay?: number; placement?: 'top' | 'bottom' | 'start' | 'end'; children: ReactElement }) {
  return (
    <TooltipTrigger delay={delay} closeDelay={0}>
      <Focusable>{children as ReactElement<Record<string, unknown>, string>}</Focusable>
      <AriaTooltip placement={placement} offset={6} className="nw-pop z-[70] max-w-64 rounded-md bg-foreground px-2 py-1 text-xs font-medium text-background shadow-overlay">
        <OverlayArrow><svg width={8} height={8} viewBox="0 0 8 8" className="fill-foreground [[data-placement=bottom]_&]:rotate-180"><path d="M0 0 L4 4 L8 0" /></svg></OverlayArrow>
        {content}
      </AriaTooltip>
    </TooltipTrigger>
  );
}
