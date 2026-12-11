import { AlertDialog } from '@astryxdesign/core/AlertDialog';
import { Button } from '@astryxdesign/core/Button';
import { Dialog, DialogHeader } from '@astryxdesign/core/Dialog';
import { HStack, VStack } from '@astryxdesign/core/Layout';
import { TextArea } from '@astryxdesign/core/TextArea';
import { TextInput } from '@astryxdesign/core/TextInput';
import { useToast, type ShowToastFn } from '@astryxdesign/core/Toast';
import { useEffect, useRef, useState, useSyncExternalStore } from 'react';
import { t } from './i18n';

// 统一的操作反馈：轻提示、确认和输入均使用 Astryx 组件，替代浏览器自带的 alert/confirm/prompt。

let activeShowToast: ShowToastFn | null = null;

function pushToast(title: string, description?: string, options?: { type?: 'info' | 'error'; autoHideDuration?: number }) {
  const body = description ? `${title} - ${description}` : title;
  if (activeShowToast) {
    activeShowToast({ body, type: options?.type ?? 'info', autoHideDuration: options?.autoHideDuration ?? 5000 });
  } else {
    console.info('[toast]', body);
  }
}

export const notify = {
  success: (title: string, description?: string) => { pushToast(title, description, { type: 'info', autoHideDuration: 4000 }); },
  error: (title: string, description?: string) => { pushToast(title, description, { type: 'error', autoHideDuration: 8000 }); },
  info: (title: string, description?: string) => { pushToast(title, description, { type: 'info', autoHideDuration: 4500 }); },
  warning: (title: string, description?: string) => { pushToast(title, description, { type: 'info', autoHideDuration: 6000 }); },
};

type Tone = 'danger' | 'warning' | 'accent';

type ConfirmOptions = {
  title: string;
  body?: string;
  confirmLabel?: string;
  cancelLabel?: string;
  tone?: Tone;
};

type PromptOptions = {
  title: string;
  label: string;
  description?: string;
  defaultValue?: string;
  placeholder?: string;
  confirmLabel?: string;
  multiline?: boolean;
  type?: 'text' | 'password' | 'url';
  required?: boolean;
  // 返回错误说明表示不通过，返回 null 表示可以提交。
  validate?: (value: string) => string | null;
};

type Request =
  | ({ kind: 'confirm'; resolve: (ok: boolean) => void } & ConfirmOptions)
  | ({ kind: 'prompt'; resolve: (value: string | null) => void } & PromptOptions);

let queue: Request[] = [];
const listeners = new Set<() => void>();

function emit(): void {
  listeners.forEach((listener) => listener());
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

export function confirmAction(options: ConfirmOptions): Promise<boolean> {
  return new Promise((resolve) => { queue = [...queue, { kind: 'confirm', ...options, resolve }]; emit(); });
}

export function askText(options: PromptOptions): Promise<string | null> {
  return new Promise((resolve) => { queue = [...queue, { kind: 'prompt', ...options, resolve }]; emit(); });
}

// 挂在应用根部一次；注册 Toast 通道并按顺序逐个弹出排队的确认和输入框。
export function DialogHost() {
  const showToast = useToast();
  useEffect(() => {
    activeShowToast = showToast;
    return () => { if (activeShowToast === showToast) activeShowToast = null; };
  }, [showToast]);
  const head = useSyncExternalStore(subscribe, () => queue[0] ?? null);
  const [open, setOpen] = useState(false);
  const [text, setText] = useState('');
  const [error, setError] = useState<string | null>(null);
  const settled = useRef<Request | null>(null);

  useEffect(() => {
    if (!head) return;
    settled.current = null;
    setText(head.kind === 'prompt' ? head.defaultValue ?? '' : '');
    setError(null);
    setOpen(true);
  }, [head]);

  const finish = (value: boolean | string | null) => {
    if (!head || settled.current === head) return;
    settled.current = head;
    setOpen(false);
    if (head.kind === 'confirm') head.resolve(value === true);
    else head.resolve(typeof value === 'string' ? value : null);
    // 等关闭动画结束再弹下一个。
    setTimeout(() => { queue = queue.slice(1); emit(); }, 180);
  };

  if (!head) return null;
  if (head.kind === 'confirm') {
    return (
      <AlertDialog isOpen={open} onOpenChange={(next) => { if (!next) finish(false); }} title={head.title} description={head.body ?? ''}
        cancelLabel={head.cancelLabel ?? t('取消')} actionLabel={head.confirmLabel ?? t('确认')}
        actionVariant={head.tone === 'danger' ? 'destructive' : 'primary'} onAction={() => finish(true)} />
    );
  }

  const close = (next: boolean) => { if (!next) finish(null); };
  const field = {
    label: head.label,
    description: head.description,
    placeholder: head.placeholder,
    isRequired: head.required ?? true,
    status: error ? { type: 'error' as const, message: error } : undefined,
    value: text,
    onChange: (value: string) => { setText(value); setError(null); },
  };
  return (
    <Dialog isOpen={open} onOpenChange={close} purpose="form" padding={5}>
      <VStack gap={4}>
        <DialogHeader title={head.title} className="p-0" hasDivider={false} onOpenChange={close} />
        <form onSubmit={(event) => {
          event.preventDefault();
          if (field.isRequired && !text) return;
          const problem = head.validate?.(text);
          if (problem) { setError(problem); return; }
          finish(text);
        }}>
          <VStack gap={4}>
            {head.multiline ? <TextArea {...field} rows={5} /> : <TextInput {...field} type={head.type ?? 'text'} hasAutoFocus />}
            <HStack hAlign="end" gap={2}>
              <Button label={t('取消')} variant="secondary" onClick={() => finish(null)} />
              <Button label={head.confirmLabel ?? t('确定')} variant="primary" type="submit" isDisabled={field.isRequired && !text} />
            </HStack>
          </VStack>
        </form>
      </VStack>
    </Dialog>
  );
}
