import { Button, Table, TableBody, TableCell, TableHeader, TableHeaderCell, TableRow } from '@ui/kit';
import { DatabaseRegular as Database } from '@fluentui/react-icons';
import { api, confirmAction, EmptyBlock, ErrorBlock, fmtRelative, LoadingBlock, newKey, Notice, PageHeader, Panel, StatusChip, useAction, useLoad, t } from '@ui';
import { useEffect } from 'react';

type TreeStatus = { documentId: string; title: string; state: 'ready' | 'pending' | 'failed'; sections: number; failure: string; updatedAt: string };
type Trees = { documents: TreeStatus[]; runtimeAvailable: boolean; siteOverview: string; siteOverviewUpdatedAt?: string };

const stateText: Record<TreeStatus['state'], { label: string; tone: 'success' | 'accent' | 'danger' }> = {
  ready: { label: t('已建好'), tone: 'success' }, pending: { label: t('排队中'), tone: 'accent' }, failed: { label: t('失败'), tone: 'danger' },
};

export default function KnowledgePage() {
  const trees = useLoad((signal) => api<Trees>('/v1/document-trees', { signal }), []);
  const { busy, run } = useAction();
  const pending = (trees.data?.documents ?? []).some((doc) => doc.state === 'pending');
  useEffect(() => {
    if (!pending) return;
    const timer = setInterval(trees.reload, 5000);
    return () => clearInterval(timer);
  }, [pending, trees.reload]);

  const rebuild = async (docs: TreeStatus[] | null) => {
    const ok = await confirmAction({
      title: docs?.length === 1 ? t('重建“{0}”的章节树？', docs[0].title) : t('重建全部文档的章节树？'),
      body: t('会用知识库模型重新生成章节摘要。正文没变的章节直接复用已有结果。'), confirmLabel: t('开始'), tone: 'warning',
    });
    if (!ok) return;
    await run(async () => {
      const idempotencyKey = newKey();
      await api('/v1/document-trees:rebuild', { method: 'POST', idempotencyKey, body: { idempotencyKey, ...(docs ? { documentIds: docs.map((doc) => doc.documentId) } : {}) } });
      trees.reload();
    }, t('已排队重建'));
  };

  const refreshOverview = () => run(async () => {
    const idempotencyKey = newKey();
    await api('/v1/site-overview:refresh', { method: 'POST', idempotencyKey, body: { idempotencyKey } });
  }, t('已开始重新生成，几分钟后刷新查看'));

  if (trees.error && !trees.data) return <ErrorBlock error={trees.error} onRetry={trees.reload} />;
  const data = trees.data;
  return (
    <div className="flex flex-col gap-6">
      <PageHeader title={t('知识库')} description={t('文档发布后，用开源 PageIndex 按标题建章节树，并由知识库模型给每节写摘要，供 AI 问答浏览和检索。不需要嵌入模型。')} />
      {!data ? <LoadingBlock lines={5} /> : (
        <>
          {!data.runtimeAvailable && <Notice status="warning" title={t('没有 PageIndex 运行时')}>{t('当前程序没有内嵌 PageIndex，章节树暂时无法建立。请使用正式发布的单文件版本。')}</Notice>}
          <Panel
            title={t('章节树')}
            description={pending ? t('有文档在排队，每 5 秒自动刷新。') : t('每篇已发布文档一棵。没配知识库模型时只按标题建树，不写摘要。')}
            actions={data.documents.length > 0 ? <Button isDisabled={busy} label={t('全部重建')} size="sm" variant="secondary" onClick={() => void rebuild(null)} /> : undefined}
          >
            {!data.documents.length ? <EmptyBlock icon={<Database />} title={t('还没有已发布文档')} description={t('发布文档后会自动建立章节树。')} /> : (
              <div className="overflow-x-auto">
                <Table hasHover>
                  <TableHeader>
                    <TableRow>
                      <TableHeaderCell>{t('文档')}</TableHeaderCell>
                      <TableHeaderCell>{t('状态')}</TableHeaderCell>
                      <TableHeaderCell>{t('章节数')}</TableHeaderCell>
                      <TableHeaderCell className="text-end">{t('操作')}</TableHeaderCell>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {data.documents.map((doc) => {
                      const state = stateText[doc.state];
                      return (
                        <TableRow key={doc.documentId}>
                          <TableCell>
                            <span className="block">{doc.title}</span>
                            <span className="text-xs text-muted">{fmtRelative(doc.updatedAt)}</span>
                          </TableCell>
                          <TableCell>
                            <StatusChip tone={state.tone}>{state.label}</StatusChip>
                            {doc.failure && <span className="mt-1 block max-w-md text-xs text-danger">{doc.failure}</span>}
                          </TableCell>
                          <TableCell className="tabular-nums">{doc.state === 'ready' ? doc.sections : '—'}</TableCell>
                          <TableCell className="text-end"><Button isDisabled={busy} label={t('重建')} size="sm" variant="ghost" onClick={() => void rebuild([doc])} /></TableCell>
                        </TableRow>
                      );
                    })}
                  </TableBody>
                </Table>
              </div>
            )}
          </Panel>
          <Panel
            title={t('全站概括')}
            description={data.siteOverviewUpdatedAt ? t('由各文档的 PageIndex 描述合成，AI 问答每次都会参考。生成于 {0}。', fmtRelative(data.siteOverviewUpdatedAt)) : t('由各文档的 PageIndex 描述合成，AI 问答每次都会参考。')}
            actions={<Button isDisabled={busy} label={t('立即重新生成')} size="sm" variant="ghost" onClick={() => void refreshOverview()} />}
          >
            {data.siteOverview ? <p className="max-h-96 overflow-auto whitespace-pre-wrap rounded-xl bg-surface-secondary px-4 py-3 text-sm leading-6 text-foreground/90">{data.siteOverview}</p> : <p className="py-4 text-center text-sm text-muted">{t('还没有生成。章节树建好后会自动生成，也可以点“立即重新生成”。')}</p>}
          </Panel>
        </>
      )}
    </div>
  );
}
