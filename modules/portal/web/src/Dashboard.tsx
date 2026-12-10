import { Button } from '@astryxdesign/core/Button';
import { Icon } from '@astryxdesign/core/Icon';
import { HStack, VStack } from '@astryxdesign/core/Layout';
import { List, ListItem } from '@astryxdesign/core/List';
import { Heading, Text } from '@astryxdesign/core/Text';
import { Timestamp } from '@astryxdesign/core/Timestamp';
import { FileText, Plus } from '@gravity-ui/icons';
import { api, EmptyBlock, ErrorBlock, LoadingBlock, navigate, PageHeader, useHasGrant, useLoad, t } from '@ui';

type Doc = { documentId: string; title: string; state: string; lastPublishedAt?: string | null };

export default function Dashboard() {
  const canRead = useHasGrant('content.read');
  const canEdit = useHasGrant('content.edit');
  const documents = useLoad((signal) => canRead
    ? api<{ documents: Doc[] }>('/v1/tree', { signal }).then(({ documents }) => documents)
    : Promise.resolve([]), [canRead]);
  const published = (documents.data ?? []).filter((doc) => doc.state === 'published');
  const drafts = (documents.data ?? []).filter((doc) => doc.state === 'draft');
  const recent = published.filter((doc) => doc.lastPublishedAt)
    .sort((a, b) => (b.lastPublishedAt ?? '').localeCompare(a.lastPublishedAt ?? '')).slice(0, 6);

  return (
    <>
      <PageHeader title={t('仪表盘')} actions={canEdit && (
        <Button label={t('新建文档')} variant="primary" icon={<Icon icon={Plus} />} onClick={() => navigate('/admin/content?new=1')} />
      )} />
      {canRead && (
        <VStack gap={6} className="max-w-3xl">
          {documents.error ? <ErrorBlock error={documents.error} onRetry={documents.reload} /> : !documents.data ? <LoadingBlock /> : (
            <>
              <HStack align="center" hAlign="between" wrap="wrap" gap={2}>
                <Text color="secondary">{t('{0} 篇已发布 · {1} 篇草稿', published.length, drafts.length)}</Text>
                <Button label={t('查看所有文档')} size="sm" variant="secondary" onClick={() => navigate('/admin/content')} />
              </HStack>
              {drafts.length > 0 && <DocumentList title={t('继续编辑')} documents={drafts.slice(0, 6)} />}
              {recent.length > 0 && <DocumentList title={t('最近发布')} documents={recent} />}
              {!published.length && !drafts.length && <EmptyBlock icon={<Icon icon={FileText} />} title={t('还没有文档')} />}
            </>
          )}
        </VStack>
      )}
    </>
  );
}

function DocumentList({ title, documents }: { title: string; documents: Doc[] }) {
  return (
    <VStack as="section" gap={2}>
      <Heading level={3} accessibilityLevel={2}>{title}</Heading>
      <List aria-label={title} hasDividers>
        {documents.map((doc) => {
          const href = `/admin/content?doc=${encodeURIComponent(doc.documentId)}`;
          return (
            <ListItem key={doc.documentId} href={href} label={doc.title || t('无标题')}
              startContent={<Icon icon={FileText} color="secondary" />}
              endContent={<HStack gap={3} align="center">
                {doc.lastPublishedAt && <Timestamp value={doc.lastPublishedAt} format="relative" />}
                <Icon icon="chevronRight" size="sm" color="secondary" className="rtl:-scale-x-100" />
              </HStack>}
              onClick={(event) => {
                if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) return;
                event.preventDefault();
                navigate(href);
              }}
            />
          );
        })}
      </List>
    </VStack>
  );
}
