import { CheckmarkCircleFilled as CircleCheckFill, DocumentTextRegular as FileText, AddRegular as Plus } from '@fluentui/react-icons';
import { api, EmptyBlock, ErrorBlock, LoadingBlock, navigate, Notice, PageHeader, useHasGrant, useLoad, useModelReadiness, t } from '@ui';
import { Button, Heading, Icon, List, ListItem, Text, Timestamp, VStack } from '@ui/kit';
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
  const canModels = useHasGrant('model.manage');
  const models = useModelReadiness();
  const tree = useLoad((signal) => canRead ? api<Tree>('/v1/tree', { signal }) : Promise.resolve(null), [canRead]);
  const qa = useLoad((signal) => canQa ? api<{ policy: { enabled: boolean } }>('/v1/admin/policy', { signal }).then((result) => result.policy.enabled) : Promise.resolve(null), [canQa]);
  // 换了域名或接上反向代理后，站点设置里的公开地址常常还是本机测试时的地址：站点地图、分享卡片和 MCP 链接都会指错。
  const canSite = useHasGrant('site.manage');
  const site = useLoad((signal) => canSite ? api<{ config: { publicBaseURL: string } }>('/v1/config', { signal }).then((result) => result.config.publicBaseURL) : Promise.resolve(null), [canSite]);
  const staleAddress = (() => { try { return site.data ? new URL(site.data).origin !== location.origin : false; } catch { return true; } })();

  const documents = tree.data?.documents ?? [];
  const pending = new Set(tree.data?.pendingUpdateDocumentIds ?? []);
  const published = documents.filter((doc) => doc.state === 'published');
  const drafts = documents.filter((doc) => doc.state === 'draft');
  const unpublished = [...drafts, ...published.filter((doc) => pending.has(doc.documentId))].slice(0, 6);
  const recent = published.filter((doc) => doc.lastPublishedAt)
    .sort((a, b) => (b.lastPublishedAt ?? '').localeCompare(a.lastPublishedAt ?? '')).slice(0, 6);

  const steps: { done: boolean; title: string; description: string; action?: ReactNode }[] = [];
  if (canModels && models !== 'unknown') steps.push({
    done: models === 'ready', title: t('接入模型'),
    description: t('翻译、AI 问答、发布时生成页面路径和搜索摘要都要用到模型。'),
    action: <Button label={t('去接入')} size="sm" onClick={() => navigate('/admin/models')} />,
  });
  // 开了问答但还没有模型时，访客其实看不到问答入口：这一步不算完成，提示先接模型。
  if (canQa && qa.data !== undefined && qa.data !== null) steps.push({
    done: qa.data && models !== 'missing', title: t('开启 AI 问答'),
    description: qa.data ? t('已开启，接入模型后访客才看得到。') : t('开启后，访客可以在文档页向 AI 提问，回答附带出处。'),
    action: !qa.data && <Button label={t('去设置')} size="sm" onClick={() => navigate('/admin/qa?tab=policy')} />,
  });
  if (canRead && tree.data) steps.push({
    done: published.length > 0, title: t('发布第一篇文档'),
    description: t('写好后点“发布”，访客就能在站点上看到。'),
    action: canEdit && <Button label={t('新建文档')} size="sm" onClick={() => navigate('/admin/content?new=1')} />,
  });
  const remaining = steps.filter((step) => !step.done).length;

  return (
    <>
      <PageHeader title={t('仪表盘')} actions={canEdit && (
        <Button label={t('新建文档')} variant="primary" icon={<Icon icon={Plus} />} onClick={() => navigate('/admin/content?new=1')} />
      )} />
      {staleAddress && (
        <Notice status="warning" title={t('站点的公开地址还是 {0}', site.data ?? '')}>
          <VStack gap={2} hAlign="start">
            <Text color="secondary">{t('和现在访问后台的 {0} 不一致，站点地图、分享卡片和 MCP 里的链接会指错。', location.origin)}</Text>
            <Button label={t('去站点设置修改')} size="sm" onClick={() => navigate('/admin/site')} />
          </VStack>
        </Notice>
      )}
      {remaining > 0 && (
        <section aria-labelledby="nw-setup" className="nw-card border border-border bg-surface">
          <header className="flex items-baseline justify-between gap-3 border-b border-separator px-5 py-3.5">
            <Heading id="nw-setup" level={3} accessibilityLevel={2}>{t('站点准备')}</Heading>
            <span className="text-xs text-muted tabular-nums">{t('还差 {0} 步', remaining)}</span>
          </header>
          <ol className="divide-y divide-separator">
            {steps.map((step) => (
              <li key={step.title} className="flex items-center gap-3 px-5 py-3">
                {step.done ? <CircleCheckFill aria-hidden className="size-4 shrink-0 text-success" />
                  : <span aria-hidden className="size-4 shrink-0 rounded-full border-[1.5px] border-foreground/30" />}
                <span className="flex min-w-0 flex-1 flex-col">
                  <span className={step.done ? 'text-sm text-muted line-through decoration-muted/40' : 'text-sm font-medium'}>{step.title}<span className="sr-only">{step.done ? t('（已完成）') : t('（未完成）')}</span></span>
                  {!step.done && <span className="text-xs text-muted">{step.description}</span>}
                </span>
                {!step.done && step.action}
              </li>
            ))}
          </ol>
        </section>
      )}
      {canRead && (
        tree.error ? <ErrorBlock error={tree.error} onRetry={tree.reload} /> : !tree.data ? <LoadingBlock /> : !documents.length ? remaining > 0 ? null : (
          <EmptyBlock icon={<Icon icon={FileText} />} title={t('还没有文档')} description={t('新建一篇文档，写完点“发布”即可上线。')}
            action={canEdit && <Button label={t('新建文档')} variant="primary" icon={<Icon icon={Plus} />} onClick={() => navigate('/admin/content?new=1')} />} />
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
