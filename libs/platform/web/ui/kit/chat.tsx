import { CheckmarkRegular as Check, ChevronRightRegular as ChevronRight, DismissRegular as Xmark } from '@fluentui/react-icons';
import { useImperativeHandle, useLayoutEffect, useRef, type HTMLAttributes, type ReactNode, type Ref } from 'react';
import { cn } from '../dom';
import { Spinner } from './display';

// 对话界面的几个部件：消息行、气泡、自动增高的输入框、工具调用过程。

export function ChatMessage({ sender, avatar, className, children, ...rest }: HTMLAttributes<HTMLElement> & { sender: 'user' | 'assistant'; avatar?: ReactNode; children?: ReactNode }) {
  return (
    <article {...rest} data-sender={sender} className={cn('flex min-w-0 gap-2.5', sender === 'user' ? 'justify-end' : 'justify-start', className)}>
      {sender === 'assistant' && avatar && <span className="mt-0.5 shrink-0">{avatar}</span>}
      <div className={cn('flex min-w-0 flex-col gap-1', sender === 'user' ? 'max-w-[85%] items-end' : 'flex-1 items-stretch')}>{children}</div>
    </article>
  );
}

export function ChatMessageBubble({ name, width, metadata, className, children }: { name?: ReactNode; width?: string; metadata?: ReactNode; className?: string; children?: ReactNode }) {
  return (
    <div className={cn('group/bubble flex min-w-0 flex-col gap-1 [[data-sender=user]_&]:rounded-2xl [[data-sender=user]_&]:rounded-ee-md [[data-sender=user]_&]:bg-default [[data-sender=user]_&]:px-3.5 [[data-sender=user]_&]:py-2 [[data-sender=assistant]_&]:rounded-xl', name && 'px-3.5 py-2.5', className)}
      style={width ? { width } : undefined}>
      {name && <span className="text-xs font-semibold text-muted">{name}</span>}
      <div className="min-w-0 text-sm leading-6 text-foreground">{children}</div>
      {metadata}
    </div>
  );
}

export function ChatMessageMetadata({ timestamp, footer }: { timestamp?: ReactNode; footer?: ReactNode }) {
  return <div className="flex min-h-6 items-center gap-2 text-xs text-muted">{timestamp}<span className="ms-auto flex items-center">{footer}</span></div>;
}

export function ChatSystemMessage({ children }: { children?: ReactNode; variant?: 'divider' }) {
  return (
    <div role="separator" className="flex items-center gap-3 py-1 text-xs text-muted">
      <span className="h-px flex-1 bg-separator" />{children}<span className="h-px flex-1 bg-separator" />
    </div>
  );
}

export type ChatComposerInputHandle = { focus: () => void };

// 输入框随内容增高（最多 maxRows 行）；回车发送，Shift+回车换行，输入法组字时回车不发送。
export function ChatComposerInput({ label, placeholder, value, onChange, onSubmit, isDisabled, maxRows = 6, handleRef, className }: {
  label: string; placeholder?: string; value: string; onChange: (value: string) => void; onSubmit: (value: string) => void; isDisabled?: boolean;
  maxRows?: number; handleRef?: Ref<ChatComposerInputHandle>; className?: string; pasteAsToken?: boolean; hasHistory?: boolean;
}) {
  const area = useRef<HTMLTextAreaElement>(null);
  useImperativeHandle(handleRef, () => ({ focus: () => area.current?.focus() }), []);
  useLayoutEffect(() => {
    const node = area.current;
    if (!node) return;
    node.style.height = 'auto';
    const line = parseFloat(getComputedStyle(node).lineHeight) || 22;
    node.style.height = `${Math.min(node.scrollHeight, line * maxRows + 12)}px`;
  }, [value, maxRows]);
  return (
    <textarea ref={area} aria-label={label} placeholder={placeholder} value={value} disabled={isDisabled} rows={1}
      className={cn('block max-h-60 w-full resize-none bg-transparent px-2 py-1.5 text-[15px] leading-[22px] text-foreground outline-none placeholder:text-muted/80 disabled:cursor-not-allowed disabled:opacity-60', className)}
      onChange={(event) => onChange(event.target.value)}
      onKeyDown={(event) => {
        if (event.key !== 'Enter' || event.shiftKey || event.nativeEvent.isComposing || event.keyCode === 229) return;
        event.preventDefault();
        if (value.trim() && !isDisabled) onSubmit(value);
      }} />
  );
}

export type ChatToolCallItem = { key: string; name: ReactNode; target?: ReactNode; status: 'running' | 'complete' | 'error'; duration?: string; errorMessage?: ReactNode };

// 工具调用过程：默认收起成一行摘要，运行中自动展开最新一步。
export function ChatToolCalls({ calls, label }: { calls: ChatToolCallItem[]; label: string }) {
  const running = calls.some((call) => call.status === 'running');
  const failed = calls.filter((call) => call.status === 'error').length;
  return (
    <details className="group/calls min-w-0 text-sm" open={running || undefined}>
      <summary className="flex w-fit cursor-pointer list-none items-center gap-1.5 rounded-md py-0.5 pe-1.5 text-xs text-muted transition-colors hover:text-foreground [&::-webkit-details-marker]:hidden">
        <ChevronRight aria-hidden className="size-3.5 transition-transform group-open/calls:rotate-90 rtl:-scale-x-100 rtl:group-open/calls:rotate-90" />
        <span>{label}</span>
        <span className="tabular-nums">· {calls.length}</span>
        {failed > 0 && <span className="inline-flex items-center gap-0.5 text-danger">· <Xmark aria-hidden className="size-3" />{failed}</span>}
      </summary>
      <ol className="mt-1.5 flex flex-col gap-1 border-s border-separator ps-3">
        {calls.map((call) => (
          <li key={call.key} className="flex min-w-0 flex-col">
            <span className="flex min-w-0 items-center gap-2">
              {call.status === 'running' ? <Spinner size="sm" aria-hidden /> : call.status === 'error'
                ? <Xmark aria-hidden className="size-3.5 shrink-0 text-danger" /> : <Check aria-hidden className="size-3.5 shrink-0 text-muted" />}
              <span className="shrink-0 font-medium text-foreground">{call.name}</span>
              {call.target && <span className="min-w-0 truncate text-muted">{call.target}</span>}
              {call.duration && <span className="ms-auto shrink-0 text-xs tabular-nums text-muted">{call.duration}</span>}
            </span>
            {call.errorMessage && <span className="ps-5 text-xs text-danger">{call.errorMessage}</span>}
          </li>
        ))}
      </ol>
    </details>
  );
}
