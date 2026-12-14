import { Button, DropdownMenu, type DropdownMenuItemData, HStack, IconButton } from '@ui/kit';
import { Eraser } from '@gravity-ui/icons';
import { NodeSelection } from '@tiptap/pm/state';
import type { Editor } from '@tiptap/react';
import { BubbleMenu } from '@tiptap/react/menus';
import { isValidElement } from 'react';
import { t } from '@ui';
import { AnnotationPicker } from './AnnotationPicker';
import type { EditorActions } from './commands';
import { alignMenu, clearFormatting, mediaMenu, textTools, turnMenu, useSelectionState } from './Toolbar';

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

const mediaTypes = ['image', 'video', 'drawing'];

// 选中图片、视频或画板时浮在上方：宽度、替代文字、图注和删除不必再去右键菜单里找。
export function MediaMenu({ editor, contextOpen }: { editor: Editor; contextOpen: boolean }) {
  useSelectionState(editor);
  const media = mediaMenu(editor);
  return (
    <BubbleMenu editor={editor} updateDelay={100} options={{ placement: 'top', offset: 8, flip: true, shift: { padding: 8 } }}
      className="z-40"
      shouldShow={({ editor: e, state: s }) => !contextOpen && e.isEditable && s.selection instanceof NodeSelection && mediaTypes.includes(s.selection.node.type.name)}>
      <HStack as="section" className="max-w-[calc(100vw-1rem)] rounded-xl border border-border bg-overlay/95 p-1 shadow-overlay backdrop-blur-md"
        role="toolbar" aria-label={t('媒体工具栏')} wrap="wrap" align="center" gap={0.5}>
        {(media?.items ?? []).map((item) => {
          if (item.type) return null;
          return item.items
            ? <DropdownMenu key={String(item.label)} button={{ label: String(item.label), size: 'sm', variant: 'ghost' }} items={item.items} />
            : <Button key={String(item.label)} label={String(item.label).replace(/…$/, '')} size="sm" variant="ghost" className={item.variant === 'destructive' ? 'text-danger' : undefined} onClick={item.onClick} />;
        })}
      </HStack>
    </BubbleMenu>
  );
}
