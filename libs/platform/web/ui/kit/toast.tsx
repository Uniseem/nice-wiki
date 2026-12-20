import { CheckmarkCircleFilled as CircleCheck, ErrorCircleFilled as CircleExclamation, InfoFilled as CircleInfo, WarningFilled as TriangleExclamation, DismissRegular as Xmark } from '@fluentui/react-icons';
import { useEffect, useSyncExternalStore, type ReactNode } from 'react';
import { cn } from '../dom';
import { kt as t } from './strings';

export type ToastType = 'info' | 'success' | 'warning' | 'error';
export type ToastOptions = { title?: ReactNode; body?: ReactNode; type?: ToastType; autoHideDuration?: number; isAutoHide?: boolean };
type Toast = ToastOptions & { id: number; type: ToastType };

let toasts: Toast[] = [];
let sequence = 0;
const listeners = new Set<() => void>();
const emit = () => listeners.forEach((listener) => listener());

export function dismissToast(id: number) {
  toasts = toasts.filter((toast) => toast.id !== id);
  emit();
}

// 轻提示：标题一行，说明另起一行；错误默认停留更久。最多同时显示四条。
export function showToast(options: ToastOptions): number {
  const id = ++sequence;
  toasts = [...toasts.slice(-3), { ...options, id, type: options.type ?? 'info' }];
  emit();
  return id;
}

export function useToast() {
  return showToast;
}

const icons = { info: CircleInfo, success: CircleCheck, warning: TriangleExclamation, error: CircleExclamation } as const;
const tones = { info: 'text-accent', success: 'text-success', warning: 'text-warning', error: 'text-danger' } as const;

function ToastCard({ toast }: { toast: Toast }) {
  const duration = toast.isAutoHide === false ? 0 : toast.autoHideDuration ?? (toast.type === 'error' ? 8000 : 4500);
  useEffect(() => {
    if (!duration) return;
    const timer = window.setTimeout(() => dismissToast(toast.id), duration);
    return () => window.clearTimeout(timer);
  }, [toast.id, duration]);
  const Symbol = icons[toast.type];
  return (
    <li role={toast.type === 'error' ? 'alert' : 'status'}
      className="nw-pop pointer-events-auto flex w-full items-start gap-2.5 rounded-[var(--nw-radius-card)] border border-transparent bg-overlay px-3 py-3 text-sm text-foreground shadow-overlay dark:border-border" data-entering="">
      <Symbol aria-hidden className={cn('mt-0.5 size-5 shrink-0', tones[toast.type])} />
      <span className="flex min-w-0 flex-1 flex-col gap-0.5">
        {toast.title && <span className="font-semibold">{toast.title}</span>}
        {toast.body && <span className={toast.title ? 'text-muted' : undefined}>{toast.body}</span>}
      </span>
      <button type="button" aria-label={t('关闭')} onClick={() => dismissToast(toast.id)}
        className="-me-1 flex size-6 shrink-0 items-center justify-center rounded-md text-muted transition-colors hover:bg-foreground/[0.07] hover:text-foreground">
        <Xmark aria-hidden className="size-3.5" />
      </button>
    </li>
  );
}

export function ToastViewport() {
  const list = useSyncExternalStore((listener) => { listeners.add(listener); return () => { listeners.delete(listener); }; }, () => toasts, () => toasts);
  return (
    <ol aria-label={t('通知')} className="pointer-events-none fixed bottom-4 end-4 z-[80] flex w-[min(24rem,calc(100vw-2rem))] flex-col gap-2">
      {list.map((toast) => <ToastCard key={toast.id} toast={toast} />)}
    </ol>
  );
}
