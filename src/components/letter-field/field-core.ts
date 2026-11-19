
const P = {
  cell: 15,
  base: .028,
  waveDark: .09,
  waveSpeed: 7,
  waveLength: 900,
  waveSharp: 7,
  idleChange: 5.5,
  rippleSpeed: 190,
  rippleDark: .42,
  rippleLife: 3.6,
  rippleChange: .12,
  rippleWidth: 26,
  ringGap: .6,
};
const sweepSpeed = 820;
const glyphs = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789';
const levels = 64;

export const clock = (ms = performance.now()) => (performance.timeOrigin + ms) / 1000 - 1.7e9;

function hash(a: number, b: number): number {
  let h = Math.imul(a ^ 0x9e3779b9, 0x85ebca6b) ^ Math.imul((b | 0) + 0x7f4a7c15, 0xc2b2ae35) ^ Math.imul(Math.floor(b / 4294967296), 0x27d4eb2f);
  h = Math.imul(h ^ h >>> 15, 0x2c1b3c6d);
  h = Math.imul(h ^ h >>> 12, 0x297a2d39);
  return ((h ^ h >>> 15) >>> 0) / 4294967296;
}

type Point = { x: number; y: number; t0: number };
type Ripple = Point & { power: number };
type Surface = HTMLCanvasElement | OffscreenCanvas;

export type Renderer = {
  resize(width: number, height: number, ratio: number): void;
  color(value: string): void;
  enter(x: number, y: number, t0: number): void;
  frame(now: number): void;
};

export function createRenderer(canvas: Surface, initial: { still: boolean; color: string }): Renderer {
  const context = canvas.getContext('2d') as CanvasRenderingContext2D | OffscreenCanvasRenderingContext2D;
  const still = initial.still;
  let color = initial.color;
  let width = 0, height = 0, ratio = 1, columns = 0, rows = 0, painted = 0, dirty = true;
  let slow = new Float32Array(0), phase = new Float32Array(0), quick = new Float32Array(0), threshold = new Float32Array(0);
  let glyph = new Uint8Array(0), slot = new Float64Array(0);
  let atlas: Surface = canvas;
  let ripples: Ripple[] = [];
  let surge: Point | null = null;
  let reveal: Point | null = null;
  const buildAtlas = () => {
    const size = P.cell * ratio;
    atlas = typeof OffscreenCanvas === 'function' ? new OffscreenCanvas(size * glyphs.length, size) : Object.assign(document.createElement('canvas'), { width: size * glyphs.length, height: size });
    const draw = atlas.getContext('2d') as CanvasRenderingContext2D | OffscreenCanvasRenderingContext2D;
    draw.fillStyle = color;
    draw.font = `${Math.round(P.cell * .78 * ratio)}px ui-monospace, "SF Mono", SFMono-Regular, Menlo, Consolas, monospace`;
    draw.textAlign = 'center';
    draw.textBaseline = 'middle';
    for (let i = 0; i < glyphs.length; i++) draw.fillText(glyphs[i], i * size + size / 2, size / 2 + ratio * .5);
    dirty = true;
  };

  const wave = (x: number, y: number, t: number) => {
    const k = 2 * Math.PI / P.waveLength, w = k * P.waveSpeed;
    const warp = 1.2 * Math.sin(k * .42 * y + w * .3 * t) + .9 * Math.sin(k * .35 * x - w * .22 * t + 2);
    const main = ((1 + Math.cos(k * (x * .86 + y * .5) - w * t + warp)) / 2) ** P.waveSharp;
    const side = ((1 + Math.cos(k * 1.55 * (x * -.32 + y * .95) - w * .8 * t + 1.3 + warp * .6)) / 2) ** (P.waveSharp * 1.4);
    return Math.min(1, main + side * .4);
  };

  const ripple = (x: number, y: number, t: number) => {
    let sum = 0;
    for (const r of ripples) {
      const age = t - r.t0;
      const fade = Math.max(0, 1 - age / (P.rippleLife * r.power)) ** 1.5;
      if (age < 0 || fade <= 0) continue;
      const d = Math.hypot(x - r.x, y - r.y);
      for (let j = 0; j < 3; j++) {
        const front = P.rippleSpeed * r.power * (age - j * P.ringGap);
        if (front > 0) sum += Math.exp(-(((d - front) / P.rippleWidth) ** 4)) * [1, .72, .5][j] * fade * r.power / (1 + d / 1400);
      }
    }
    return Math.min(1.2, sum);
  };

  const draw = (t: number) => {
    ripples = ripples.filter((r) => t - r.t0 < P.rippleLife * r.power + 1.5);
    let surgeAmp = 0, surgeFront = 0;
    if (surge) {
      surgeAmp = Math.max(0, 1 - (t - surge.t0) / 1.6);
      surgeFront = (t - surge.t0) * sweepSpeed;
      if (surgeAmp <= 0) surge = null;
    }
    let revealFront = Infinity;
    if (reveal) {
      revealFront = (t - reveal.t0) * sweepSpeed;
      if (revealFront > Math.hypot(width, height) + 200) { reveal = null; revealFront = Infinity; }
    }
    const size = P.cell * ratio;
    const buckets: number[][] = Array.from({ length: levels }, () => []);
    for (let row = 0; row < rows; row++) {
      for (let column = 0; column < columns; column++) {
        const x = column * P.cell + P.cell / 2, y = row * P.cell + P.cell / 2, i = row * columns + column;
        const shown = revealFront === Infinity ? 1 : Math.min(1, (revealFront - Math.hypot(x - reveal!.x, y - reveal!.y)) / 140);
        if (shown <= 0) continue;
        const w = still ? .3 : wave(x, y, t);
        const rp = ripples.length ? ripple(x, y, t) : 0;
        let s = 0;
        if (surge) {
          const d = Math.hypot(x - surge.x, y - surge.y);
          s = surgeAmp * (Math.exp(-(((d - surgeFront) / 60) ** 4)) + (d < surgeFront ? .35 : 0));
        }
        const fast = rp + s * 1.5 > threshold[i];
        const current = fast ? Math.floor(t / quick[i]) * 2 + 1 : Math.floor(t / slow[i] + phase[i]) * 2;
        if (current !== slot[i]) {
          slot[i] = current;
          glyph[i] = hash(column * 7919 + row * 104729, current) * glyphs.length | 0;
        }
        const alpha = Math.min(.92, (P.base + P.waveDark * w + P.rippleDark * rp + .28 * s) * shown);
        const level = Math.min(levels - 1, alpha * levels / .92 | 0);
        if (level > 0) buckets[level].push(i);
      }
    }
    context.clearRect(0, 0, canvas.width, canvas.height);
    for (let level = 1; level < levels; level++) {
      if (!buckets[level].length) continue;
      context.globalAlpha = (level + .5) / levels * .92;
      for (const i of buckets[level]) context.drawImage(atlas, glyph[i] * size, 0, size, size, (i % columns) * size, (i / columns | 0) * size, size, size);
    }
    context.globalAlpha = 1;
  };

  return {
    resize(nextWidth, nextHeight, nextRatio) {
      width = nextWidth; height = nextHeight; ratio = nextRatio;
      canvas.width = Math.round(width * ratio);
      canvas.height = Math.round(height * ratio);
      columns = Math.ceil(width / P.cell) + 1;
      rows = Math.ceil(height / P.cell) + 1;
      const cells = columns * rows;
      slow = new Float32Array(cells); phase = new Float32Array(cells); quick = new Float32Array(cells); threshold = new Float32Array(cells);
      glyph = new Uint8Array(cells); slot = new Float64Array(cells).fill(NaN);
      for (let i = 0; i < cells; i++) {
        const seed = (i % columns) * 7919 + (i / columns | 0) * 104729;
        slow[i] = P.idleChange * (.4 + 1.2 * hash(seed, 1));
        phase[i] = hash(seed, 2);
        quick[i] = P.rippleChange * (.6 + .8 * hash(seed, 3));
        threshold[i] = .04 + .32 * hash(seed, 4);
      }
      buildAtlas();
    },
    color(value) {
      color = value;
      buildAtlas();
    },
    enter(x, y, t0) {
      dirty = true;
      if (still) return;
      reveal = surge = { x, y, t0 };
      ripples.push({ x, y, t0, power: 1.6 });
    },
    frame(now) {
      const busy = ripples.length || surge || reveal;
      if (still ? !dirty : !busy && !dirty && now - painted < 33) return;
      painted = now;
      dirty = false;
      draw(clock(now));
    },
  };
}
