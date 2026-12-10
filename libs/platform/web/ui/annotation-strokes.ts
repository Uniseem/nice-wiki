// 笔触路径、布局和默认色移植自 ArcMD v0.8.4 的 annotate.go 和 mdstyle.go。
// 路径来自 Opensource UI AnnotatedText，Copyright (c) 2026 Bidyut Kundu，MIT。
// ArcMD Copyright (c) 2026 ArcMD contributors，MIT。
export const annotationInk = {
  gray: '#8F959E',
  purple: '#6425D0',
  red: '#D83931',
  orange: '#DE7802',
  yellow: '#DC9B04',
  green: '#2EA121',
  blue: '#245BDB',
} as const;

export type Ink = '' | keyof typeof annotationInk;
type Stroke = { d: string; width: number; alpha: number; rough?: boolean };
type Brush = { color: keyof typeof annotationInk; bounds: [number, number, number, number, number, number, number]; view: string; strokes: Stroke[] };

export const brushes = {
  wavy: { color: 'purple', bounds: [0.02, 0.02, 0, 0, 0, .3, 1], view: '140 14', strokes: [
    { d: 'M2,6 Q5.5,3 9,6 T17,6 T25,6 T33,6 T41,6 T49,6 T57,6 T65,6 T73,6 T81,6 T89,6 T97,6 T105,6 T113,6 T121,6 T129,6 T137,6', width: 2.2, alpha: 1 }
  ] },
  circle: { color: 'blue', bounds: [0, 0, 0.55, 0.55, 0.25, -1.2, 1.2], view: '220 64', strokes: [
    { d: 'M40,40 C20,23 53,7 102,5 C153,3 207,11 211,29 C215,47 167,60 109,60 C59,60 15,53 19,35 C21,27 27,22 37,20', width: 3, alpha: 1, rough: true },
    { d: 'M43,37 C28,25 58,9 105,7 C151,6 199,14 206,29 C212,45 167,57 110,58', width: 1.5, alpha: .55 }
  ] },
  highlight: { color: 'yellow', bounds: [0.04, 0.04, 0, 0, 0, -.47, .68], view: '170 26', strokes: [
    { d: 'M4,17 C2,11 5,7 12,6 C45,2 95,2 138,4 C152,5 164,7 166,13 C167,18 163,21 155,22 C112,24 60,24 16,22 C8,21.5 4,20 4,17 Z', width: 0, alpha: 1 }
  ] },
  underline: { color: 'purple', bounds: [0.01, 0.01, 0, 0, 0, .42, .92], view: '140 10', strokes: [
    { d: 'M3,6 C40,3 100,3 137,5', width: 2.4, alpha: 1 }
  ] },
  line: { color: 'gray', bounds: [0.01, 0.01, 0, 0, 0, .66, .78], view: '140 10', strokes: [
    { d: 'M2,5 H138', width: 2, alpha: 1 }
  ] },
  dotted: { color: 'gray', bounds: [0.01, 0.01, 0, 0, 0, .4, .95], view: '140 10', strokes: [
    { d: 'M2,5 H138', width: 2.6, alpha: 1 }
  ] },
  double: { color: 'green', bounds: [0.01, 0.01, 0, 0, 0, .4, 1.1], view: '140 16', strokes: [
    { d: 'M3,5 C40,2 100,2 137,4', width: 2.2, alpha: 1 },
    { d: 'M5,12 C42,9 98,10 135,11', width: 1.8, alpha: .75 }
  ] },
  strike: { color: 'red', bounds: [0.01, 0.01, 0, 0, 0, -.25, .25], view: '140 10', strokes: [
    { d: 'M3,5 C40,7 100,3 137,5', width: 2.4, alpha: 1 }
  ] },
  cross: { color: 'red', bounds: [0.02, 0.02, 0, 0, 0, -.7, .7], view: '140 40', strokes: [
    { d: 'M4,32 C40,10 96,30 136,8', width: 2.4, alpha: 1, rough: true },
    { d: 'M6,10 C44,30 92,12 134,30', width: 2, alpha: .7 }
  ] },
  arrow: { color: 'blue', bounds: [0.01, 0.05, 0, 0, 0, .25, 1.05], view: '150 18', strokes: [
    { d: 'M3,7 C45,3 105,4 140,8', width: 2.4, alpha: 1 },
    { d: 'M132,3 L142,8 L131,13', width: 2.4, alpha: 1 }
  ] },
  bracket: { color: 'gray', bounds: [0, 0, 0.15, 0.15, 0.35, -.85, .85], view: '160 60', strokes: [
    { d: 'M18,6 C9,7 6,12 6,30 C6,48 9,53 18,54', width: 2.6, alpha: 1, rough: true },
    { d: 'M142,6 C151,7 154,12 154,30 C154,48 151,53 142,54', width: 2.6, alpha: 1, rough: true }
  ] },
  box: { color: 'orange', bounds: [0, 0, 0.4, 0.4, 0.4, -1, 1], view: '200 64', strokes: [
    { d: 'M12,10 C60,6 140,6 188,10 C193,26 193,40 188,54 C140,58 60,58 12,54 C7,40 7,26 12,10 Z', width: 2.6, alpha: 1, rough: true }
  ] },
} satisfies Record<string, Brush>;

export type BrushName = keyof typeof brushes;
export const brushNames = Object.keys(brushes) as BrushName[];
export const inkNames = Object.keys(annotationInk) as Exclude<Ink, ''>[];

export function isBrush(value: unknown): value is BrushName {
  return typeof value === 'string' && Object.hasOwn(brushes, value);
}

export function brushColor(brush: Brush, color: string): string {
  return annotationInk[Object.hasOwn(annotationInk, color) ? color as keyof typeof annotationInk : brush.color];
}
