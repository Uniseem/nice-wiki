import { createRenderer, type Renderer } from './field-core';


export type FieldMessage =
  | { type: 'init'; canvas: OffscreenCanvas; width: number; height: number; ratio: number; color: string; still: boolean }
  | { type: 'resize'; width: number; height: number; ratio: number }
  | { type: 'color'; value: string }
  | { type: 'enter'; x: number; y: number; t0: number };

let renderer: Renderer | null = null;
const frame = (now: number) => {
  renderer?.frame(now);
  schedule();
};
const schedule = () => {
  if (typeof requestAnimationFrame === 'function') requestAnimationFrame(frame);
  else setTimeout(() => frame(performance.now()), 16);
};

self.onmessage = (event: MessageEvent<FieldMessage>) => {
  const message = event.data;
  if (message.type === 'init') {
    renderer = createRenderer(message.canvas, message);
    renderer.resize(message.width, message.height, message.ratio);
    schedule();
  } else if (message.type === 'resize') renderer?.resize(message.width, message.height, message.ratio);
  else if (message.type === 'color') renderer?.color(message.value);
  else if (message.type === 'enter') renderer?.enter(message.x, message.y, message.t0);
};
