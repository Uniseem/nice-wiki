import { Button } from '@astryxdesign/core/Button';
import { Icon } from '@astryxdesign/core/Icon';
import { IconButton } from '@astryxdesign/core/IconButton';
import { HStack, VStack } from '@astryxdesign/core/Layout';
import { Popover } from '@astryxdesign/core/Popover';
import { Text } from '@astryxdesign/core/Text';
import { Minus, Pencil } from '@gravity-ui/icons';
import type { Editor } from '@tiptap/react';
import { mountAnnotations } from '@ui/annotation-layer';
import { annotationInk, brushNames, inkNames, isBrush, type BrushName, type Ink } from '@ui/annotation-strokes';
import { useEffect, useRef } from 'react';
import { t, useStoredState } from '@ui';

export const annotationNames: Record<BrushName, string> = {
  wavy: t('波浪线'), circle: t('圈出'), highlight: t('荧光笔'), underline: t('手绘下划线'),
  line: t('直线'), dotted: t('点状下划线'), double: t('双下划线'), strike: t('手绘删除线'),
  cross: t('打叉'), arrow: t('箭头'), bracket: t('括号'), box: t('方框'),
};

const inkLabels: Record<Ink, string> = {
  '': t('标注默认颜色'), gray: t('灰色'), purple: t('紫色'), red: t('红色'),
  orange: t('橙色'), yellow: t('黄色'), green: t('绿色'), blue: t('蓝色'),
};

// ArcMD 的拆分按钮：左侧重用上一笔，右侧是 12 种笔触、色盘和移除按钮。
export function AnnotationPicker({ editor }: { editor: Editor }) {
  const [last, setLast] = useStoredState<{ variant: BrushName; color: Ink }>('nw-editor-last-annotation', { variant: 'wavy', color: '' });
  const current = editor.getAttributes('annotation');
  const variant = isBrush(current.variant) ? current.variant : null;
  const color = (variant ? current.color : last.color) as Ink;
  const apply = (choice: BrushName, ink: Ink) => {
    setLast({ variant: choice, color: ink });
    editor.chain().focus().setMark('annotation', { variant: choice, color: ink }).run();
  };
  const clear = () => editor.chain().focus().unsetMark('annotation').run();

  return <HStack align="center" gap={0} className="rounded-md bg-default/50">
    <IconButton label={t('手绘标注：{0}', annotationNames[last.variant])} tooltip={t('手绘标注：{0}', annotationNames[last.variant])}
      size="sm" variant="ghost" icon={<Pencil />} onClick={() => apply(last.variant, last.color)} />
    <Popover alignment="end" label={t('手绘标注')} width="min(19rem, calc(100vw - 1rem))" padding={3} isModal={false} hasAutoFocus={false}
      content={<BrushPanel variant={variant} color={color}
        onPick={(choice) => choice === variant ? clear() : apply(choice, color)}
        onColor={(ink) => {
          if (variant) apply(variant, ink);
          else setLast({ ...last, color: ink });
        }}
        onClear={clear}
      />}>
      <IconButton label={t('选择手绘标注')} tooltip={t('选择手绘标注')} size="sm" variant="ghost" icon={<Icon icon="chevronDown" />} />
    </Popover>
  </HStack>;
}

function BrushPanel({ variant, color, onPick, onColor, onClear }: {
  variant: BrushName | null; color: Ink; onPick: (brush: BrushName) => void; onColor: (ink: Ink) => void; onClear: () => void;
}) {
  const samples = useRef<HTMLElement>(null);
  useEffect(() => {
    if (samples.current) return mountAnnotations(samples.current);
  }, []);
  return <VStack gap={3}>
    <Text weight="semibold">{t('手绘标注')}</Text>
    <VStack as="section" ref={samples} aria-label={t('手绘标注')} className="grid grid-cols-3 gap-1.5">
      {brushNames.map((item) => <button key={item} type="button" aria-pressed={variant === item}
        className="rounded-md border border-transparent bg-surface-secondary px-1 py-1.5 text-center text-sm hover:border-border aria-pressed:border-accent focus-visible:outline-2 focus-visible:outline-focus"
        onClick={() => onPick(item)}>
        <span aria-hidden className="block pb-1 text-base font-semibold"><span data-mark={item} data-mark-color={color || undefined}>Aa</span></span>
        <span className="block leading-tight">{annotationNames[item]}</span>
      </button>)}
    </VStack>
    <VStack gap={1}>
      <Text color="secondary">{t('颜色')}</Text>
      <HStack gap={0} className="grid grid-cols-8 justify-items-center">
        {(['', ...inkNames] as const).map((ink) => <IconButton key={ink} label={inkLabels[ink]} tooltip={inkLabels[ink]}
          aria-pressed={ink === color} size="sm" variant={ink === color ? 'secondary' : 'ghost'}
          icon={ink ? <span aria-hidden className="size-3 rounded-full" style={{ backgroundColor: annotationInk[ink] }} /> : <Minus />}
          onClick={() => onColor(ink)} />)}
      </HStack>
    </VStack>
    <Button label={t('移除标注')} size="sm" variant="secondary" isDisabled={!variant} onClick={onClear} />
  </VStack>;
}
