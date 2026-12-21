import {
  Button as FluentButton, Dialog as FluentDialog, DialogActions, DialogBody, DialogContent, DialogSurface, DialogTitle,
  OverlayDrawer, Popover as FluentPopover, PopoverSurface, PopoverTrigger, Tooltip as FluentTooltip, makeStyles, tokens,
} from '@fluentui/react-components';
import { DismissRegular as Xmark } from '@fluentui/react-icons';
import { type CSSProperties, type ReactNode } from 'react';
import { cn } from '../dom';
import { kt as t } from './strings';
import { Button, type ButtonSize, type ButtonVariant } from './button';
import { IconSlot, type IconSource } from './icon';

// 对话框、抽屉、底部面板和小浮层全部用 Fluent 2 原生 Dialog / OverlayDrawer / Popover。
const paddings: Record<number, string> = { 0: '0', 2: '8px', 3: '12px', 4: '16px', 5: '20px', 6: '24px' };

const useStyles = makeStyles({
  surface: { display: 'flex', flexDirection: 'column', overflow: 'auto', maxWidth: '100vw' },
  top: { alignSelf: 'flex-start', marginTop: '12dvh' },
  body: { display: 'flex', flexDirection: 'column', minHeight: 0, flex: 1 },
  sheet: { height: '88dvh', borderTopLeftRadius: tokens.borderRadiusXLarge, borderTopRightRadius: tokens.borderRadiusXLarge },
  grip: { alignSelf: 'center', width: '36px', height: '4px', marginTop: '8px', flexShrink: 0, borderRadius: tokens.borderRadiusCircular, backgroundColor: tokens.colorNeutralStroke1 },
  drawerBody: { display: 'flex', flexDirection: 'column', height: '100%', overflowY: 'auto' },
});

type DialogPurpose = 'info' | 'form' | 'required';

// 居中对话框。info 可点外面关闭；form 只能按 Esc 或按钮关闭，免得误点丢掉输入；required 必须在框内做出选择。
export function Dialog({ isOpen, onOpenChange, width = 'min(32rem, 94vw)', maxHeight = '88dvh', padding = 5, purpose = 'info', placement = 'center', role, 'aria-label': label, className, children }: {
  isOpen: boolean; onOpenChange: (open: boolean) => void; width?: string; maxHeight?: string; padding?: number; purpose?: DialogPurpose;
  placement?: 'center' | 'top'; role?: 'dialog' | 'alertdialog'; 'aria-label'?: string; className?: string; children: ReactNode;
}) {
  const styles = useStyles();
  return (
    <FluentDialog open={isOpen} modalType={role === 'alertdialog' || purpose === 'required' ? 'alert' : 'modal'}
      onOpenChange={(_, data) => {
        // 表单对话框点遮罩不关闭，只认 Esc 和按钮。
        if (!data.open && purpose === 'form' && data.type === 'backdropClick') return;
        if (!data.open && purpose === 'required' && data.type === 'escapeKeyDown') return;
        onOpenChange(data.open);
      }}>
      <DialogSurface aria-label={label} className={cn(styles.surface, placement === 'top' && styles.top, className)}
        style={{ width, maxWidth: '100vw', maxHeight, padding: paddings[padding] } as CSSProperties}>
        <div className={styles.body}>{children}</div>
      </DialogSurface>
    </FluentDialog>
  );
}

// 对话框、抽屉的标题行：Fluent DialogTitle，右侧是关闭按钮。
export function DialogHeader({ title, onOpenChange, hasDivider = false, closeLabel = t('关闭'), className }: {
  title: ReactNode; onOpenChange?: (open: boolean) => void; hasDivider?: boolean; closeLabel?: string; className?: string;
}) {
  return (
    <div className={cn('flex shrink-0 items-start justify-between gap-3', hasDivider && 'border-b border-separator pb-3', className)}>
      <DialogTitle as="h2" className="min-w-0 break-words">{title}</DialogTitle>
      {onOpenChange && <Button label={closeLabel} icon={<Xmark />} isIconOnly variant="ghost" size="sm" tooltip={false} className="-me-1.5 -mt-0.5" onClick={() => onOpenChange(false)} />}
    </div>
  );
}

// 确认框：Fluent alert 对话框，说清楚后果，危险操作的按钮用红色。
export function AlertDialog({ isOpen, onOpenChange, title, description, actionLabel, cancelLabel = t('取消'), onAction, actionVariant = 'primary' }: {
  isOpen: boolean; onOpenChange: (open: boolean) => void; title: ReactNode; description?: ReactNode; actionLabel: string; cancelLabel?: string;
  onAction: () => void; actionVariant?: 'primary' | 'destructive';
}) {
  return (
    <FluentDialog open={isOpen} modalType="alert" onOpenChange={(_, data) => onOpenChange(data.open)}>
      <DialogSurface style={{ width: 'min(26rem, 94vw)' }}>
        <DialogBody>
          <DialogTitle>{title}</DialogTitle>
          {description && <DialogContent className="text-pretty whitespace-pre-line">{description}</DialogContent>}
          <DialogActions>
            <Button label={cancelLabel} onClick={() => onOpenChange(false)} />
            <Button label={actionLabel} variant={actionVariant} onClick={onAction} />
          </DialogActions>
        </DialogBody>
      </DialogSurface>
    </FluentDialog>
  );
}

// 侧边抽屉：Fluent OverlayDrawer，从起始边或末尾边滑入，内容自己放标题（DialogHeader）。
export function Drawer({ isOpen, onOpenChange, label, side = 'end', width = 480, padding = 5, children }: {
  isOpen: boolean; onOpenChange: (open: boolean) => void; label: string; side?: 'start' | 'end'; width?: number; padding?: number; children: ReactNode;
}) {
  const styles = useStyles();
  return (
    <OverlayDrawer open={isOpen} position={side} aria-label={label} onOpenChange={(_, data) => onOpenChange(data.open)}
      style={{ width, maxWidth: 'calc(100vw - 2.5rem)' }}>
      <div className={styles.drawerBody} style={{ padding: paddings[padding] }}>{children}</div>
    </OverlayDrawer>
  );
}

// 窄屏底部面板：Fluent OverlayDrawer 从底部滑出。
export function BottomSheet({ isOpen, onOpenChange, label, padding = 0, children }: {
  isOpen: boolean; onOpenChange: (open: boolean) => void; label: string; padding?: number; height?: 'tall' | 'auto'; children: ReactNode;
}) {
  const styles = useStyles();
  return (
    <OverlayDrawer open={isOpen} position="bottom" aria-label={label} className={styles.sheet} onOpenChange={(_, data) => onOpenChange(data.open)}>
      <span aria-hidden className={styles.grip} />
      <div className="flex min-h-0 flex-1 flex-col overflow-hidden" style={{ padding: paddings[padding] }}>{children}</div>
    </OverlayDrawer>
  );
}

const appearance = { primary: 'primary', secondary: 'secondary', ghost: 'subtle', outline: 'outline', destructive: 'primary' } as const;
const fluentSize = { sm: 'small', md: 'medium', lg: 'large' } as const;

// 按钮旁的小浮层：Fluent Popover，trigger 描述触发按钮，content 是浮层内容。
export function Popover({ label, content, width, padding = 3, alignment = 'start', trigger }: {
  label: string; content: ReactNode; width?: string; padding?: number; alignment?: 'start' | 'end';
  trigger: { label: string; icon?: IconSource; variant?: ButtonVariant; size?: ButtonSize; isIconOnly?: boolean };
}) {
  const button = (
    <FluentButton appearance={appearance[trigger.variant ?? 'ghost']} size={fluentSize[trigger.size ?? 'sm']}
      icon={trigger.icon ? <IconSlot icon={trigger.icon} /> : undefined} aria-label={trigger.isIconOnly ? trigger.label : undefined}>
      {!trigger.isIconOnly && trigger.label}
    </FluentButton>
  );
  return (
    <FluentPopover positioning={{ position: 'below', align: alignment }} withArrow={false} trapFocus>
      <PopoverTrigger disableButtonEnhancement>
        {trigger.isIconOnly ? <FluentTooltip content={trigger.label} relationship="description" withArrow showDelay={500} hideDelay={0}>{button}</FluentTooltip> : button}
      </PopoverTrigger>
      <PopoverSurface aria-label={label} style={{ width, maxWidth: 'calc(100vw - 1rem)', padding: paddings[padding] }}>{content}</PopoverSurface>
    </FluentPopover>
  );
}
