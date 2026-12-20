import { Button, HStack, Token, VStack } from '@ui/kit';
import { HistoryRegular as ClockArrowRotateLeft } from '@fluentui/react-icons';
import { api, confirmAction, EmptyBlock, ErrorBlock, fmtDateTime, fmtRelative, LoadingBlock, PageDialog, notify, errorText, SelectInput, TextAreaInput, TextInput, useLoad, useModelReadiness, t } from '@ui';
import { useMemo, useRef, useState } from 'react';
import { VersionDialog } from './VersionDialog';
import { flatten, operationLabel, pathPattern, subtree, type HistoryEntry, type Meta } from './types';

const pathHint = t('只用小写字母、数字和连字符，例如 getting-started。发布后仍可在页面设置里修改，旧地址会自动跳转。');

// 页面设置：标题以外的元数据（路径、搜索摘要）。
export function SettingsDialog({ meta, onSaved, onClose }: { meta: Meta; onSaved: () => Promise<void>; onClose: () => void }) {
  const [path, setPath] = useState(meta.pathSegment ?? '');
  const [seo, setSeo] = useState(meta.seoDescription ?? '');
  const [busy, setBusy] = useState(false);
  // 没接入模型时不承诺 AI 生成：路径会是随机短名，摘要会空着。
  const noModel = useModelReadiness() === 'missing';
  const invalid = path !== '' && !pathPattern.test(path);
  const save = async () => {
    setBusy(true);
    try {
      await api(`/v1/documents/${meta.documentId}/metadata`, {
        method: 'PUT', body: { title: meta.title, pathSegment: path || meta.pathSegment, seoDescription: seo.trim() || null, shareImage: meta.shareImage ?? null, expectedRevision: meta.revision },
      });
      notify.success(t('页面设置已保存'));
      await onSaved();
    } catch (problem) {
      notify.error(t('保存失败'), errorText(problem));
    } finally { setBusy(false); }
  };
  return (
    <PageDialog title={t('页面设置')} onClose={() => { if (!busy) onClose(); }} isForm>
      <form onSubmit={(event) => { event.preventDefault(); if (!invalid && !busy) void save(); }}>
        <VStack gap={4}>
          <TextInput
            description={meta.pathSegment ? pathHint : noModel ? t('未接入模型：留空时首次发布用随机短名，建议现在自己填。') : t('留空时首次发布由 AI 按标题生成英文路径，也可以现在自己填。')}
            error={invalid ? t('格式不对：只能用小写字母、数字和连字符') : null}
            label={t('页面路径')}
            placeholder="getting-started"
            value={path}
            onChange={(value) => setPath(value.trim().toLowerCase())}
          />
          <TextAreaInput description={noModel ? t('显示在搜索结果和分享卡片里。未接入模型时不会自动生成，建议自己填。') : t('显示在搜索结果和分享卡片里。留空时发布由 AI 按正文生成。')} label={t('搜索摘要')} maxLength={300} rows={3} value={seo} onChange={setSeo} />
          <HStack hAlign="end" gap={2}>
            <Button label={t('取消')} isDisabled={busy} onClick={onClose} />
            <Button label={t('保存')} isDisabled={invalid} type="submit" variant="primary" isLoading={busy} />
          </HStack>
        </VStack>
      </form>
    </PageDialog>
  );
}

export function confirmTrashDocument(doc: Meta, hasChildren: boolean) {
  return confirmAction({
    title: t('删除“{0}”？', doc.title),
    body: hasChildren ? t('这篇文档含有子文档，会一起移入回收站。已发布的页面会立即失效，可以在回收站恢复。')
      : t('文档会移入回收站，可以恢复。已发布的页面会立即失效。'),
    confirmLabel: t('移入回收站'), tone: 'danger',
  });
}

export function trashDocument(doc: Meta, treeRevision: number, includeSubtree: boolean) {
  return api(`/v1/documents/${doc.documentId}:trash`, { method: 'POST', body: {
    expectedRevision: doc.revision, expectedTreeRevision: treeRevision, includeSubtree, replacementDocumentId: null,
  } });
}

// 移动到：可选的新父级是顶层或除自己与后代之外的任一文档。
export function MoveDialog({ meta, docs, onMove, onClose }: { meta: Meta; docs: Meta[]; onMove: (parentId: string | null) => Promise<void>; onClose: () => void }) {
  const options = useMemo(() => {
    const banned = subtree(docs, meta.documentId);
    return [{ value: '__root', label: t('顶层（不放在任何文档下）') }, ...flatten(docs).filter((row) => !banned.has(row.doc.documentId)).map((row) => ({
      value: row.doc.documentId, label: `${'\u3000'.repeat(row.depth)}${row.doc.title}`, text: row.doc.title,
    }))];
  }, [docs, meta.documentId]);
  const [target, setTarget] = useState<string>(meta.parentId ?? '__root');
  const [busy, setBusy] = useState(false);
  return (
    <PageDialog title={t('移动“{0}”', meta.title)} onClose={() => { if (!busy) onClose(); }} isForm>
      <SelectInput description={t('子文档会跟着一起移动；已发布的页面地址会变化，旧地址自动跳转。')} label={t('放到')} options={options} value={target} onChange={setTarget} />
      <HStack hAlign="end" gap={2}>
        <Button label={t('取消')} isDisabled={busy} onClick={onClose} />
        <Button label={t('移动')} isDisabled={target === (meta.parentId ?? '__root')} variant="primary" onClick={async () => { setBusy(true); try { await onMove(target === '__root' ? null : target); } finally { setBusy(false); } }} isLoading={busy} />
      </HStack>
    </PageDialog>
  );
}

// 发布历史：每次发布、撤回、回滚各一条；可以把正文回滚到某次发布并重新发布。
export function HistoryDrawer({ documentId, writable, published, onRollback, onClose }: { documentId: string; writable: boolean; published: boolean; onRollback: (historyId: string) => Promise<void>; onClose: () => void }) {
  const history = useLoad((signal) => api<{ history: HistoryEntry[]; pageInfo: { hasMore: boolean } }>(`/v1/documents/${documentId}/history?limit=50`, { signal }).then((result) => { more.current = result.pageInfo.hasMore; return result.history; }), [documentId]);
  const [viewing, setViewing] = useState<number | null>(null);
  // 只取了前 50 条：最后一条之前若还有更早的发布，它的“上一次”不在列表里，不能当成首次发布。
  const more = useRef(false);
  const rollback = async (entry: HistoryEntry) => {
    const ok = await confirmAction({ title: t('回滚到这个版本？'), body: t('正文会回到 {0} 的发布内容，并作为新的发布上线；当前草稿会被覆盖。', fmtDateTime(entry.createdAt)), confirmLabel: t('回滚并发布'), tone: 'warning' });
    if (ok) await onRollback(entry.historyId);
  };
  return (
    <>
    <PageDialog title={t('发布历史')} onClose={onClose}>
      {history.error ? <ErrorBlock error={history.error} onRetry={history.reload} /> : history.loading ? <LoadingBlock /> : !history.data?.length ? (
        <EmptyBlock icon={<ClockArrowRotateLeft />} title={t('还没有发布记录')} description={t('发布之后，每个版本都会出现在这里。')} />
      ) : (
        <ol className="relative flex flex-col gap-1 border-s border-separator ps-5">
          {history.data.map((entry, index) => (
            <li key={entry.historyId} className="relative rounded-xl p-3 transition-colors hover:bg-default/60">
              <span className={`absolute -start-[26px] top-4 size-2.5 rounded-full ${index === 0 && published ? 'bg-accent' : 'bg-border'}`} />
              <div className="flex flex-wrap items-center gap-2">
                <Token label={operationLabel[entry.operation] ?? entry.operation} color={entry.operation === 'withdraw' ? "orange" : entry.operation === 'rollback' ? "blue" : "green"} />
                <span className="text-sm text-foreground">{entry.authorAccountName}</span>
                <span className="text-xs text-muted" title={fmtDateTime(entry.createdAt)}>{fmtRelative(entry.createdAt)}</span>
              </div>
              {/* 文档仍在发布时最新一条就是线上版本，不必回滚到它；撤回后（历史里不单独记撤回）每条都能回滚重新发布。 */}
              <div className="mt-2 flex flex-wrap items-center gap-2">
                <Button label={t('查看')} size="sm" variant="ghost" onClick={() => setViewing(index)} />
                {entry.operation !== 'withdraw' && (index === 0 && published ? <span className="text-xs text-muted">{t('当前线上版本')}</span> : (
                  <Button label={t('回滚到此版本')} isDisabled={!writable} size="sm" variant="secondary" onClick={() => rollback(entry)} />
                ))}
              </div>
            </li>
          ))}
        </ol>
      )}
    </PageDialog>
    {viewing !== null && history.data?.[viewing] && (
      <VersionDialog
        documentId={documentId}
        entry={history.data[viewing]}
        first={viewing + 1 === history.data.length && !more.current}
        previous={history.data[viewing + 1] ?? null}
        onClose={() => setViewing(null)}
        onRollback={writable && !(viewing === 0 && published) ? () => { const entry = history.data![viewing]; setViewing(null); void rollback(entry); } : null}
      />
    )}
    </>
  );
}
