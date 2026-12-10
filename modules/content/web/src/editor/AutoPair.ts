import { Extension } from '@tiptap/core';
import { Plugin, PluginKey, TextSelection } from '@tiptap/pm/state';

// 括号映射、引号跳过和空对删除改编自 ArcMD v0.8.4 internal/editor/autopair.go。
// Copyright (c) 2026 ArcMD contributors，MIT。文档位置由 ProseMirror 的事务映射维护。
const pairs: Record<string, readonly [string, string]> = {
  '(': ['(', ')'], '[': ['[', ']'], '{': ['{', '}'],
  '"': ['“', '”'], "'": ['‘', '’'],
  // i18n-ignore：这些是原样进入正文的成对标点。
  '「': ['「', '」'], '『': ['『', '』'], '（': ['（', '）'],
  '【': ['【', '】'], '《': ['《', '》'], '“': ['“', '”'], '‘': ['‘', '’'], // i18n-ignore
};

type Pair = { start: number; end: number; open: string; close: string };
type Change = { add?: Pair; remove?: Pair };
const key = new PluginKey<Pair[]>('wikiAutoPair');

function matchesCloser(close: string, typed: string) {
  return close === typed || (close === '”' && typed === '"') || (close === '’' && typed === "'");
}

export const AutoPair = Extension.create({
  name: 'wikiAutoPair',
  addProseMirrorPlugins() {
    return [new Plugin<Pair[]>({
      key,
      state: {
        init: () => [],
        apply(transaction, current) {
          const change = transaction.getMeta(key) as Change | undefined;
          if (!transaction.docChanged && !change) return current;
          const mapped = current.flatMap((pair) => {
            if (pair === change?.remove) return [];
            const start = transaction.mapping.mapResult(pair.start, 1);
            const end = transaction.mapping.mapResult(pair.end, 1);
            const { doc } = transaction;
            if (start.deleted || end.deleted || end.pos + pair.close.length > doc.content.size ||
              doc.textBetween(start.pos, start.pos + pair.open.length) !== pair.open ||
              doc.textBetween(end.pos, end.pos + pair.close.length) !== pair.close) return [];
            return [{ ...pair, start: start.pos, end: end.pos }];
          });
          return change?.add ? [...mapped.slice(-63), change.add] : mapped;
        },
      },
      props: {
        handleTextInput(view, from, to, text) {
          if (view.composing) return false;
          const { state } = view;
          const { doc } = state;
          const start = doc.resolve(from);
          const end = doc.resolve(to);
          if (!start.sameParent(end) || !start.parent.isTextblock || start.parent.type.spec.code ||
            (state.storedMarks ?? start.marks()).some((mark) => mark.type.spec.code)) return false;
          if (from === to) {
            const closing = key.getState(state)?.findLast(pair => pair.end === from && matchesCloser(pair.close, text));
            if (closing) {
              view.dispatch(state.tr.setSelection(TextSelection.create(doc, from + closing.close.length)).setMeta(key, { remove: closing }));
              return true;
            }
          }
          const pair = pairs[text];
          if (!pair) return false;
          const before = doc.textBetween(start.start(), from);
          const after = doc.textBetween(to, end.end());
          const straightQuote = text === '"' || text === "'";
          if (before.endsWith('\\') || /\S+:\/\/\S*$/.test(before) ||
            (straightQuote && from === to && (/[\p{L}\p{N}]$/u.test(before) || /^[\p{L}\p{N}]/u.test(after)))) return false;
          const [open, close] = pair;
          const transaction = state.tr;
          if (from === to) transaction.insertText(open + close, from);
          else transaction.insertText(close, to).insertText(open, from);
          transaction.setSelection(TextSelection.create(transaction.doc, from + open.length, to + open.length));
          view.dispatch(transaction.setMeta(key, { add: { start: from, end: to + open.length, open, close } }));
          return true;
        },
        handleKeyDown(view, event) {
          if (event.key !== 'Backspace' || view.composing || !view.state.selection.empty) return false;
          const position = view.state.selection.from;
          const pair = key.getState(view.state)?.find(item => item.end === position && item.start + item.open.length === position);
          if (!pair) return false;
          view.dispatch(view.state.tr.delete(pair.start, pair.end + pair.close.length));
          return true;
        },
      },
    })];
  },
});
