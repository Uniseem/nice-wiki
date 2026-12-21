import { Button as FluentButton, Tooltip as FluentTooltip, makeStyles, mergeClasses, tokens } from '@fluentui/react-components';
import { cloneElement, isValidElement, type AriaAttributes, type FocusEventHandler, type MouseEventHandler, type ReactElement, type ReactNode, type Ref } from 'react';
import { IconSlot, type IconSource } from './icon';
import { Spinner } from './display';

export type ButtonVariant = 'primary' | 'secondary' | 'ghost' | 'outline' | 'destructive';
export type ButtonSize = 'sm' | 'md' | 'lg';

// 我们的按钮档位对应 Fluent 2 的外观：主按钮 primary、次按钮 secondary（默认）、幽灵 subtle、描边 outline、危险操作用红底主按钮。
const appearance = { primary: 'primary', secondary: 'secondary', ghost: 'subtle', outline: 'outline', destructive: 'primary' } as const;
const fluentSize = { sm: 'small', md: 'medium', lg: 'large' } as const;

const useStyles = makeStyles({
  danger: {
    backgroundColor: tokens.colorStatusDangerBackground3,
    ':hover': { backgroundColor: tokens.colorStatusDangerBackground3Hover },
    ':hover:active': { backgroundColor: tokens.colorStatusDangerBackground3Pressed },
  },
  noWrap: { whiteSpace: 'nowrap', minWidth: 'auto' },
});

// 给 react-aria 触发器（菜单、弹层）套同一套外观的旧接口：只剩少量自绘触发器在用，外观取 kit.css 的同名类。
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

// 按钮（Fluent 2 Button）：忙碌时图标换成转圈并禁止重复点击；只有图标时文字用作读屏名称和悬停提示。
export function Button({ label, icon, endContent, children, variant = 'secondary', size = 'md', isDisabled, isLoading, isIconOnly, type = 'button', onClick, href, target, rel, download, width, className, tooltip, ref, ...rest }: ButtonProps) {
  const styles = useStyles();
  const disabled = isDisabled || isLoading;
  const iconNode = isLoading ? <Spinner size="sm" aria-hidden /> : icon ? <IconSlot icon={icon} /> : undefined;
  const common = {
    ...rest,
    appearance: appearance[variant],
    size: fluentSize[size],
    icon: iconNode,
    disabled,
    'aria-label': rest['aria-label'] ?? (isIconOnly && typeof label === 'string' ? label : undefined),
    'aria-busy': isLoading || undefined,
    // Griffel 生成的原子类要经 mergeClasses 合并，直接拼字符串会把调用方的类名丢掉。
    className: mergeClasses(styles.noWrap, variant === 'destructive' && styles.danger, width === '100%' && 'w-full', className),
    style: width && width !== '100%' ? { width } : undefined,
    onClick,
  };
  const content = isIconOnly ? (children || endContent ? <>{children}{endContent}</> : undefined) : <>{label}{children}{endContent}</>;
  const element = href && !disabled
    ? <FluentButton {...common} as="a" ref={ref as Ref<HTMLAnchorElement>} href={href} target={target} rel={rel} download={download}>{content}</FluentButton>
    : <FluentButton {...common} ref={ref as Ref<HTMLButtonElement>} type={type}>{content}</FluentButton>;
  const hint = tooltip === false ? null : tooltip ?? (isIconOnly ? label : null);
  return hint ? <Tooltip content={hint}>{element}</Tooltip> : element;
}

export function IconButton({ label, icon, ...rest }: Omit<ButtonProps, 'isIconOnly' | 'label'> & { label: string }) {
  return <Button {...rest} label={label} icon={icon} isIconOnly />;
}

const position = { top: 'above', bottom: 'below', start: 'before', end: 'after' } as const;

// 悬停或键盘聚焦时出现的短提示（Fluent 2 Tooltip）。
export function Tooltip({ content, delay = 500, placement = 'top', children }: { content: ReactNode; delay?: number; placement?: 'top' | 'bottom' | 'start' | 'end'; children: ReactElement }) {
  const child = isValidElement(children) ? cloneElement(children) : children;
  return (
    <FluentTooltip content={<>{content}</>} relationship="description" showDelay={delay} hideDelay={0} positioning={position[placement]} withArrow>
      {child}
    </FluentTooltip>
  );
}
