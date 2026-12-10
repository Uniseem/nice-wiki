import { Button } from '@astryxdesign/core/Button';
import { Token } from '@astryxdesign/core/Token';
import { HStack, VStack } from '@astryxdesign/core/Layout';
import { Text } from '@astryxdesign/core/Text';
import { EditorContent, useEditor } from '@tiptap/react';
import { api, ErrorBlock, fmtDateTime, LoadingBlock, PageDialog, useLoad, t } from '@ui';
import { fromBody, type JSONNode } from './convert';
import { DiffHighlight } from './editor/diff';
import { documentExtensions } from './editor/Editor';
import { useAnnotationLayer } from './editor/Annotation';
import { operationLabel, type HistoryEntry } from './types';

type Diff = { addedBlockIds: string[]; removedBlockIds: string[]; changedBlockIds: string[]; movedBlockIds: string[] };

// 查看某次发布的正文：只读显示，并按块标出这次发布相对上一次新增（绿）和修改（黄）的内容；删除的块不在这个版本里，只给数量。
export function VersionDialog({ documentId, entry, previous, first, onRollback, onClose }: {
  documentId: string;
  entry: HistoryEntry;
  previous: HistoryEntry | null;
  // 是否文档的首次发布（上一次发布不在列表里但确实存在时为 false，此时不做对比）。
  first: boolean;
  onRollback: (() => void) | null;
  onClose: () => void;
}) {
  const data = useLoad(async (signal) => {
    const read = await api<{ body: { content: JSONNode[] } }>(`/v1/documents/${documentId}/history/${entry.historyId}`, { signal });
    const diff = previous
      ? await api<Diff>(`/v1/documents/${documentId}/history:diff`, { method: 'POST', body: { leftRevisionId: previous.reference.publishedRevisionId, rightRevisionId: entry.reference.publishedRevisionId }, signal }).catch(() => null)
      : null;
    return { doc: fromBody(read.body), diff };
  }, [documentId, entry.historyId]);
  const diff = data.data?.diff;
  return (
    <PageDialog title={t('{0}于 {1}', operationLabel[entry.operation] ?? entry.operation, fmtDateTime(entry.createdAt))}
      onClose={onClose} width="min(50rem, 94vw)">
      <HStack gap={2} align="center" wrap="wrap">
        <Text type="supporting" color="secondary">{entry.authorAccountName}</Text>
        {first ? <Text type="supporting" color="secondary">{t('首次发布，以下是全部内容。')}</Text> : !previous ? null : diff ? (
          <>
            <Token label={t('新增 {0} 块', diff.addedBlockIds.length)} color="green" />
            <Token label={t('修改 {0} 块', diff.changedBlockIds.length)} color="orange" />
            {diff.removedBlockIds.length > 0 && <Token label={t('删除 {0} 块', diff.removedBlockIds.length)} color="red" />}
            <Text type="supporting" color="secondary">{t('与上一次发布相比')}</Text>
          </>
        ) : data.loading ? null : <Text type="supporting" color="secondary">{t('没能取到与上一次发布的对比。')}</Text>}
      </HStack>
      {data.error ? <ErrorBlock error={data.error} onRetry={data.reload} /> : !data.data ? <LoadingBlock lines={6} /> : (
        <VStack as="section" aria-label={t('历史版本正文')} tabIndex={0} className="min-h-0 min-w-0 max-h-[64dvh] overflow-auto overscroll-contain pe-2">
          <VersionBody key={entry.historyId} diff={diff ?? null} doc={data.data.doc} />
        </VStack>
      )}
      <HStack hAlign="end" gap={2}>
        <Button label={t('关闭')} variant="ghost" onClick={onClose} />
        {onRollback && <Button label={t('回滚到此版本')} isDisabled={!data.data} variant="primary" onClick={onRollback} />}
      </HStack>
    </PageDialog>
  );
}

export function VersionBody({ doc, diff }: { doc: JSONNode; diff: Diff | null }) {
  const editor = useEditor({
    editable: false,
    content: doc,
    extensions: [...documentExtensions(), DiffHighlight.configure({ added: new Set(diff?.addedBlockIds ?? []), changed: new Set(diff?.changedBlockIds ?? []) })],
    editorProps: { attributes: { class: 'nw-prose', 'aria-label': t('历史版本正文') } },
  });
  useAnnotationLayer(editor);
  return <EditorContent editor={editor} />;
}
