import { Button } from '@astryxdesign/core/Button';
import { HStack, VStack } from '@astryxdesign/core/Layout';
import { TextArea } from '@astryxdesign/core/TextArea';
import { PageDialog, t } from '@ui';
import katex from 'katex';
import 'katex/dist/katex.min.css';
import { useEffect, useMemo, useState } from 'react';

// 公式：输入 LaTeX，下方实时预览；公开页同样用 KaTeX 渲染。
export function renderMath(latex: string): { html: string; error: string } {
  try {
    return { html: katex.renderToString(latex || '\\;', { displayMode: true, throwOnError: true }), error: '' };
  } catch (problem) {
    return { html: '', error: problem instanceof Error ? problem.message.replace(/^KaTeX parse error: /, '') : t('公式有误') };
  }
}

export function MathDialog({ initial, onSave, onClose }: { initial: string | null; onSave: (latex: string) => void; onClose: () => void }) {
  const [latex, setLatex] = useState(initial ?? '');
  useEffect(() => setLatex(initial ?? ''), [initial]);
  const preview = useMemo(() => renderMath(latex), [latex]);
  return (
    <PageDialog isForm title={initial === null ? t('插入公式') : t('编辑公式')} onClose={onClose}>
      <VStack gap={4}>
        <TextArea
          description={t('不用写 $$，直接写公式内容。')}
          label="LaTeX"
          placeholder={t('例如：E = mc^2 或 \\int_0^1 x^2\\,dx')}
          rows={4}
          value={latex}
          onChange={setLatex}
        />
        <div className="min-h-16 overflow-x-auto rounded-xl border border-border bg-surface-secondary px-4 py-3">
          {latex.trim() === '' ? <p className="text-center text-sm text-muted">{t('预览会显示在这里')}</p>
            : preview.error ? <p className="text-sm text-danger">{preview.error}</p>
            : <div dangerouslySetInnerHTML={{ __html: preview.html }} />}
        </div>
        <HStack gap={2} hAlign="end">
          <Button label={t('取消')} variant="ghost" onClick={onClose} />
          <Button isDisabled={!latex.trim() || !!preview.error} label={initial === null ? t('插入') : t('保存')} variant="primary" onClick={() => onSave(latex.trim())} />
        </HStack>
      </VStack>
    </PageDialog>
  );
}
