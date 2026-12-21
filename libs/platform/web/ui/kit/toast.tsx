import { Button as FluentButton, Toast, ToastBody, ToastTitle, ToastTrigger, Toaster, useToastController, useId } from '@fluentui/react-components';
import { DismissRegular as Xmark } from '@fluentui/react-icons';
import { useEffect, useSyncExternalStore, type ReactNode } from 'react';
import { kt as t } from './strings';

// 轻提示：Fluent 2 原生 Toast。各页面用 showToast 发出，ToastViewport 里的 Fluent Toaster 负责显示。
export type ToastType = 'info' | 'success' | 'warning' | 'error';
export type ToastOptions = { title?: ReactNode; body?: ReactNode; type?: ToastType; autoHideDuration?: number; isAutoHide?: boolean };
type Pending = ToastOptions & { id: number; type: ToastType };

let pending: Pending[] = [];
let sequence = 0;
let dismissed: number[] = [];
const listeners = new Set<() => void>();
const emit = () => listeners.forEach((listener) => listener());

export function dismissToast(id: number) {
  dismissed = [...dismissed, id];
  emit();
}

// 标题一行，说明另起一行；错误默认停留更久。最多同时显示四条。
export function showToast(options: ToastOptions): number {
  const id = ++sequence;
  pending = [...pending, { ...options, id, type: options.type ?? 'info' }];
  emit();
  return id;
}

export function useToast() {
  return showToast;
}

const snapshot = () => pending.length + dismissed.length * 1e6;

export function ToastViewport() {
  const toasterId = useId('nw-toaster');
  const { dispatchToast, dismissToast: dismiss } = useToastController(toasterId);
  const version = useSyncExternalStore((listener) => { listeners.add(listener); return () => { listeners.delete(listener); }; }, snapshot, snapshot);
  useEffect(() => {
    for (const toast of pending) {
      const timeout = toast.isAutoHide === false ? -1 : toast.autoHideDuration ?? (toast.type === 'error' ? 8000 : 4500);
      const title = toast.title ?? toast.body;
      dispatchToast(
        <Toast>
          <ToastTitle action={<ToastTrigger><FluentButton appearance="transparent" size="small" aria-label={t('关闭')} icon={<Xmark />} /></ToastTrigger>}>{title}</ToastTitle>
          {toast.title && toast.body && <ToastBody>{toast.body}</ToastBody>}
        </Toast>,
        { toastId: String(toast.id), intent: toast.type, timeout, politeness: toast.type === 'error' ? 'assertive' : 'polite' },
      );
    }
    pending = [];
    for (const id of dismissed) dismiss(String(id));
    dismissed = [];
  }, [version, dispatchToast, dismiss]);
  return <Toaster toasterId={toasterId} position="bottom-end" limit={4} />;
}
