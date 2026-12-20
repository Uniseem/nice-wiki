import { DismissRegular as Xmark } from '@fluentui/react-icons';
import { type CSSProperties, type ReactNode } from 'react';
import { Button as AriaButton, Dialog as AriaDialog, DialogTrigger, Heading as AriaHeading, Modal, ModalOverlay, Popover as AriaPopover, Tooltip as AriaTooltip, TooltipTrigger } from 'react-aria-components';
import { cn } from '../dom';
import { kt as t } from './strings';
import { Button, buttonProps, type ButtonSize, type ButtonVariant } from './button';
import { IconSlot, type IconSource } from './icon';

const paddings: Record<number, string> = { 0: 'p-0', 2: 'p-2', 3: 'p-3', 4: 'p-4', 5: 'p-5', 6: 'p-6' };
// 遮罩与 Fluent 2 Dialog 一致：40% 黑。
const overlayClass = 'nw-fade fixed inset-0 z-[60] bg-black/40';

type DialogPurpose = 'info' | 'form' | 'required';

// 居中对话框。info 可点外面关闭；form 只能按 Esc 或按钮关闭，免得误点丢掉输入；required 必须在框内做出选择。
export function Dialog({ isOpen, onOpenChange, width = 'min(32rem, 94vw)', maxHeight = '88dvh', padding = 5, purpose = 'info', placement = 'center', role = 'dialog', 'aria-label': label, className, children }: {
  isOpen: boolean; onOpenChange: (open: boolean) => void; width?: string; maxHeight?: string; padding?: number; purpose?: DialogPurpose;
  placement?: 'center' | 'top'; role?: 'dialog' | 'alertdialog'; 'aria-label'?: string; className?: string; children: ReactNode;
}) {
  return (
    <ModalOverlay isOpen={isOpen} onOpenChange={onOpenChange} isDismissable={purpose === 'info'} isKeyboardDismissDisabled={purpose === 'required'}
      className={cn(overlayClass, 'flex justify-center p-4', placement === 'top' ? 'items-start pt-[12dvh]' : 'items-center')}>
      <Modal className="nw-pop flex max-w-full" style={{ width, maxHeight } as CSSProperties}>
        <AriaDialog role={role} aria-label={label}
          className={cn('flex max-h-[inherit] w-full flex-col overflow-auto rounded-[var(--nw-radius-card)] border border-transparent bg-overlay text-foreground shadow-[0_0_8px_rgb(0_0_0/0.12),0_32px_64px_rgb(0_0_0/0.14)] outline-none dark:border-border', paddings[padding] , className)}>
          {children}
        </AriaDialog>
      </Modal>
    </ModalOverlay>
  );
}

// 对话框、抽屉的标题行：标题作为框的名称，右侧是关闭按钮。
export function DialogHeader({ title, onOpenChange, hasDivider = false, closeLabel = t('关闭'), className }: {
  title: ReactNode; onOpenChange?: (open: boolean) => void; hasDivider?: boolean; closeLabel?: string; className?: string;
}) {
  return (
    <header className={cn('flex shrink-0 items-start justify-between gap-3', hasDivider && 'border-b border-separator pb-3', className)}>
      <AriaHeading slot="title" className="min-w-0 pt-0.5 text-xl font-semibold leading-7 text-foreground break-words">{title}</AriaHeading>
      {onOpenChange && <Button label={closeLabel} icon={<Xmark />} isIconOnly variant="ghost" size="sm" tooltip={false} className="-me-1.5 -mt-0.5" onClick={() => onOpenChange(false)} />}
    </header>
  );
}

// 确认框：说清楚后果，危险操作的按钮用红色。
export function AlertDialog({ isOpen, onOpenChange, title, description, actionLabel, cancelLabel = t('取消'), onAction, actionVariant = 'primary' }: {
  isOpen: boolean; onOpenChange: (open: boolean) => void; title: ReactNode; description?: ReactNode; actionLabel: string; cancelLabel?: string;
  onAction: () => void; actionVariant?: 'primary' | 'destructive';
}) {
  return (
    <Dialog isOpen={isOpen} onOpenChange={onOpenChange} purpose="form" role="alertdialog" width="min(26rem, 94vw)">
      <AriaHeading slot="title" className="text-xl font-semibold leading-7 text-foreground">{title}</AriaHeading>
      {description && <p className="mt-2 text-sm text-muted text-pretty whitespace-pre-line">{description}</p>}
      <footer className="mt-6 flex justify-end gap-2">
        <Button label={cancelLabel} onClick={() => onOpenChange(false)} />
        <Button label={actionLabel} variant={actionVariant} onClick={onAction} />
      </footer>
    </Dialog>
  );
}

// 侧边抽屉：从起始边或末尾边滑入，内容自己放标题（DialogHeader）。
export function Drawer({ isOpen, onOpenChange, label, side = 'end', width = 480, padding = 5, children }: {
  isOpen: boolean; onOpenChange: (open: boolean) => void; label: string; side?: 'start' | 'end'; width?: number; padding?: number; children: ReactNode;
}) {
  return (
    <ModalOverlay isOpen={isOpen} onOpenChange={onOpenChange} isDismissable className={overlayClass}>
      <Modal className={cn('nw-sheet fixed inset-y-0 flex max-w-[calc(100vw-2.5rem)]', side === 'start' ? 'start-0' : 'end-0')}
        style={{ width, '--nw-sheet-from': side === 'start' ? '-100%' : '100%' } as CSSProperties}>
        <AriaDialog aria-label={label} className={cn('flex h-full w-full flex-col overflow-y-auto border-border bg-overlay text-foreground shadow-overlay outline-none', side === 'start' ? 'border-e' : 'border-s', paddings[padding])}>
          {children}
        </AriaDialog>
      </Modal>
    </ModalOverlay>
  );
}

// 窄屏底部面板。
export function BottomSheet({ isOpen, onOpenChange, label, padding = 0, children }: {
  isOpen: boolean; onOpenChange: (open: boolean) => void; label: string; padding?: number; height?: 'tall' | 'auto'; children: ReactNode;
}) {
  return (
    <ModalOverlay isOpen={isOpen} onOpenChange={onOpenChange} isDismissable className={overlayClass}>
      <Modal className="nw-rise fixed inset-x-0 bottom-0 flex h-[88dvh]">
        <AriaDialog aria-label={label} className={cn('flex h-full w-full flex-col overflow-hidden rounded-t-2xl border-t border-border bg-overlay text-foreground shadow-overlay outline-none', paddings[padding])}>
          <span aria-hidden className="mx-auto mt-2 h-1 w-9 shrink-0 rounded-full bg-border" />
          {children}
        </AriaDialog>
      </Modal>
    </ModalOverlay>
  );
}

// 按钮旁的小浮层：trigger 描述触发按钮，content 是浮层内容。
export function Popover({ label, content, width, padding = 3, alignment = 'start', trigger }: {
  label: string; content: ReactNode; width?: string; padding?: number; alignment?: 'start' | 'end';
  trigger: { label: string; icon?: IconSource; variant?: ButtonVariant; size?: ButtonSize; isIconOnly?: boolean };
}) {
  return (
    <DialogTrigger>
      <TooltipTrigger delay={500} closeDelay={0} isDisabled={!trigger.isIconOnly}>
        <AriaButton aria-label={trigger.label} {...buttonProps(trigger.variant ?? 'ghost', trigger.size ?? 'sm', trigger.isIconOnly)}>
          <IconSlot icon={trigger.icon} />{!trigger.isIconOnly && trigger.label}
        </AriaButton>
        <AriaTooltip offset={6} className="nw-pop z-[70] rounded-md bg-foreground px-2 py-1 text-xs font-medium text-background shadow-overlay">{trigger.label}</AriaTooltip>
      </TooltipTrigger>
      <AriaPopover placement={alignment === 'end' ? 'bottom end' : 'bottom start'} offset={6}
        className="nw-pop z-[65] max-w-[calc(100vw-1rem)] rounded-[var(--nw-radius-card)] border border-border bg-overlay text-foreground shadow-overlay" style={{ width }}>
        <AriaDialog aria-label={label} className={cn('outline-none', paddings[padding])}>{content}</AriaDialog>
      </AriaPopover>
    </DialogTrigger>
  );
}
