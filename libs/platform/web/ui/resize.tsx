import { cn } from '@heroui/react';
import { useEffect, useRef, useState, type KeyboardEvent, type PointerEvent } from 'react';
import { useStoredState } from './hooks';

type PaneOptions = {
  widthKey: string; // 宽度记在本浏览器
  initial: number;
  min: number;
  max: number;
  collapsedWidth: number; // 折叠后的宽度：后台侧栏留一条图标窄栏，文档树为 0
  collapsed: boolean;
  canDragWhenCollapsed?: boolean;
  onCollapsedChange: (collapsed: boolean) => void;
};

export type ResizablePane = ReturnType<typeof useResizablePane>;

// 拖动时按帧更新宽度，松手后保存。方向键每次调整 16px，双击恢复默认宽度，回车切换折叠。
export function useResizablePane({ widthKey, initial, min, max, collapsedWidth, collapsed, canDragWhenCollapsed = false, onCollapsedChange }: PaneOptions) {
  const [stored, setStored] = useStoredState(widthKey, initial);
  const [live, setLive] = useState<number | null>(null);
  const stop = useRef<(() => void) | null>(null);
  const clamp = (raw: number) => Math.min(max, Math.max(min, raw));
  const width = collapsed ? collapsedWidth : clamp(stored);
  const direction = (element: HTMLElement) => (getComputedStyle(element).direction === 'rtl' ? -1 : 1);
  useEffect(() => () => stop.current?.(), []);

  const handlers = {
    onPointerDown(event: PointerEvent<HTMLElement>) {
      if (event.button !== 0 || !event.isPrimary || (collapsed && !canDragWhenCollapsed) || stop.current) return;
      event.preventDefault();
      const origin = event.clientX;
      const dir = direction(event.currentTarget);
      const pointerId = event.pointerId;
      let last = width;
      let moved = false;
      let frame: number | undefined;
      const move = (next: globalThis.PointerEvent) => {
        if (next.pointerId !== pointerId) return;
        const distance = (next.clientX - origin) * dir;
        if (!moved && (collapsed ? distance <= 4 : Math.abs(distance) <= 4)) return;
        moved = true;
        last = collapsed ? Math.min(max, Math.max(collapsedWidth, width + distance)) : clamp(width + distance);
        frame ??= requestAnimationFrame(() => {
          frame = undefined;
          setLive(last);
        });
      };
      const end = (next?: globalThis.PointerEvent) => {
        if (next && next.pointerId !== pointerId) return;
        if (frame !== undefined) cancelAnimationFrame(frame);
        window.removeEventListener('pointermove', move);
        window.removeEventListener('pointerup', end);
        window.removeEventListener('pointercancel', end);
        document.documentElement.classList.remove('nw-resizing');
        stop.current = null;
        if (moved && (!collapsed || last > collapsedWidth)) {
          setStored(clamp(last));
          if (collapsed) onCollapsedChange(false);
        }
        setLive(null);
        // 松手时吞掉拖动产生的点击，避免打开指针下的链接。
        if (moved) {
          window.addEventListener('click', swallow, { capture: true, once: true });
          setTimeout(() => window.removeEventListener('click', swallow, { capture: true }));
        }
      };
      window.addEventListener('pointermove', move);
      window.addEventListener('pointerup', end);
      window.addEventListener('pointercancel', end);
      document.documentElement.classList.add('nw-resizing');
      stop.current = end;
      setLive(width);
    },
    onDoubleClick() {
      setStored(initial);
      onCollapsedChange(false);
    },
    onKeyDown(event: KeyboardEvent<HTMLElement>) {
      if (event.key === 'Enter') { event.preventDefault(); onCollapsedChange(!collapsed); return; }
      const step = event.key === 'ArrowRight' ? 16 : event.key === 'ArrowLeft' ? -16 : 0;
      if (!step) return;
      event.preventDefault();
      if (!collapsed) setStored(clamp(width + step * direction(event.currentTarget)));
      else if (canDragWhenCollapsed && step * direction(event.currentTarget) > 0) onCollapsedChange(false);
    },
  };
  return { width: live ?? width, min: collapsed ? collapsedWidth : min, max, collapsed, dragging: live !== null, handlers };
}

function swallow(event: MouseEvent) {
  event.preventDefault();
  event.stopPropagation();
}

// 侧栏边上的拖动把手：放在侧栏（定位元素）里，贴着它靠正文的一边；平时看不见，悬停、聚焦或拖动时显出一条细线。
export function ResizeHandle({ pane, label, className }: { pane: ResizablePane; label: string; className?: string }) {
  return (
    <section
      aria-label={label}
      aria-orientation="vertical"
      aria-valuemax={pane.max}
      aria-valuemin={pane.min}
      aria-valuenow={pane.width}
      className={cn('group/handle absolute inset-y-0 end-0 z-20 w-3 translate-x-1/2 cursor-col-resize touch-none outline-none rtl:-translate-x-1/2', className)}
      data-dragging={pane.dragging || undefined}
      data-collapsed={pane.collapsed || undefined}
      role="separator"
      tabIndex={0}
      {...pane.handlers}
    >
      <span className="absolute inset-y-0 start-1/2 w-0.5 -translate-x-1/2 rounded-full transition-colors group-data-[collapsed=true]/handle:bg-border group-hover/handle:bg-foreground/15 group-focus-visible/handle:bg-focus group-data-[dragging=true]/handle:bg-foreground/30" />
    </section>
  );
}
