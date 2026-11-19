"use client";

import Link from "next/link";
import { usePathname, useRouter } from "next/navigation";
import { useEffect, useRef, useState } from "react";
import { clock, createRenderer } from "./letter-field/field-core";
import type { FieldMessage } from "./letter-field/field.worker";

const launchEvent = "nice-wiki:ask-launch";
type Entry = { x: number; y: number; t0: number };

export function FutureLink({ href = "/ask" }: { href?: string }) {
  const router = useRouter();
  const timer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const [entering, setEntering] = useState(false);
  useEffect(() => () => clearTimeout(timer.current), []);

  return <Link className="welcome-choice" href={href} data-entering={entering || undefined} onClick={(event) => {
    if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey ||
      matchMedia("(prefers-reduced-motion: reduce)").matches) return;
    event.preventDefault();
    if (timer.current) return;
    const box = event.currentTarget.getBoundingClientRect();
    const detail = { x: event.detail ? event.clientX : box.left + box.width / 2,
      y: event.detail ? event.clientY : box.top + box.height / 2, t0: clock() };
    setEntering(true);
    window.dispatchEvent(new CustomEvent(launchEvent, { detail }));
    timer.current = setTimeout(() => router.push(href), 480);
  }}><strong>拥抱未来</strong><span>使用 Agent 阅读 Wiki</span></Link>;
}

export function AskBackdrop() {
  const pathname = usePathname();
  const inside = pathname === "/ask";
  const [entry, setEntry] = useState<Entry>();
  const initial = useRef<Entry | undefined>(undefined);
  const host = useRef<HTMLDivElement>(null);
  const visible = inside || Boolean(entry && pathname === "/");

  useEffect(() => {
    function prepare(event: Event) {
      const detail = (event as CustomEvent<Entry>).detail;
      initial.current = detail;
      setEntry(detail);
    }
    window.addEventListener(launchEvent, prepare);
    return () => window.removeEventListener(launchEvent, prepare);
  }, []);

  useEffect(() => {
    if (pathname !== "/") setEntry(undefined);
  }, [pathname]);

  useEffect(() => {
    if (!visible) return;
    const node = host.current;
    if (!node) return;
    const canvas = document.createElement("canvas");
    node.prepend(canvas);
    const motion = matchMedia("(prefers-reduced-motion: reduce)");
    const palette = matchMedia("(prefers-color-scheme: dark)");
    const size = () => ({ width: window.innerWidth, height: window.innerHeight, ratio: Math.min(2, window.devicePixelRatio || 1) });
    const color = () => getComputedStyle(node).color;
    let previous = size();
    const reveal = initial.current;
    initial.current = undefined;
    const options = { color: color(), still: motion.matches };
    let worker: Worker | undefined;
    let frame = 0;
    let send: (message: Exclude<FieldMessage, { type: "init" }>) => void;
    if ("transferControlToOffscreen" in canvas && typeof Worker === "function") {
      try {
        worker = new Worker(new URL("./letter-field/field.worker.ts", import.meta.url), { type: "module" });
      } catch { }
    }
    if (worker) {
      const surface = canvas.transferControlToOffscreen();
      worker.postMessage({ type: "init", canvas: surface, ...previous, ...options } satisfies FieldMessage, [surface]);
      const active = worker;
      send = (message) => active.postMessage(message);
    } else {
      const renderer = createRenderer(canvas, options);
      renderer.resize(previous.width, previous.height, previous.ratio);
      const loop = (now: number) => { renderer.frame(now); frame = requestAnimationFrame(loop); };
      if (motion.matches) renderer.frame(performance.now());
      else frame = requestAnimationFrame(loop);
      send = (message) => {
        if (message.type === "resize") renderer.resize(message.width, message.height, message.ratio);
        if (message.type === "color") renderer.color(message.value);
        if (message.type === "enter") renderer.enter(message.x, message.y, message.t0);
        if (motion.matches) renderer.frame(performance.now());
      };
    }
    if (reveal && !motion.matches) send({ type: "enter", ...reveal });
    function resize() {
      const next = size();
      if (next.width === previous.width && next.height === previous.height && next.ratio === previous.ratio) return;
      previous = next;
      send({ type: "resize", ...next });
    }
    const recolor = () => send({ type: "color", value: color() });
    window.addEventListener("resize", resize);
    palette.addEventListener("change", recolor);
    return () => {
      window.removeEventListener("resize", resize);
      palette.removeEventListener("change", recolor);
      worker?.terminate();
      cancelAnimationFrame(frame);
      canvas.remove();
    };
  }, [visible]);

  return visible ? <div className="ask-backdrop" data-inside={inside} aria-hidden="true" ref={host}><div className="ask-glass" /></div> : null;
}
