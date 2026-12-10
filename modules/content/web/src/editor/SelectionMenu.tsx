import { DropdownMenu, type DropdownMenuItemData } from '@astryxdesign/core/DropdownMenu';
import { IconButton } from '@astryxdesign/core/IconButton';
import { HStack } from '@astryxdesign/core/Layout';
import { Eraser } from '@gravity-ui/icons';
import { NodeSelection } from '@tiptap/pm/state';
import type { Editor } from '@tiptap/react';
import { BubbleMenu } from '@tiptap/react/menus';
import { isValidElement } from 'react';
import { t } from '@ui';
import { AnnotationPicker } from './AnnotationPicker';
import type { EditorActions } from './commands';
import { alignMenu, clearFormatting, textTools, turnMenu, useSelectionState } from './Toolbar';

function GroupPicker({ item }: { item: DropdownMenuItemData }) {
  return <DropdownMenu hasChevron={false} button={{ label: String(item.label), icon: isValidElement(item.icon) ? item.icon : undefined, isIconOnly: true, variant: 'ghost', size: 'sm' }}
    items={item.items ?? []} />;
}

// ArcMD 按转换、对齐、文字格式、手绘标注和清除样式排列。选区定住后才显示。
export function SelectionMenu({ editor, actions, contextOpen }: { editor: Editor; actions: EditorActions; contextOpen: boolean }) {
  useSelectionState(editor);
  return (
    <BubbleMenu editor={editor} updateDelay={100} options={{ placement: 'top', offset: 8, flip: true, shift: { padding: 8 } }}
      className="z-40"
      shouldShow={({ editor: e, view, state: s, element, from, to }) =>
        !contextOpen && (view.hasFocus() || element.contains(document.activeElement)) && e.isEditable && from !== to &&
        !(s.selection instanceof NodeSelection) && !e.isActive('codeBlock') && s.doc.textBetween(from, to).trim() !== ''}>
      <HStack as="section" className="max-w-[calc(100vw-1rem)] rounded-xl border border-border bg-overlay/95 p-1 shadow-overlay backdrop-blur-md"
        role="toolbar" aria-label={t('选区工具栏')} wrap="wrap" align="center" gap={0.5}>
        <GroupPicker item={turnMenu(editor, actions)} />
        <GroupPicker item={alignMenu(editor)} />
        <span aria-hidden className="mx-0.5 h-4 w-px bg-separator" />
        {textTools(editor, actions).map((item) => <IconButton key={item.label} label={item.label} tooltip={item.label}
          size="sm" variant={item.active ? 'secondary' : 'ghost'} aria-pressed={item.active} icon={item.icon} onClick={item.run} />)}
        <AnnotationPicker editor={editor} />
        <IconButton label={t('清除样式')} tooltip={t('清除样式')} size="sm" variant="ghost" icon={<Eraser />} onClick={() => clearFormatting(editor)} />
      </HStack>
    </BubbleMenu>
  );
}
