import { Globe, Plus } from '@gravity-ui/icons';
import { Button } from '@astryxdesign/core/Button';
import { Card } from '@astryxdesign/core/Card';
import { Dialog, DialogHeader } from '@astryxdesign/core/Dialog';
import { HStack, VStack } from '@astryxdesign/core/Layout';
import { Selector } from '@astryxdesign/core/Selector';
import { Switch } from '@astryxdesign/core/Switch';
import { Heading, Text } from '@astryxdesign/core/Text';
import { Chip, Table } from '@heroui/react';
import {
  adminLanguage, api, EmptyBlock, ErrorBlock, LoadingBlock, newKey, Notice, Panel, MiniStat, SelectInput, siteLanguages,
  useAction, useHasGrant, useLoad, t,
} from '@ui';
import { useEffect, useMemo, useState } from 'react';

type Language = { tag: string; version: number; enabled: boolean; isDefault: boolean; automaticTranslation: boolean; direction: 'ltr' | 'rtl'; reflectionEnabled: boolean; batchOutputTokens: number; translationMemoryMinimumCharacters: number };
type DocState = 'translated' | 'translating' | 'retrying' | 'waiting';
type Progress = { documents: { documentId: string; language: string; state: DocState; previous: boolean }[]; modelReady: boolean };
type NavNode = { documentId: string; title?: string; publication: unknown };

const names = new Intl.DisplayNames([adminLanguage()], { type: 'language' });
const nameOf = (tag: string) => { try { return names.of(tag) ?? tag; } catch { return tag; } };
export default function LanguagesPage() {
  const canLanguages = useHasGrant('localization.languages');
  const canTranslate = useHasGrant('localization.manage');
  const languages = useLoad((signal) => api<{ languages: Language[] }>('/v1/languages?includeDisabled=true', { signal }).then((result) => result.languages), []);
  const [adding, setAdding] = useState(false);
  const { busy, run } = useAction();

  const setEnabled = (language: Language, enabled: boolean) => run(async () => {
    const idempotencyKey = newKey();
    await api(`/v1/languages/${encodeURIComponent(language.tag)}/enabled`, { method: 'POST', idempotencyKey, body: { tag: language.tag, enabled, expectedVersion: language.version, idempotencyKey } });
    languages.reload();
  }, enabled ? t('{0}已启用', nameOf(language.tag)) : t('{0}已停用', nameOf(language.tag)));

  if (languages.error && !languages.data) return <ErrorBlock error={languages.error} onRetry={languages.reload} />;
  const list = languages.data ?? [];
  const base = list.find((language) => language.isDefault);
  return (
    <VStack gap={5}>
      <HStack as="header" align="center" hAlign="between" gap={3} wrap="wrap">
        <Heading level={1}>{t('多语言')}</Heading>
        {canLanguages && <Button label={t('添加语言')} variant="primary" icon={<Plus />} onClick={() => setAdding(true)} />}
      </HStack>
      {!languages.data ? <LoadingBlock lines={4} /> : (
        <Card padding={0}>
          <ul className="divide-y divide-separator">
            {[...list].sort((a, b) => Number(b.isDefault) - Number(a.isDefault)).map((language) => (
              <HStack as="li" key={language.tag} padding={4} gap={3} align="center">
                <Globe className="size-4 shrink-0 text-muted" />
                <VStack gap={0.5} className="min-w-0 flex-1">
                  <Text weight="semibold" maxLines={1}>{nameOf(language.tag)}</Text>
                  <Text color="secondary" size="sm" className="font-mono">{language.tag}</Text>
                </VStack>
                {language.isDefault
                  ? <Chip color="accent" size="sm" variant="soft">{t('基准语言')}</Chip>
                  : <Switch size="sm" isDisabled={busy || !canLanguages} value={language.enabled}
                      label={t('对访客启用')} onChange={(value) => void setEnabled(language, value)} />}
              </HStack>
            ))}
          </ul>
        </Card>
      )}
      {canTranslate && base && <Translations base={base.tag} languages={list.filter((language) => language.enabled && !language.isDefault)} />}
      {adding && <AddLanguage existing={list.map((language) => language.tag)} onClose={() => setAdding(false)} onAdded={() => { setAdding(false); languages.reload(); }} />}
    </VStack>
  );
}

function Translations({ base, languages }: { base: string; languages: Language[] }) {
  const [target, setTarget] = useState(languages[0]?.tag ?? '');
  useEffect(() => { if (!languages.some((language) => language.tag === target)) setTarget(languages[0]?.tag ?? ''); }, [languages, target]);
  const nodes = useLoad(async (signal) => {
    const response = await fetch(`/${base}/navigation`, { signal });
    return response.ok ? (await response.json()) as NavNode[] : [];
  }, [base]);
  const progress = useLoad((signal) => api<Progress>('/v1/translations/progress', { signal }), []);
  const titles = useMemo(() => new Map((nodes.data ?? []).map((node) => [node.documentId, node.title ?? node.documentId])), [nodes.data]);
  const rows = (progress.data?.documents ?? []).filter((item) => item.language === target);
  const pending = rows.filter((item) => item.state !== 'translated').length;

  useEffect(() => {
    if (!pending) return;
    const timer = setInterval(progress.reload, 8000);
    return () => clearInterval(timer);
  }, [pending, progress.reload]);

  if (!languages.length) {
    return <Panel title={t('文档译文')}><EmptyBlock icon={<Globe />} title={t('还没有启用的其他语言')} description={t('先在上面启用一个非基准语言，才能翻译文档。')} /></Panel>;
  }
  const count = (state: DocState) => rows.filter((item) => item.state === state).length;
  const labels: Record<DocState, [string, 'success' | 'accent' | 'warning' | 'default']> = {
    translated: [t('已翻译'), 'success'], translating: [t('翻译中'), 'accent'], retrying: [t('稍后自动重试'), 'warning'], waiting: [t('等待翻译'), 'default'],
  };
  return (
    <Panel
      title={t('文档译文')}
      actions={<SelectInput aria-label={t('目标语言')} className="w-48" options={languages.map((language) => ({ value: language.tag, label: t('{0}（{1}）', nameOf(language.tag), language.tag) }))} value={target} onChange={setTarget} variant="primary" />}
    >
      {progress.error ? <ErrorBlock error={progress.error} onRetry={progress.reload} /> : !progress.data ? <LoadingBlock lines={3} /> : (
        <>
          {!progress.data.modelReady && <Notice status="warning" title={t('还没有可用的翻译模型')}>{t('到“模型接入”填入 OpenRouter 密钥一键配置后，会自动开始翻译。')}</Notice>}
          <div className="grid gap-3 sm:grid-cols-3">
            <MiniStat label={t('已翻译')} value={count('translated')} tone="success" />
            <MiniStat label={t('翻译中')} value={count('translating')} tone="accent" />
            <MiniStat label={t('等待或重试')} value={count('waiting') + count('retrying')} tone="warning" />
          </div>
          <Table variant="secondary">
            <Table.ScrollContainer>
              <Table.Content aria-label={t('已发布文档')} className="min-w-[480px]">
                <Table.Header>
                  <Table.Column isRowHeader>{t('已发布文档')}</Table.Column>
                  <Table.Column className="w-48 text-end">{t('状态')}</Table.Column>
                </Table.Header>
                <Table.Body renderEmptyState={() => <p className="py-6 text-center text-sm text-muted">{t('还没有已发布文档。')}</p>}>
                  {rows.map((item) => (
                    <Table.Row key={item.documentId} id={item.documentId}>
                      <Table.Cell>{titles.get(item.documentId) ?? item.documentId}</Table.Cell>
                      <Table.Cell className="text-end">
                        <span className="inline-flex flex-wrap justify-end gap-1">
                          <Chip color={labels[item.state][1]} size="sm" variant="soft">{labels[item.state][0]}</Chip>
                          {item.previous && <Chip size="sm" variant="soft">{t('暂时显示旧译文')}</Chip>}
                        </span>
                      </Table.Cell>
                    </Table.Row>
                  ))}
                </Table.Body>
              </Table.Content>
            </Table.ScrollContainer>
          </Table>
        </>
      )}
    </Panel>
  );
}

// 添加语言只能从预设的站点语言里选（服务端同样只接受这些）。
function AddLanguage({ existing, onClose, onAdded }: { existing: string[]; onClose: () => void; onAdded: () => void }) {
  const available = siteLanguages.filter((language) => !existing.includes(language.tag))
    .sort((a, b) => nameOf(a.tag).localeCompare(nameOf(b.tag), adminLanguage()));
  const [tag, setTag] = useState('');
  const selected = available.find((language) => language.tag === tag);
  const { busy, run } = useAction();
  const add = async () => {
    if (!selected) return;
    const done = await run(async () => {
      const idempotencyKey = newKey();
      await api(`/v1/languages/${encodeURIComponent(tag)}`, {
        method: 'PUT', idempotencyKey, body: {
          expectedVersion: 0, idempotencyKey, language: {
            tag, version: 1, enabled: true, isDefault: false, automaticTranslation: true, direction: selected.direction,
            reflectionEnabled: false, batchOutputTokens: 1000, translationMemoryMinimumCharacters: 20,
          },
        },
      });
      return true;
    }, t('语言已添加并启用'));
    if (done) onAdded();
  };
  return (
    <Dialog isOpen onOpenChange={(open) => { if (!open && !busy) onClose(); }} purpose="form" padding={5}>
      <VStack gap={4}>
        <DialogHeader title={t('添加语言')} className="p-0" hasDivider={false} onOpenChange={(open) => { if (!open && !busy) onClose(); }} />
        <form onSubmit={(event) => { event.preventDefault(); if (selected && !busy) void add(); }}>
          <VStack gap={4}>
            {available.length ? (
              <Selector label={t('目标语言')} value={tag || undefined} placeholder={t('请选择')} isDisabled={busy}
                options={available.map((language) => ({
                  value: language.tag,
                  label: nameOf(language.tag) === language.native ? language.native : `${nameOf(language.tag)} · ${language.native}`,
                  description: language.tag,
                }))}
                description={t('添加后立即启用，并安排已发布文档的翻译。')}
                onChange={setTag} />
            ) : <Text color="secondary">{t('预设的语言都已添加。')}</Text>}
            <HStack hAlign="end" gap={2}>
              <Button label={t('取消')} isDisabled={busy} onClick={onClose} />
              <Button label={t('添加')} variant="primary" isDisabled={!selected} isLoading={busy} type="submit" />
            </HStack>
          </VStack>
        </form>
      </VStack>
    </Dialog>
  );
}
