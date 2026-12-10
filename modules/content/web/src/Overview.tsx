import { Button } from '@astryxdesign/core/Button';
import { Center } from '@astryxdesign/core/Center';
import { Grid } from '@astryxdesign/core/Grid';
import { Icon } from '@astryxdesign/core/Icon';
import { HStack, VStack } from '@astryxdesign/core/Layout';
import { List, ListItem } from '@astryxdesign/core/List';
import { Heading, Text } from '@astryxdesign/core/Text';
import { Timestamp } from '@astryxdesign/core/Timestamp';
import { FileText, Plus } from '@gravity-ui/icons';
import { CenteredSpinner, EmptyBlock, InHeader, PageHeader, useHasGrant, t } from '@ui';
import type { ReactNode } from 'react';
import { ancestors, flatten, liveDocs, type Meta } from './types';

export function Overview({ docs, leading, onCreate, onSelect }: { docs: Meta[] | null; leading: ReactNode; onCreate: () => void; onSelect: (id: string) => void }) {
  const canEdit = useHasGrant('content.edit');
  const live = docs ? liveDocs(docs) : [];
  const published = live.filter((doc) => doc.state === 'published');
  const recent = [...published].sort((a, b) => (b.lastPublishedAt ?? '').localeCompare(a.lastPublishedAt ?? '')).slice(0, 8);
  const drafts = docs ? flatten(docs).map((row) => row.doc).filter((doc) => doc.state === 'draft').slice(0, 8) : [];
  const create = canEdit && <Button label={t('新建文档')} icon={<Icon icon={Plus} />} variant="primary" onClick={onCreate} />;

  return (
    <VStack className="min-h-0 flex-1">
      <InHeader className="flex h-12 shrink-0 items-center gap-2 border-b border-separator px-3">
        {leading}
        <Text weight="semibold">{t('文档')}</Text>
      </InHeader>
      <VStack className="min-h-0 flex-1 overflow-y-auto">
        {!docs ? <CenteredSpinner /> : !live.length ? (
          <Center className="min-h-72 px-5">
            <EmptyBlock icon={<Icon icon={FileText} />} title={t('还没有文档')} action={create} />
          </Center>
        ) : (
          <VStack className="mx-auto w-full max-w-5xl px-5 py-8 sm:px-8" gap={6}>
            <PageHeader title={t('文档')} actions={create} />
            <Grid columns={{ minWidth: 300, max: 2 }} gap={6}>
              <DocList docs={docs} empty={t('没有未发布的草稿。')} items={drafts} title={t('尚未发布的草稿')} onSelect={onSelect} />
              <DocList docs={docs} empty={t('还没有发布过文档。')} items={recent} title={t('最近发布')} onSelect={onSelect} />
            </Grid>
          </VStack>
        )}
      </VStack>
    </VStack>
  );
}

function DocList({ title, items, docs, empty, onSelect }: {
  title: string; items: Meta[]; docs: Meta[]; empty: string; onSelect: (id: string) => void;
}) {
  return (
    <VStack as="section" gap={2} className="min-w-0">
      <Heading level={3} accessibilityLevel={2}>{title}</Heading>
      {!items.length ? <Text color="secondary">{empty}</Text> : (
        <List aria-label={title} hasDividers>
          {items.map((doc) => (
            <ListItem key={doc.documentId} label={doc.title || t('无标题')}
              description={ancestors(docs, doc.documentId).map((ancestor) => ancestor.title).join(' / ') || undefined}
              startContent={<Icon icon={FileText} color="secondary" />}
              endContent={<HStack gap={2} align="center">
                {doc.lastPublishedAt && <Timestamp value={doc.lastPublishedAt} format="relative" />}
                <Icon icon="chevronRight" size="sm" color="secondary" className="rtl:-scale-x-100" />
              </HStack>}
              onClick={() => onSelect(doc.documentId)}
            />
          ))}
        </List>
      )}
    </VStack>
  );
}
