import { useCallback, useEffect, useRef, useState } from 'react';

export { useMediaQuery } from '../dom';

// 复制到剪贴板，copied 在两秒内为 true，用来把按钮换成“已复制”。
export function useClipboard({ timeout = 2000 }: { timeout?: number; announce?: string } = {}) {
  const [copied, setCopied] = useState(false);
  const timer = useRef(0);
  useEffect(() => () => window.clearTimeout(timer.current), []);
  const copy = useCallback(async (text: string) => {
    await navigator.clipboard.writeText(text);
    setCopied(true);
    window.clearTimeout(timer.current);
    timer.current = window.setTimeout(() => setCopied(false), timeout);
  }, [timeout]);
  return { copied, isCopied: copied, copy };
}

// 流式回答的平滑显示：新到的文字按帧逐步露出，流结束后立即显示全文；偏好减少动态时不做过渡。
export function useStreamingText(text: string, isStreaming: boolean, _options?: { speed?: 'normal' | 'fast' }): string {
  const [shown, setShown] = useState(text);
  const target = useRef(text);
  target.current = text;
  useEffect(() => {
    if (!isStreaming || matchMedia('(prefers-reduced-motion: reduce)').matches) { setShown(text); return; }
    let frame = 0;
    const step = () => {
      setShown((current) => {
        const goal = target.current;
        if (!goal.startsWith(current)) return goal;
        if (current.length >= goal.length) return current;
        const remaining = goal.length - current.length;
        return goal.slice(0, current.length + Math.max(2, Math.ceil(remaining / 8)));
      });
      frame = requestAnimationFrame(step);
    };
    frame = requestAnimationFrame(step);
    return () => cancelAnimationFrame(frame);
  }, [isStreaming, text]);
  return isStreaming ? shown : text;
}
