"use client";

import Link from "next/link";
import { useEffect, useRef } from "react";
import { clock, createRenderer } from "./letter-field/field-core";
import type { FieldMessage } from "./letter-field/field.worker";

const entryKey = "nice-wiki-ask-entry";
type Entry = { x: number; y: number; t0: number };

export function FutureLink() {
  return <Link className="welcome-choice" href="/ask" onClick={(event) => {
    if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
    const box = event.currentTarget.getBoundingClientRect();
    const entry = { x: event.detail ? event.clientX : box.left + box.width / 2,
      y: event.detail ? event.clientY : box.top + box.height / 2, t0: clock() };
    try { sessionStorage.setItem(entryKey, JSON.stringify(entry)); } catch { }
  }}><strong>拥抱未来</strong><span>使用 Agent 阅读 Wiki</span></Link>;
}

function readEntry(): Entry | undefined {
  try {
    const value = JSON.parse(sessionStorage.getItem(entryKey) ?? "null") as Entry | null;
    sessionStorage.removeItem(entryKey);
    if (value && [value.x, value.y, value.t0].every(Number.isFinite) && clock() - value.t0 < 4) return value;
  } catch { }
}

export function AskBackdrop() {
  const host = useRef<HTMLDivElement>(null);
  useEffect(() => {
    const node = host.current;
    if (!node) return;
    const canvas = document.createElement("canvas");
    node.prepend(canvas);
    const motion = matchMedia("(prefers-reduced-motion: reduce)");
    const palette = matchMedia("(prefers-color-scheme: dark)");
    const size = () => ({ width: window.innerWidth, height: window.innerHeight, ratio: Math.min(2, window.devicePixelRatio || 1) });
    const color = () => getComputedStyle(node).color;
    let previous = size();
    const entry = readEntry();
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
    if (entry && !motion.matches) {
      send({ type: "enter", ...entry });
      node.classList.add("ask-backdrop-enter");
    }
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
      node.classList.remove("ask-backdrop-enter");
    };
  }, []);

  return <div className="ask-backdrop" aria-hidden="true" ref={host}><div className="ask-glass" /></div>;
}
