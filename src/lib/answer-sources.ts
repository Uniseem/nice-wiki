export type AnswerSource = { id: string; document: string; title: string };

export const citationId = (href: string) => /^\/citation\/([0-9a-f-]{36})(?:[?#]|$)/i.exec(href)?.[1];

export function citedSources(answer: string, sources: AnswerSource[]) {
  const ids = new Set(Array.from(answer.matchAll(/\]\(\/citation\/([0-9a-f-]{36})(?=[?#)])/gi), (match) => match[1]));
  return sources.filter(({ id }) => ids.has(id));
}
