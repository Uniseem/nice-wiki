export type Locator = Record<string, string | number | number[] | boolean | null>;
export type SourceBlock = { start: number; end: number; locator: Locator };
export type Chunk = {
  ordinal: number;
  heading: string;
  body: string;
  start: number;
  end: number;
  locators: Locator[];
};
export type ChildChunk = Chunk & { parent: number };

const minimumSection = 40;
const parentSize = 1500;
const childSize = 380;
const overlap = 48;

function sectionRanges(points: string[]) {
  const sections: { start: number; end: number; heading: string }[] = [];
  const stack: { depth: number; title: string }[] = [];
  let start = 0;
  let heading = "";
  let fence: { char: string; width: number } | undefined;
  for (let offset = 0; offset < points.length;) {
    const index = points.indexOf("\n", offset);
    const end = index < 0 ? points.length : index + 1;
    const line = points.slice(offset, end).join("").trimEnd();
    const delimiter = /^ {0,3}(\x60{3,}|~{3,})(.*)$/.exec(line);
    if (delimiter) {
      const run = delimiter[1];
      if (fence && run[0] === fence.char && run.length >= fence.width && !delimiter[2].trim()) fence = undefined;
      else if (!fence) fence = { char: run[0], width: run.length };
    } else if (!fence) {
      const match = /^ {0,3}(#{1,6})[ \t]+(.+)$/.exec(line);
      if (match) {
        if (offset > start) sections.push({ start, end: offset, heading });
        const depth = match[1].length;
        while (stack.length && stack.at(-1)!.depth >= depth) stack.pop();
        let titleEnd = match[2].length;
        while (titleEnd > 1 && match[2][titleEnd - 1] === "#") titleEnd--;
        stack.push({ depth, title: match[2].slice(0, titleEnd).trim() });
        heading = stack.map((item) => item.title).join(" / ");
        start = offset;
      }
    }
    offset = end;
  }
  if (start < points.length) sections.push({ start, end: points.length, heading });
  return sections;
}

function cut(points: string[], start: number, end: number, size: number, shared: number) {
  const parts: [number, number][] = [];
  for (let at = start; at < end;) {
    const limit = Math.min(at + size, end);
    let stop = limit;
    if (limit < end) {
      const floor = at + Math.floor(size * 0.6);
      for (const boundary of ["\n", "。", "！", "？", ".", ";", " "]) {
        let candidate = limit - 1;
        while (candidate >= floor && points[candidate] !== boundary) candidate--;
        if (candidate >= floor) {
          stop = candidate + 1;
          break;
        }
      }
    }
    parts.push([at, stop]);
    if (stop === end) break;
    at = Math.max(at + 1, stop - shared);
  }
  return parts;
}

export function splitSource(body: string, sourceBlocks: SourceBlock[]) {
  const points = Array.from(body);
  const blocks = sourceBlocks.filter((block) => block.start < block.end).sort((a, b) => a.start - b.start);
  const parents: Chunk[] = [];
  const children: ChildChunk[] = [];
  const pageBoundaries: number[] = [];
  let previousPage = "";
  for (const block of blocks) {
    if (block.locator.type !== "pdf" || !block.locator.page) continue;
    const page = String(block.locator.member ?? "") + ":" + block.locator.page;
    if (previousPage && previousPage !== page && pageBoundaries.at(-1) !== block.start) pageBoundaries.push(block.start);
    previousPage = page;
  }

  let firstBlock = 0;
  function chunk(start: number, end: number, heading: string, ordinal: number): Chunk {
    const locators: Locator[] = [];
    while (firstBlock < blocks.length && blocks[firstBlock].end <= start) firstBlock++;
    for (let index = firstBlock; index < blocks.length; index++) {
      const block = blocks[index];
      if (block.start >= end) break;
      if (block.end > start) locators.push(block.locator);
      if (locators.length >= 24) break;
    }
    return { start, end, heading, ordinal, body: points.slice(start, end).join(""),
      locators: locators.length ? locators : [{ type: "text", start, end }] };
  }

  let boundaryIndex = 0;
  for (const section of sectionRanges(points)) {
    const boundaries = [section.start];
    while (boundaryIndex < pageBoundaries.length && pageBoundaries[boundaryIndex] < section.end) {
      const at = pageBoundaries[boundaryIndex++];
      if (at > section.start) boundaries.push(at);
    }
    boundaries.push(section.end);
    const ranges = boundaries.slice(1).flatMap((end, index) => cut(points, boundaries[index], end, parentSize, 0));
    for (const [start, end] of ranges) {
      const parent = chunk(start, end, section.heading, parents.length);
      if (!parent.body.trim()) continue;
      parents.push(parent);
      for (const [from, to] of cut(points, start, end, childSize, end - start > minimumSection ? overlap : 0)) {
        const child = chunk(from, to, section.heading, children.length);
        if (child.body.trim()) children.push({ ...child, parent: parent.ordinal });
      }
    }
  }
  return { parents, children };
}
