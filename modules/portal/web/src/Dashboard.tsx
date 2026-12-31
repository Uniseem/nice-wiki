import { DocumentTextRegular as FileText, AddRegular as Plus } from '@fluentui/react-icons';
import { api, EmptyBlock, ErrorBlock, LoadingBlock, navigate, PageHeader, useHasGrant, useLoad, useModelReadiness, t } from '@ui';
import { Button, Heading, Icon, List, ListItem, Text, Timestamp } from '@ui/kit';
import type { MouseEvent, ReactNode } from 'react';

type Doc = { documentId: string; title: string; state: string; lastPublishedAt?: string | null };
type Tree = { documents: Doc[]; pendingUpdateDocumentIds: string[] };

const open = (href: string) => (event: MouseEvent) => {
  if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) return;
  event.preventDefault();
  navigate(href);
};

// 后台首页：站点还缺什么（接入模型、开启问答、发布第一篇），以及接着要写的文档。
export default function Dashboard() {
  const canRead = useHasGrant('content.read');
  const canEdit = useHasGrant('content.edit');
  const canQa = useHasGrant('qa.manage');
  const models = useModelReadiness();
  const tree = useLoad((signal) => canRead ? api<Tree>('/v1/tree', { signal }) : Promise.resolve(null), [canRead]);
  const qa = useLoad((signal) => canQa ? api<{ policy: { enabled: boolean } }>('/v1/admin/policy', { signal }).then((result) => result.policy.enabled) : Promise.resolve(null), [canQa]);

  const documents = tree.data?.documents ?? [];
  const pending = new Set(tree.data?.pendingUpdateDocumentIds ?? []);
  const published = documents.filter((doc) => doc.state === 'published');
  const drafts = documents.filter((doc) => doc.state === 'draft');
  const unpublished = [...drafts, ...published.filter((doc) => pending.has(doc.documentId))].slice(0, 6);
  const recent = published.filter((doc) => doc.lastPublishedAt)
    .sort((a, b) => (b.lastPublishedAt ?? '').localeCompare(a.lastPublishedAt ?? '')).slice(0, 6);

  const steps: { title: string; action?: ReactNode }[] = [];
  if (models === 'missing') steps.push({
    title: t('接入模型'),
    action: <Button label={t('去接入')} size="sm" variant="ghost" onClick={() => navigate('/admin/models')} />,
  });
  if (canQa && qa.data === false) steps.push({
    title: t('开启 AI 问答'),
    action: <Button label={t('去设置')} size="sm" variant="ghost" onClick={() => navigate('/admin/qa?tab=policy')} />,
  });
  if (canEdit && tree.data && !published.length) steps.push({ title: t('发布第一篇文档') });

  return (
    <>
      <PageHeader title={t('仪表盘')} actions={canEdit && (
        <Button label={t('新建文档')} variant="primary" icon={<Icon icon={Plus} />} onClick={() => navigate('/admin/content?new=1')} />
      )} />
      {steps.length > 0 && (
        <section aria-labelledby="nw-setup">
          <Heading id="nw-setup" level={3} accessibilityLevel={2}>{t('站点准备')}</Heading>
          <ul className="mt-2 divide-y divide-separator border-y border-separator">
            {steps.map((step) => (
              <li key={step.title} className="flex min-h-11 items-center justify-between gap-3 py-2 text-sm">
                {step.title}
                {step.action}
              </li>
            ))}
          </ul>
        </section>
      )}
      {canRead && (
        tree.error ? <ErrorBlock error={tree.error} onRetry={tree.reload} /> : !tree.data ? <LoadingBlock /> : !documents.length ? (
          !steps.length && <EmptyBlock title={t('还没有文档')} icon={<Icon icon={FileText} />} />
        ) : (
          <div className="grid gap-6 lg:grid-cols-2">
            <DocumentList title={t('继续编辑')} empty={t('没有未发布的修改。')} documents={unpublished} pending={pending} />
            <DocumentList title={t('最近发布')} empty={t('还没有发布过文档。')} documents={recent} pending={pending}
              footer={<a href="/admin/content" onClick={open('/admin/content')} className="text-sm text-muted underline-offset-4 hover:text-foreground hover:underline">
                {t('全部文档（{0} 篇已发布 · {1} 篇草稿）', published.length, drafts.length)}</a>} />
          </div>
        )
      )}
    </>
  );
}

function DocumentList({ title, empty, documents, pending, footer }: { title: string; empty: string; documents: Doc[]; pending: Set<string>; footer?: ReactNode }) {
  return (
    <section className="flex min-w-0 flex-col gap-2">
      <Heading level={3} accessibilityLevel={2}>{title}</Heading>
      {!documents.length ? <p className="py-2 text-sm text-muted">{empty}</p> : (
        <List aria-label={title} hasDividers>
          {documents.map((doc) => {
            const href = `/admin/content?doc=${encodeURIComponent(doc.documentId)}`;
            return (
              <ListItem key={doc.documentId} href={href} label={doc.title || t('无标题')} onClick={open(href)}
                startContent={<Icon icon={FileText} color="secondary" />}
                endContent={doc.state === 'draft' ? <span className="text-xs">{t('草稿')}</span>
                  : pending.has(doc.documentId) ? <span className="text-xs">{t('有未发布的修改')}</span>
                    : doc.lastPublishedAt && <Timestamp value={doc.lastPublishedAt} format="relative" />} />
            );
          })}
        </List>
      )}
      {footer}
    </section>
  );
}
