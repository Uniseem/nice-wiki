import { Button } from '@astryxdesign/core/Button';
import { Card } from '@astryxdesign/core/Card';
import { Grid } from '@astryxdesign/core/Grid';
import { HStack, VStack } from '@astryxdesign/core/Layout';
import { Heading, Text } from '@astryxdesign/core/Text';
import { ArrowRight, FileText, Plus } from '@gravity-ui/icons';
import { api, fmtNumber, fmtRelative, navigate, useHasGrant, useLoad, t } from '@ui';

type Doc = { documentId: string; title: string; state: string; lastPublishedAt?: string | null };

export default function Dashboard() {
  const canRead = useHasGrant('content.read');
  const canEdit = useHasGrant('content.edit');
  const documents = useLoad((signal) => canRead
    ? api<{ documents: Doc[] }>('/v1/tree', { signal }).then(({ documents }) => documents)
    : Promise.resolve([]), [canRead]);
  const languages = useLoad((signal) => api<{ languages: unknown[] }>('/v1/languages', { signal }).then(({ languages }) => languages.length), []);
  const published = (documents.data ?? []).filter((doc) => doc.state === 'published');
  const drafts = (documents.data ?? []).filter((doc) => doc.state === 'draft');
  const recent = published.filter((doc) => doc.lastPublishedAt)
    .sort((a, b) => (b.lastPublishedAt ?? '').localeCompare(a.lastPublishedAt ?? '')).slice(0, 6);

  return (
    <VStack gap={5}>
      <HStack align="center" gap={3} hAlign="between">
        <Heading level={1}>{t('仪表盘')}</Heading>
        {canEdit && <Button label={t('写文档')} variant="primary" icon={<Plus />} onClick={() => navigate('/admin/content')} />}
      </HStack>
      <Grid columns={{ minWidth: 240, max: 2 }} gap={3}>
        {canRead && documents.data && <Card>
          <VStack gap={2}>
            <Text weight="semibold" color="secondary">{t('文档')}</Text>
            <Heading level={2} type="display-3">{fmtNumber(published.length + drafts.length)}</Heading>
            <Text color="secondary">{t('{0} 篇已发布 · {1} 篇草稿', published.length, drafts.length)}</Text>
          </VStack>
        </Card>}
        {languages.data !== undefined && <Card>
          <VStack gap={2}>
            <Text weight="semibold" color="secondary">{t('启用的语言')}</Text>
            <Heading level={2} type="display-3">{fmtNumber(languages.data)}</Heading>
          </VStack>
        </Card>}
      </Grid>
      {recent.length > 0 && (
        <VStack as="section" gap={3}>
          <Heading level={3} accessibilityLevel={2}>{t('最近发布')}</Heading>
          <Card padding={0}>
            <ul className="divide-y divide-separator">
              {recent.map((doc) => {
                const href = `/admin/content?doc=${doc.documentId}`;
                return (
                  <li key={doc.documentId}>
                    <a className="block rounded-lg hover:bg-surface-secondary" href={href} onClick={(event) => {
                      if (event.metaKey || event.ctrlKey || event.shiftKey || event.button !== 0) return;
                      event.preventDefault();
                      navigate(href);
                    }}>
                      <HStack gap={3} padding={4} align="center">
                        <FileText className="size-4 shrink-0 text-muted" />
                        <Text className="min-w-0 flex-1 truncate">{doc.title}</Text>
                        <Text color="secondary" className="shrink-0">{fmtRelative(doc.lastPublishedAt)}</Text>
                        <ArrowRight className="size-4 shrink-0 text-muted rtl:-scale-x-100" />
                      </HStack>
                    </a>
                  </li>
                );
              })}
            </ul>
          </Card>
        </VStack>
      )}
    </VStack>
  );
}
