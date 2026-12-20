import { ContextMenu, ContextMenuItem, DropdownMenuSection, Dialog, DialogHeader, DropdownMenu, DropdownMenuDivider, type DropdownMenuItemData, type DropdownMenuOption, DropdownMenuSubMenu, HStack, VStack } from '@ui/kit';
import { ArrowUndoRegular as ArrowUturnCcwLeft, ArrowRedoRegular as ArrowUturnCwRight, TextBoldRegular as Bold, CodeRegular as Code, CopyRegular as Copy, DocumentTextRegular as FileText, EraserRegular as Eraser, TextFontRegular as Font, TextItalicRegular as Italic, TableRegular as LayoutHeaderCells, LinkRegular as Link, PaintBrushRegular as Paintbrush, EditRegular as Pencil, AddRegular as Plus, CutRegular as Scissors, TextStrikethroughRegular as Strikethrough, TextTRegular as Text, TextAlignCenterRegular as TextAlignCenter, TextAlignLeftRegular as TextAlignLeft, TextAlignRightRegular as TextAlignRight, TextUnderlineRegular as Underline } from '@fluentui/react-icons';
import { NodeSelection, TextSelection } from '@tiptap/pm/state';
import { useEditorState, type Editor } from '@tiptap/react';
import { askText, assetURL, errorText, notify, useModelReadiness, type AssetRef, t } from '@ui';
import { brushNames } from '@ui/annotation-strokes';
import { useState, type ReactNode } from 'react';
import { createPortal } from 'react-dom';
import { annotationNames } from './AnnotationPicker';
import { blockCommands, calloutKinds, codeLanguages, leaveBlockSelection, toggleCallout, type EditorActions } from './commands';
import { looksLikeMarkdown } from './paste';

const divider = { type: 'divider' } as const;
const colorSwatches = [
  { hex: '#F9DC67', label: t('黄色') },
  { hex: '#F3A0B8', label: t('粉色') },
  { hex: '#A9D59B', label: t('绿色') },
  { hex: '#98C7F8', label: t('蓝色') },
  { hex: '#C4A7EC', label: t('紫色') },
] as const;

const pickColors = (apply: (color: string | null) => void): DropdownMenuItemData[] => [
  ...colorSwatches.map(({ hex, label }) => ({
    label, icon: <span aria-hidden className="size-3 rounded-full border border-border" style={{ backgroundColor: hex }} />,
    onClick: () => apply(hex),
  })),
  { label: t('清除颜色'), onClick: () => apply(null) },
];

// 转换、对齐和文字快捷操作按 ArcMD v0.8.4 的 menus.go、tools.go 分组。
export function turnMenu(editor: Editor, actions: EditorActions): DropdownMenuItemData {
  const IDs = ['paragraph', 'h2', 'h3', 'h4', 'quote', 'bullet', 'ordered', 'task', 'code'];
  return { label: t('转换为'), icon: <Text />, items: blockCommands.filter((command) => IDs.includes(command.id)).map((command) => ({
    label: command.label, icon: <command.icon />, onClick: () => command.run(editor, actions),
  })) };
}

const directions = [
  { value: 'left', label: t('左对齐'), icon: TextAlignLeft },
  { value: 'center', label: t('居中对齐'), icon: TextAlignCenter },
  { value: 'right', label: t('右对齐'), icon: TextAlignRight },
] as const;

export function alignMenu(editor: Editor): DropdownMenuItemData {
  const align = editor.getAttributes('heading').align ?? editor.getAttributes('paragraph').align;
  const Icon = directions.find((item) => item.value === align)?.icon ?? TextAlignLeft;
  return { label: t('对齐方式'), icon: <Icon />, items: directions.map(({ value, label, icon: Direction }) => ({
    label, icon: <Direction />, onClick: () => {
      editor.chain().focus().updateAttributes('paragraph', { align: value }).updateAttributes('heading', { align: value }).run();
    },
  })) };
}

export function textTools(editor: Editor, actions: EditorActions, contextOrder = false) {
  const chain = () => editor.chain().focus();
  const bold = { label: t('加粗'), icon: <Bold />, active: editor.isActive('bold'), run: () => chain().toggleBold().run() };
  const italic = { label: t('斜体'), icon: <Italic />, active: editor.isActive('italic'), run: () => chain().toggleItalic().run() };
  const underline = { label: t('下划线'), icon: <Underline />, active: editor.isActive('underline'), run: () => chain().toggleUnderline().run() };
  const strike = { label: t('删除线'), icon: <Strikethrough />, active: editor.isActive('strike'), run: () => chain().toggleStrike().run() };
  const code = { label: t('行内代码'), icon: <Code />, active: editor.isActive('code'), run: () => chain().toggleCode().run() };
  const link = { label: t('链接'), icon: <Link />, active: editor.isActive('link'), run: actions.editLink };
  return contextOrder ? [bold, italic, underline, strike, code, link] : [bold, strike, italic, underline, link, code];
}

export function clearFormatting(editor: Editor) {
  editor.chain().focus().unsetAllMarks().updateAttributes('paragraph', { align: null }).updateAttributes('heading', { align: null }).run();
}

export function markMenu(editor: Editor): DropdownMenuItemData {
  return { label: t('手绘标注'), icon: <Pencil />, items: [
    ...brushNames.map((variant) => ({ label: annotationNames[variant], onClick: () => {
      const color = editor.getAttributes('annotation').color ?? '';
      editor.chain().focus().setMark('annotation', { variant, color }).run();
    } })),
    divider,
    { label: t('移除标注'), isDisabled: !editor.isActive('annotation'), onClick: () => editor.chain().focus().unsetMark('annotation').run() },
  ] };
}

export function highlightMenu(editor: Editor): DropdownMenuItemData {
  return { label: t('高亮'), icon: <Paintbrush />, items: pickColors((color) => {
    const chain = editor.chain().focus();
    if (color) chain.setHighlight({ color }).run();
    else chain.unsetHighlight().run();
  }) };
}

// 浮栏本身也会发送定位事务。只有正文、选择或待输入格式改变时才更新控件。
export function useSelectionState(editor: Editor) {
  useEditorState({
    editor,
    selector: ({ editor: active }) => ({ doc: active.state.doc, selection: active.state.selection, storedMarks: active.state.storedMarks }),
    equalityFn: (previous, next) => next !== null && previous.doc === next.doc && previous.selection.eq(next.selection) && previous.storedMarks === next.storedMarks,
  });
}

// 光标在表格里时的操作：插入/删除行列、表头、合并拆分、底色。格式菜单和浮动工具栏共用。
export function tableMenu(editor: Editor): DropdownMenuItemData | null {
  if (!editor.isActive('table')) return null;
  const chain = () => editor.chain().focus();
  return {
    label: t('表格'), icon: <LayoutHeaderCells />, items: [
      { label: t('上方插入行'), onClick: () => chain().addRowBefore().run() },
      { label: t('下方插入行'), onClick: () => chain().addRowAfter().run() },
      { label: t('左侧插入列'), onClick: () => chain().addColumnBefore().run() },
      { label: t('右侧插入列'), onClick: () => chain().addColumnAfter().run() },
      { label: t('切换表头行'), onClick: () => chain().toggleHeaderRow().run() },
      { label: t('合并单元格'), isDisabled: !editor.can().mergeCells(), onClick: () => chain().mergeCells().run() },
      { label: t('拆分单元格'), isDisabled: !editor.can().splitCell(), onClick: () => chain().splitCell().run() },
      { label: t('单元格底色'), items: pickColors((color) => chain().setCellAttribute('backgroundColor', color).run()) },
      divider,
      { label: t('删除当前行'), onClick: () => chain().deleteRow().run() },
      { label: t('删除当前列'), onClick: () => chain().deleteColumn().run() },
      { label: t('删除整个表格'), variant: 'destructive' as const, onClick: () => chain().deleteTable().run() },
    ],
  };
}

// 选中图片、视频、画板或附件时的操作：宽度、替代文字、图注/标题/显示名、删除。格式菜单和浮动工具栏共用。
export function mediaMenu(editor: Editor, noModel = false, onZoom?: (image: { src: string; alt: string }) => void): DropdownMenuItemData | null {
  const { selection } = editor.state;
  const media = selection instanceof NodeSelection && ['image', 'video', 'drawing', 'attachment'].includes(selection.node.type.name) ? selection.node : null;
  if (!media) return null;
  const chain = () => editor.chain().focus();
  const type = media.type.name;
  const { attrs } = media;
  const updateText = async (field: 'alt' | 'title' | 'caption' | 'displayName', label: string) => {
    const current = field === 'caption' ? (attrs.caption as { text?: string }[] | undefined)?.map((item) => item.text ?? '').join('') : attrs[field];
    const description = field === 'alt' ? (noModel ? t('给看不到图片的读者和搜索引擎看。') : t('给看不到图片的读者和搜索引擎看；留空则发布时由 AI 自动生成。'))
      : field === 'caption' ? t('显示在图片下方，留空则不显示。')
        : field === 'displayName' ? t('显示在附件下载卡片上的名称。')
          : t('显示在视频下方，也用于无障碍朗读。');
    const max = field === 'displayName' ? 255 : 500;
    const value = await askText({ title: label, label, defaultValue: String(current ?? ''), description, required: field === 'displayName',
      validate: (text) => text.length <= max ? null : t('最多 {0} 个字符', max) });
    if (value === null) return;
    const text = value.trim();
    const patch = field === 'alt' ? { alt: text || null, altSource: text ? 'manual' : 'auto' }
      : field === 'caption' ? { caption: text ? [{ type: 'text', text, marks: [] }] : [] }
        : field === 'displayName' ? { displayName: text || t('附件') }
          : { title: text };
    chain().updateAttributes(type, patch).run();
  };
  if (type === 'attachment') {
    return { label: t('附件'), items: [
      { label: t('显示名称…'), onClick: () => void updateText('displayName', t('显示名称')) },
      { label: t('删除'), variant: 'destructive' as const, onClick: () => chain().deleteSelection().run() },
    ] };
  }
  return { label: type === 'image' ? t('图片') : type === 'video' ? t('视频') : t('画板'), items: [
    { label: t('显示宽度'), items: [25, 50, 75, null].map((widthPercent) => ({
      label: widthPercent ? `${widthPercent}%` : t('原始宽度'),
      isDisabled: attrs.widthPercent === widthPercent,
      onClick: () => chain().updateAttributes(type, { widthPercent }).run(),
    })) },
    ...(type === 'image' ? [
      ...(onZoom ? [{ label: t('放大图片'), onClick: () => onZoom({ src: assetURL(attrs.asset as AssetRef), alt: String(attrs.alt ?? '') }) }] : []),
      { label: t('替代文字…'), onClick: () => void updateText('alt', t('替代文字')) },
    ] : []),
    type === 'video' ? { label: t('视频标题…'), onClick: () => void updateText('title', t('视频标题')) }
      : { label: t('图注…'), onClick: () => void updateText('caption', t('图注')) },
    { label: t('删除'), variant: 'destructive' as const, onClick: () => chain().deleteSelection().run() },
  ] };
}

export async function changeCodeLanguage(editor: Editor, choice: string) {
  const language = choice === 'other'
    ? await askText({ title: t('代码语言'), label: t('语言名称'), placeholder: t('如 kotlin、lua'), description: t('用于公开页语法高亮。'), required: true })
    : choice;
  if (language !== null) editor.chain().focus().updateAttributes('codeBlock', { language: language === 'plaintext' ? null : language.trim().toLowerCase() || null }).run();
}

export function copyCodeBlock(editor: Editor) {
  void navigator.clipboard.writeText(editor.state.selection.$from.parent.textContent).catch(clipboardError);
}

function useFormatMenus(editor: Editor, actions: EditorActions) {
  useSelectionState(editor);
  const noModel = useModelReadiness() === 'missing';
  const [zoomed, setZoomed] = useState<{ src: string; alt: string } | null>(null);
  const chain = () => editor.chain().focus();
  const callout = editor.getAttributes('callout').kind as string | undefined;

  const contextual: DropdownMenuItemData[] = [];
  const table = tableMenu(editor);
  if (table) contextual.push(table);
  if (callout) contextual.push({
    label: t('提示框'), items: [
      ...calloutKinds.map(({ kind, label, icon: Symbol }) => ({ label, icon: <Symbol />, isDisabled: kind === callout, onClick: () => toggleCallout(editor, kind) })),
      { label: t('取消提示框'), onClick: () => chain().lift('callout').run() },
    ],
  });
  const mediaItem = mediaMenu(editor, noModel, setZoomed);
  if (mediaItem) contextual.push(mediaItem);
  if (editor.isActive('codeBlock')) contextual.push({ label: t('代码块'), icon: <Code />, items: [
    { label: t('复制代码'), icon: <Copy />, onClick: () => copyCodeBlock(editor) },
    { label: t('代码语言'), items: [...codeLanguages, 'other'].map((language) => ({
      label: language === 'plaintext' ? t('纯文本') : language === 'other' ? t('其他…') : language,
      onClick: () => void changeCodeLanguage(editor, language),
    })) },
  ] });

  const insert: DropdownMenuItemData = { label: t('插入'), icon: <Plus />, items: [t('结构'), t('媒体'), t('文本'), t('列表')].map((group) => ({
    type: 'section', title: group, items: blockCommands.filter((command) => command.group === group).map((command) => ({
      label: command.label, icon: <command.icon />, onClick: () => { leaveBlockSelection(editor); command.run(editor, actions); },
    })),
  })) };
  const format: DropdownMenuOption[] = [turnMenu(editor, actions), alignMenu(editor), markMenu(editor), highlightMenu(editor), insert,
    ...(contextual.length ? [divider, ...contextual] : []),
  ];
  return { format, zoomed, setZoomed };
}

function clipboardError(error: unknown) {
  notify.error(t('剪贴板操作失败'), errorText(error));
}

async function copySelection(editor: Editor, plain: boolean, cut = false) {
  const selection = editor.state.selection;
  try {
    const { dom, text } = editor.view.serializeForClipboard(selection.content());
    if (plain) await navigator.clipboard.writeText(text);
    else await navigator.clipboard.write([new ClipboardItem({
      'text/plain': new Blob([text], { type: 'text/plain' }),
      'text/html': new Blob([dom.innerHTML], { type: 'text/html' }),
    })]);
    if (cut && editor.state.selection.eq(selection)) editor.chain().focus().deleteSelection().run();
  } catch (error) { clipboardError(error); }
}

async function pasteSelection(editor: Editor, plain: boolean) {
  try {
    const view = editor.view;
    if (!plain) {
      const items = await navigator.clipboard.read();
      const rich = items.find((item) => item.types.includes('text/html') && !item.types.includes('vscode-editor-data'));
      if (rich) { editor.commands.focus(); view.pasteHTML(await (await rich.getType('text/html')).text()); return; }
    }
    const text = await navigator.clipboard.readText();
    editor.commands.focus();
    if (!plain && !view.state.selection.$from.parent.type.spec.code && looksLikeMarkdown(text)) {
      const { markdownToHTML } = await import('./markdown');
      view.pasteHTML(markdownToHTML(text));
      return;
    }
    view.pasteText(text);
  } catch (error) { clipboardError(error); }
}

function contextRows(items: DropdownMenuOption[]): ReactNode {
  return items.map((entry, index) => {
    if (entry.type === 'divider') return <DropdownMenuDivider key={index} />;
    if (entry.type === 'section') return contextRows(entry.items);
    if (entry.items) return <DropdownMenuSubMenu key={index} label={entry.label} icon={entry.icon}>{contextRows(entry.items)}</DropdownMenuSubMenu>;
    return <ContextMenuItem key={index} label={entry.label} icon={entry.icon} onClick={entry.onClick} isDisabled={entry.isDisabled} variant={entry.variant} />;
  });
}

// ArcMD 的文档角落只保留“更多格式”。右键在同一套命令前加快捷格式和剪贴板。
export function EditorControls({ editor, editable, actions, toolsHost, onContextChange, children }: {
  editor: Editor; editable: boolean; actions: EditorActions; toolsHost: HTMLElement | null; onContextChange: (open: boolean) => void; children: ReactNode;
}) {
  const { format, zoomed, setZoomed } = useFormatMenus(editor, actions);
  const { selection } = editor.state;
  const empty = selection.empty;
  const inline = !empty && !(selection instanceof NodeSelection) && !editor.isActive('codeBlock');
  const clipboard: DropdownMenuOption[] = [
    { label: t('剪切'), icon: <Scissors />, isDisabled: empty, onClick: () => void copySelection(editor, false, true) },
    { label: t('复制'), icon: <Copy />, isDisabled: empty, onClick: () => void copySelection(editor, false) },
    { label: t('复制为纯文本'), isDisabled: empty, onClick: () => void copySelection(editor, true) },
    { label: t('粘贴'), icon: <FileText />, onClick: () => void pasteSelection(editor, false) },
    { label: t('粘贴为纯文本'), onClick: () => void pasteSelection(editor, true) },
  ];
  const corner = editable && <DropdownMenu alignment="end" menuWidth="13rem" hasChevron={false}
    button={{ label: t('文字格式与插入'), icon: <Font />, isIconOnly: true, variant: 'ghost', size: 'sm' }}
    items={[
      ...format, divider,
      { label: t('撤销'), icon: <ArrowUturnCcwLeft />, isDisabled: !editor.can().undo(), onClick: () => editor.chain().focus().undo().run() },
      { label: t('重做'), icon: <ArrowUturnCwRight />, isDisabled: !editor.can().redo(), onClick: () => editor.chain().focus().redo().run() },
    ]} />;
  return <>
    {toolsHost && corner && createPortal(corner, toolsHost)}
    <VStack onContextMenuCapture={(event) => {
      if (!editable || event.button !== 2) return;
      const position = editor.view.posAtCoords({ left: event.clientX, top: event.clientY });
      if (!position) return;
      const { from, to } = editor.state.selection;
      if (!editor.state.selection.empty && position.pos >= from && position.pos <= to) return;
      const node = position.inside >= 0 ? editor.state.doc.nodeAt(position.inside) : null;
      if (node?.isAtom && !node.isText && NodeSelection.isSelectable(node)) editor.commands.setNodeSelection(position.inside);
      else editor.view.dispatch(editor.state.tr.setSelection(TextSelection.near(editor.state.doc.resolve(position.pos))));
    }}>
      <ContextMenu label={t('文档右键菜单')} menuWidth="15rem" isDisabled={!editable} onOpenChange={onContextChange} menuContent={<>
        {inline && <>
          <DropdownMenuSection layout="row" aria-label={t('文本格式')}>
            {[...textTools(editor, actions, true), { label: t('清除样式'), icon: <Eraser />, active: false, run: () => clearFormatting(editor) }].map((item) =>
              <ContextMenuItem key={item.label} aria-label={item.label} label={<span className="sr-only">{item.label}</span>} icon={item.icon} onClick={item.run} />)}
          </DropdownMenuSection>
          <DropdownMenuDivider />
        </>}
        {contextRows([...clipboard, divider, ...format])}
      </>}>{children}</ContextMenu>
    </VStack>
    {zoomed && <Dialog isOpen onOpenChange={(open) => { if (!open) setZoomed(null); }} width="min(60rem, 94vw)" padding={4}>
      <VStack gap={3}>
        <DialogHeader title={t('放大图片')} hasDivider={false} onOpenChange={(open) => { if (!open) setZoomed(null); }} />
        <img alt={zoomed.alt} src={zoomed.src} className="max-h-[72dvh] w-full object-contain" />
      </VStack>
    </Dialog>}
  </>;
}
