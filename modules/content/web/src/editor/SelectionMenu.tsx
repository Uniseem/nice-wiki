import { Button, DropdownMenu, type DropdownMenuItemData, HStack, IconButton } from '@ui/kit';
import { EraserRegular as Eraser } from '@fluentui/react-icons';
import { NodeSelection } from '@tiptap/pm/state';
import { CellSelection } from '@tiptap/pm/tables';
import type { Editor } from '@tiptap/react';
import { BubbleMenu } from '@tiptap/react/menus';
import { isValidElement } from 'react';
import { t, useModelReadiness } from '@ui';
import { AnnotationPicker } from './AnnotationPicker';
import { codeLanguages, type EditorActions } from './commands';
import { alignMenu, changeCodeLanguage, clearFormatting, copyCodeBlock, highlightMenu, mediaMenu, tableMenu, textTools, turnMenu, useSelectionState } from './Toolbar';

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
        <GroupPicker item={highlightMenu(editor)} />
        <AnnotationPicker editor={editor} />
        <IconButton label={t('清除样式')} tooltip={t('清除样式')} size="sm" variant="ghost" icon={<Eraser />} onClick={() => clearFormatting(editor)} />
      </HStack>
    </BubbleMenu>
  );
}

const mediaTypes = ['image', 'video', 'drawing', 'attachment'];

// 选中图片、视频、画板或附件时浮在上方：宽度、替代文字、图注/显示名和删除不必再去右键菜单里找。
export function MediaMenu({ editor, contextOpen }: { editor: Editor; contextOpen: boolean }) {
  useSelectionState(editor);
  const noModel = useModelReadiness() === 'missing';
  const media = mediaMenu(editor, noModel);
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

// 光标在表格里（没有选中一段文字）时浮在表格上方：最常用的加行、加列、删行、删列直接点，其余在“更多”里。
export function TableMenu({ editor, contextOpen }: { editor: Editor; contextOpen: boolean }) {
  useSelectionState(editor);
  const table = tableMenu(editor);
  const chain = () => editor.chain().focus();
  const tableElement = () => {
    const { node } = editor.view.domAtPos(editor.state.selection.from);
    return (node instanceof Element ? node : node.parentElement)?.closest('table') ?? null;
  };
  return (
    <BubbleMenu editor={editor} updateDelay={100} options={{ placement: 'top-end', offset: 6, flip: true, shift: { padding: 8 } }}
      className="z-30"
      getReferencedVirtualElement={() => { const element = tableElement(); return element ? { getBoundingClientRect: () => element.getBoundingClientRect() } : null; }}
      shouldShow={({ editor: e, state: s }) => !contextOpen && e.isEditable && e.isActive('table') && (s.selection.empty || s.selection instanceof CellSelection)}>
      <HStack as="section" className="max-w-[calc(100vw-1rem)] rounded-xl border border-border bg-overlay/95 p-1 shadow-overlay backdrop-blur-md"
        role="toolbar" aria-label={t('表格工具栏')} wrap="wrap" align="center" gap={0.5}>
        <Button label={t('下方插入行')} size="sm" variant="ghost" onClick={() => chain().addRowAfter().run()} />
        <Button label={t('右侧插入列')} size="sm" variant="ghost" onClick={() => chain().addColumnAfter().run()} />
        <Button label={t('删除当前行')} size="sm" variant="ghost" onClick={() => chain().deleteRow().run()} />
        <Button label={t('删除当前列')} size="sm" variant="ghost" onClick={() => chain().deleteColumn().run()} />
        {table?.items && <DropdownMenu button={{ label: t('更多'), size: 'sm', variant: 'ghost' }} items={table.items} />}
      </HStack>
    </BubbleMenu>
  );
}

// 光标在代码块里时浮在代码块上方：直接切换语法高亮语言或复制代码。
export function CodeBlockMenu({ editor, contextOpen }: { editor: Editor; contextOpen: boolean }) {
  useSelectionState(editor);
  const current = String(editor.getAttributes('codeBlock').language || '');
  const codeElement = () => {
    const { node } = editor.view.domAtPos(editor.state.selection.from);
    return (node instanceof Element ? node : node.parentElement)?.closest('pre') ?? null;
  };
  return (
    <BubbleMenu editor={editor} updateDelay={100} options={{ placement: 'top-end', offset: 6, flip: true, shift: { padding: 8 } }}
      className="z-30"
      getReferencedVirtualElement={() => { const element = codeElement(); return element ? { getBoundingClientRect: () => element.getBoundingClientRect() } : null; }}
      shouldShow={({ editor: e }) => !contextOpen && e.isEditable && e.isActive('codeBlock')}>
      <HStack as="section" className="max-w-[calc(100vw-1rem)] rounded-xl border border-border bg-overlay/95 p-1 shadow-overlay backdrop-blur-md"
        role="toolbar" aria-label={t('代码块工具栏')} wrap="wrap" align="center" gap={0.5}>
        <DropdownMenu button={{ label: current || t('纯文本'), size: 'sm', variant: 'ghost' }} items={[...codeLanguages, 'other'].map((language) => ({
          label: language === 'plaintext' ? t('纯文本') : language === 'other' ? t('其他…') : language,
          onClick: () => void changeCodeLanguage(editor, language),
        }))} />
        <Button label={t('复制代码')} size="sm" variant="ghost" onClick={() => copyCodeBlock(editor)} />
      </HStack>
    </BubbleMenu>
  );
}
