import { brushColor, brushes, isBrush, type BrushName } from './annotation-strokes';

const svgNS = 'http://www.w3.org/2000/svg';

function svgNode<K extends keyof SVGElementTagNameMap>(tag: K, attrs: Record<string, string | number>) {
  const element = document.createElementNS(svgNS, tag);
  for (const [name, value] of Object.entries(attrs)) element.setAttribute(name, String(value));
  return element;
}

type Fragment = { brush: BrushName; color: string; left: number; right: number; middle: number; size: number; fresh: boolean };

let nextLayer = 0;

// 每一行各绘一笔。图层是正文的同级节点，编辑、复制、选区和历史仍只处理文字及标注属性。
export function mountAnnotations(root: HTMLElement, animate = false) {
  const host = root.parentElement!;
  const layer = svgNode('svg', { class: 'nw-annotation-layer', 'aria-hidden': 'true' });
  const filterID = `nw-ink-${++nextLayer}`;
  const defs = svgNode('defs', {});
  const filter = svgNode('filter', { id: filterID, x: '-15%', y: '-50%', width: '130%', height: '200%' });
  filter.append(
    svgNode('feTurbulence', { type: 'fractalNoise', baseFrequency: '.055', numOctaves: 2, seed: 8, result: 'grain' }),
    svgNode('feDisplacementMap', { in: 'SourceGraphic', in2: 'grain', scale: 1.65, xChannelSelector: 'R', yChannelSelector: 'G' }),
  );
  defs.append(filter);
  host.classList.add('nw-annotation-host');
  root.after(layer);
  const painted = new WeakSet<HTMLElement>();
  let frame = 0;
  let mounted = true;
  let initial = true;

  const draw = () => {
    frame = 0;
    const origin = layer.getBoundingClientRect();
    if (!origin.width || !origin.height) return;
    // 色盘入场时会缩放。把视口坐标换回图层坐标，笔触就能随弹层一起移动。
    const scaleX = origin.width / layer.clientWidth;
    const scaleY = origin.height / layer.clientHeight;
    const fragments: Fragment[] = [];
    for (const span of root.querySelectorAll<HTMLElement>('span[data-mark]')) {
      const brush = span.dataset.mark;
      if (!isBrush(brush)) continue;
      const color = span.dataset.markColor ?? '';
      const size = parseFloat(getComputedStyle(span).fontSize);
      const fresh = animate && !initial && !painted.has(span);
      painted.add(span);
      for (const rect of span.getClientRects()) {
        if (rect.width < 1 || rect.height < 1) continue;
        const left = (rect.left - origin.left) / scaleX;
        const right = (rect.right - origin.left) / scaleX;
        const middle = ((rect.top + rect.bottom) / 2 - origin.top) / scaleY;
        const previous = fragments.at(-1);
        // 加粗、链接等行内样式可能把同一笔拆成相邻元素。
        if (previous && previous.brush === brush && previous.color === color && Math.abs(previous.middle - middle) < 2 &&
          Math.abs(previous.size - size) < 1 && (Math.abs(previous.right - left) < 1 || Math.abs(previous.left - right) < 1)) {
          previous.left = Math.min(previous.left, left);
          previous.right = Math.max(previous.right, right);
          previous.fresh ||= fresh;
        } else {
          fragments.push({ brush, color, left, right, middle, size, fresh });
        }
      }
    }
    const ink = document.createDocumentFragment();
    for (const fragment of fragments) {
      const { brush: name, color, left, right, middle, size, fresh } = fragment;
      const brush = brushes[name];
      const [leftRatio, rightRatio, leftEm, rightEm, padding, top, bottom] = brush.bounds;
      const width = right - left + 2 * padding * size;
      const extraLeft = leftRatio * width + leftEm * size;
      const extraRight = rightRatio * width + rightEm * size;
      const shape = svgNode('svg', {
        x: left - padding * size - extraLeft, y: middle + top * size,
        width: width + extraLeft + extraRight, height: (bottom - top) * size,
        viewBox: `0 0 ${brush.view}`, preserveAspectRatio: 'none', overflow: 'visible', color: brushColor(brush, color),
        'data-brush': name,
      });
      if (fresh) shape.classList.add('nw-annotation-fresh');
      for (const stroke of brush.strokes as ReadonlyArray<{ d: string; width: number; alpha: number; rough?: boolean }>) {
        const fill = stroke.width === 0;
        const path = svgNode('path', { d: stroke.d, fill: fill ? 'currentColor' : 'none', opacity: fill ? .4 : stroke.alpha });
        if (!fill) {
          path.setAttribute('stroke', 'currentColor');
          path.setAttribute('stroke-width', String(Math.min(3.4, Math.max(1.2, stroke.width * size / 18))));
          path.setAttribute('vector-effect', 'non-scaling-stroke');
          path.setAttribute('stroke-linecap', 'round');
          path.setAttribute('stroke-linejoin', 'round');
        }
        if (name === 'dotted') path.setAttribute('stroke-dasharray', '1 6');
        if (stroke.rough) path.setAttribute('filter', `url(#${filterID})`);
        shape.append(path);
      }
      ink.append(shape);
    }
    initial = false;
    layer.replaceChildren(defs, ink);
  };

  const schedule = () => {
    if (mounted && !frame) frame = requestAnimationFrame(draw);
  };
  const content = new MutationObserver(schedule);
  const size = new ResizeObserver(schedule);
  content.observe(root, { subtree: true, childList: true, characterData: true, attributes: true, attributeFilter: ['data-mark', 'data-mark-color', 'style'] });
  size.observe(root);
  root.addEventListener('scroll', schedule, true);
  void document.fonts.ready.then(schedule);
  schedule();
  return () => {
    mounted = false;
    cancelAnimationFrame(frame);
    content.disconnect();
    size.disconnect();
    root.removeEventListener('scroll', schedule, true);
    layer.remove();
    host.classList.remove('nw-annotation-host');
  };
}
