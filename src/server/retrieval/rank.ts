export function textTokens(text: string): string[] {
  const matches = text.normalize("NFKC").toLowerCase()
    .match(/\p{Script=Han}+|(?:(?!\p{Script=Han})[\p{L}\p{N}])(?:(?!\p{Script=Han})[\p{L}\p{N}_+#.-])*/gu) ?? [];
  const tokens: string[] = [];
  for (const token of matches) {
    const runes = Array.from(token);
    if (/^\p{Script=Han}+$/u.test(token) && runes.length > 1) {
      for (let i = 0; i < runes.length - 1; i++) tokens.push(runes[i] + runes[i + 1]);
    } else {
      tokens.push(token.replace(/[._-]+$/u, ""));
    }
  }
  return tokens;
}

export function indexedText(text: string) {
  return textTokens(text).join(" ");
}

export function ftsQuery(text: string) {
  const tokens = [...new Set(textTokens(text))].slice(0, 80);
  return tokens.map((token) => '"' + token.replaceAll('"', '""') + '"' +
    (/^\p{Script=Han}$/u.test(token) ? "*" : "")).join(" OR ");
}

export function fuseRanks<T>(lanes: { weight: number; entries: T[] }[], id: (item: T) => number) {
  const ranked = new Map<number, { item: T; score: number }>();
  for (const { weight, entries } of lanes) {
    const seen = new Set<number>();
    entries.forEach((item, index) => {
      const key = id(item);
      if (seen.has(key)) return;
      seen.add(key);
      const entry = ranked.get(key) ?? { item, score: 0 };
      entry.score += weight / (61 + index);
      ranked.set(key, entry);
    });
  }
  return [...ranked.values()].sort((a, b) => b.score - a.score || id(a.item) - id(b.item));
}

export function diversify<T>(ranked: { item: T; score: number }[], count: number, body: (item: T) => string) {
  const candidates = ranked.map((entry) => ({ ...entry, tokens: new Set(textTokens(body(entry.item))), redundancy: 0 }));
  const selected: T[] = [];
  const top = ranked[0]?.score || 1;
  while (candidates.length && selected.length < count) {
    const reward = (i: number) => 0.7 * candidates[i].score / top - 0.3 * candidates[i].redundancy;
    let best = 0;
    for (let i = 1; i < candidates.length; i++) if (reward(i) > reward(best)) best = i;
    const [winner] = candidates.splice(best, 1);
    selected.push(winner.item);
    for (const candidate of candidates) {
      let overlap = 0;
      for (const token of winner.tokens) if (candidate.tokens.has(token)) overlap++;
      const union = candidate.tokens.size + winner.tokens.size - overlap;
      candidate.redundancy = Math.max(candidate.redundancy, union ? overlap / union : 0);
    }
  }
  return selected;
}

export function cleanPassage(text: string) {
  let fence = "";
  return text.split("\n").map((line) => {
    const match = /^\s{0,3}(\x60{3,}|~{3,})/.exec(line);
    if (match && (!fence || match[1][0] === fence[0] && match[1].length >= fence.length)) {
      fence = fence ? "" : match[1];
      return "";
    }
    return fence ? line : line.replace(/^\s{0,3}(?:#{1,6}\s+|>\s?|[-*+]\s+)/, "")
      .replace(/!?\[([^\]]*)\]\([^)]+\)/g, "$1").replace(/\*\*/g, "");
  }).join("\n").trim();
}
