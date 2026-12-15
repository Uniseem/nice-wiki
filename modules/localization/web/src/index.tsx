import { Button, Dialog, DialogHeader, HStack, Icon, List, ListItem, Selector, Switch, Table, type TableColumn, Text, Token, VStack } from '@ui/kit';
import { Globe, Plus } from '@gravity-ui/icons';
import {
  adminLanguage, api, EmptyBlock, ErrorBlock, LoadingBlock, newKey, navigate, Notice, PageHeader, PageTabs, Panel, MiniStat, SelectInput, siteLanguages, useModelReadiness,
  useAction, useHasGrant, useLoad, usePageTab, t,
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
  const [tab, setTab] = usePageTab('languages', canTranslate ? ['languages', 'progress'] : ['languages']);
  const { busy, run } = useAction();

  const setEnabled = (language: Language, enabled: boolean) => run(async () => {
    const idempotencyKey = newKey();
    const { language: saved } = await api<{ language: Language }>(`/v1/languages/${encodeURIComponent(language.tag)}/enabled`, {
      method: 'POST', idempotencyKey, body: { tag: language.tag, enabled, expectedVersion: language.version, idempotencyKey },
    });
    languages.setData(list.map((item) => item.tag === saved.tag ? saved : item));
  }, enabled ? t('{0}已启用', nameOf(language.tag)) : t('{0}已停用', nameOf(language.tag)));

  if (languages.error && !languages.data) return <ErrorBlock error={languages.error} onRetry={languages.reload} />;
  const list = languages.data ?? [];
  const base = list.find((language) => language.isDefault);
  const add = <Button label={t('添加语言')} variant="primary" icon={<Icon icon={Plus} />}
    isDisabled={!languages.data || list.length >= siteLanguages.length} onClick={() => setAdding(true)} />;
  const languageList = (
    <List aria-label={t('站点语言')} hasDividers>
      {[...list].sort((a, b) => Number(b.isDefault) - Number(a.isDefault) || Number(b.enabled) - Number(a.enabled)).map((language) => (
        <ListItem key={language.tag} label={nameOf(language.tag)} description={language.tag}
          startContent={<Icon icon={Globe} color="secondary" />}
          endContent={language.isDefault ? <Token color="blue" label={t('基准语言')} />
            : <Switch size="sm" isDisabled={busy || languages.loading || !canLanguages} value={language.enabled}
                label={t('{0}对访客启用', nameOf(language.tag))} onChange={(value) => void setEnabled(language, value)} />} />
      ))}
    </List>
  );
  return (
    <VStack gap={6}>
      <PageHeader title={t('多语言')} actions={canLanguages && tab === 'languages' && add} />
      {!languages.data ? <LoadingBlock lines={4} /> : canTranslate && base ? (
        <PageTabs label={t('多语言')} value={tab} onChange={setTab} tabs={[
          { id: 'languages', label: t('站点语言'), content: languageList },
          { id: 'progress', label: t('翻译进度'), content: <Translations base={base.tag} onLanguages={() => setTab('languages')}
              languages={list.filter((language) => language.enabled && !language.isDefault)} /> },
        ]} />
      ) : languageList}
      {adding && <AddLanguage existing={list.map((language) => language.tag)} onClose={() => setAdding(false)} onAdded={() => { setAdding(false); languages.reload(); }} />}
    </VStack>
  );
}

function Translations({ base, languages, onLanguages }: { base: string; languages: Language[]; onLanguages: () => void }) {
  const canModels = useHasGrant('model.manage');
  const canJobs = useHasGrant('job.manage');
  const canContent = useHasGrant('content.read');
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
    return <EmptyBlock icon={<Icon icon={Globe} />} title={t('还没有启用的其他语言')}
      action={<Button label={t('站点语言')} variant="secondary" onClick={onLanguages} />} />;
  }
  const count = (state: DocState) => rows.filter((item) => item.state === state).length;
  const labels: Record<DocState, [string, 'green' | 'blue' | 'orange' | 'default']> = {
    translated: [t('已翻译'), 'green'], translating: [t('翻译中'), 'blue'], retrying: [t('待处理'), 'orange'], waiting: [t('等待翻译'), 'default'],
  };
  const retryingCount = count('retrying');
  const columns: TableColumn<(typeof rows)[number]>[] = [
    { key: 'documentId', header: t('已发布文档'), renderCell: (row) => {
      const title = titles.get(row.documentId) ?? row.documentId;
      if (!canContent) return title;
      const href = `/admin/content?doc=${encodeURIComponent(row.documentId)}`;
      return <a href={href} className="text-foreground hover:text-accent hover:underline" onClick={(event) => {
        if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) return;
        event.preventDefault();
        navigate(href);
      }}>{title}</a>;
    } },
    { key: 'state', header: t('状态'), align: 'end', renderCell: (row) => (
      <HStack hAlign="end" wrap="wrap" gap={1}>
        <Token label={labels[row.state][0]} color={labels[row.state][1]} />
        {row.previous && <Token label={t('暂时显示旧译文')} />}
      </HStack>
    ) },
  ];
  return (
    <Panel
      title={t('文档译文')}
      actions={<SelectInput aria-label={t('目标语言')} className="w-48" options={languages.map((language) => ({ value: language.tag, label: t('{0}（{1}）', nameOf(language.tag), language.tag) }))} value={target} onChange={setTarget} variant="primary" />}
    >
      {progress.error ? <ErrorBlock error={progress.error} onRetry={progress.reload} /> : !progress.data ? <LoadingBlock lines={3} /> : (
        <>
          {!progress.data.modelReady && <Notice status="warning" title={t('还没有可用的翻译模型')}>
            {canModels && <Button label={t('模型接入')} variant="secondary" size="sm" onClick={() => navigate('/admin/models')} />}
          </Notice>}
          {progress.data.modelReady && retryingCount > 0 && canJobs && (
            <Notice status="warning" title={t('{0} 篇文档的翻译等待重试或进入死信', retryingCount)}>
              <Button label={t('查看任务队列')} variant="secondary" size="sm" onClick={() => navigate('/admin/jobs')} />
            </Notice>
          )}
          <div className="grid gap-3 sm:grid-cols-3">
            <MiniStat label={t('已翻译')} value={count('translated')} tone="success" />
            <MiniStat label={t('翻译中')} value={count('translating')} tone="accent" />
            <MiniStat label={t('待处理')} value={count('waiting') + count('retrying')} tone="warning" />
          </div>
          <Table aria-label={t('已发布文档')} data={rows} columns={columns} idKey="documentId" hasHover
            emptyState={<Text color="secondary">{t('还没有已发布文档。')}</Text>} />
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
  const noModel = useModelReadiness() === 'missing';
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
                description={noModel ? t('添加后立即启用；还没有接入模型，文档暂时不会翻译，访客在这种语言下先看到原文。') : t('添加后立即启用，并安排已发布文档的翻译。')}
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
