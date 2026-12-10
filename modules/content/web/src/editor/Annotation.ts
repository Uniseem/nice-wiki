import { Extension, Mark } from '@tiptap/core';
import { isBrush, inkNames, type Ink } from '@ui/annotation-strokes';
import { mountAnnotations } from '@ui/annotation-layer';
import { useEffect } from 'react';
import type { Editor } from '@tiptap/react';

export const Annotation = Mark.create({
  name: 'annotation',
  addAttributes() {
    return {
      variant: { default: null, parseHTML: (element) => element.dataset.mark },
      color: { default: '', parseHTML: (element) => inkNames.includes(element.dataset.markColor as Exclude<Ink, ''>) ? element.dataset.markColor : '' },
    };
  },
  parseHTML() {
    return [{ tag: 'span[data-mark]', getAttrs: (element) => isBrush((element as HTMLElement).dataset.mark) ? null : false }];
  },
  renderHTML({ mark }) {
    return ['span', { 'data-mark': mark.attrs.variant, ...(mark.attrs.color ? { 'data-mark-color': mark.attrs.color } : {}) }, 0];
  },
});

export const ParagraphAlignment = Extension.create({
  name: 'paragraphAlignment',
  addGlobalAttributes() {
    return [{
      types: ['paragraph', 'heading'],
      attributes: {
        align: {
          default: null,
          parseHTML: (element) => ['left', 'center', 'right'].includes(element.style.textAlign) ? element.style.textAlign : null,
          renderHTML: (attrs) => attrs.align ? { style: `text-align:${attrs.align}` } : {},
        },
      },
    }];
  },
});

export function useAnnotationLayer(editor: Editor | null, editable = false) {
  useEffect(() => {
    if (editor) return mountAnnotations(editor.view.dom, editable);
  }, [editor, editable]);
}
