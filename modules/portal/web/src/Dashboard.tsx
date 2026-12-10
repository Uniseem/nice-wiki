import { Button } from '@astryxdesign/core/Button';
import { Card } from '@astryxdesign/core/Card';
import { Center } from '@astryxdesign/core/Center';
import { Grid } from '@astryxdesign/core/Grid';
import { Icon } from '@astryxdesign/core/Icon';
import { HStack, VStack } from '@astryxdesign/core/Layout';
import { List, ListItem } from '@astryxdesign/core/List';
import { Heading, Text } from '@astryxdesign/core/Text';
import { Timestamp } from '@astryxdesign/core/Timestamp';
import { FileText, Globe, Plus } from '@gravity-ui/icons';
import { api, ErrorBlock, fmtNumber, LoadingBlock, navigate, PageHeader, useHasGrant, useLoad, t } from '@ui';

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

  const write = () => navigate('/admin/content');
  const action = canEdit && <Button label={t('写文档')} size="lg" variant="primary" icon={<Icon icon={Plus} />} onClick={write} />;
  return (
    <>
      <PageHeader title={t('仪表盘')} actions={action} />
      <VStack gap={8}>
        <Grid columns={{ minWidth: 240, max: 2 }} gap={5}>
          {canRead && <Metric label={t('文档')} icon={FileText}
            value={documents.data && published.length + drafts.length} error={documents.error} reload={documents.reload}
            detail={documents.data && t('{0} 篇已发布 · {1} 篇草稿', published.length, drafts.length)} />}
          <Metric label={t('启用的语言')} icon={Globe} value={languages.data} error={languages.error} reload={languages.reload} />
        </Grid>
        {recent.length > 0 && (
          <VStack as="section" gap={4}>
            <Heading level={2}>{t('最近发布')}</Heading>
            <Card padding={0}>
              <List density="spacious" hasDividers>
                {recent.map((doc) => {
                  const href = `/admin/content?doc=${doc.documentId}`;
                  return (
                    <ListItem key={doc.documentId} href={href} label={doc.title}
                      startContent={<Icon icon={FileText} color="secondary" />}
                      endContent={<HStack gap={3} align="center">
                        {doc.lastPublishedAt && <Timestamp value={doc.lastPublishedAt} format="relative" />}
                        <Icon icon="chevronRight" size="sm" color="secondary" className="rtl:-scale-x-100" />
                      </HStack>}
                      onClick={(event) => {
                        if (event.metaKey || event.ctrlKey || event.shiftKey || event.button !== 0) return;
                        event.preventDefault();
                        navigate(href);
                      }}
                    />
                  );
                })}
              </List>
            </Card>
          </VStack>
        )}
      </VStack>
    </>
  );
}

function Metric({ label, icon, value, detail, error, reload }: {
  label: string; icon: typeof Globe; value?: number; detail?: string; error?: unknown; reload: () => void;
}) {
  return <Card padding={6}>
    <VStack gap={4}>
      <HStack gap={3} align="center">
        <Center className="size-10 rounded-xl bg-[var(--color-accent-muted)]"><Icon icon={icon} color="accent" /></Center>
        <Text weight="semibold">{label}</Text>
      </HStack>
      {error != null ? <ErrorBlock error={error} onRetry={reload} /> : value === undefined ? <LoadingBlock lines={2} /> :
        <VStack gap={1}>
          <Text type="display-2" weight="semibold">{fmtNumber(value)}</Text>
          {detail && <Text color="secondary">{detail}</Text>}
        </VStack>}
    </VStack>
  </Card>;
}
