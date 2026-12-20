import { Button, Dialog, DialogHeader, HStack, Icon, List, ListItem, Selector, Switch, Table, type TableColumn, Text, Token, VStack } from '@ui/kit';
import { ArrowSyncRegular as ArrowsRotateRight, GlobeRegular as Globe, EditRegular as Pencil, AddRegular as Plus, DeleteRegular as TrashBin } from '@fluentui/react-icons';
import {
  adminLanguage, api, confirmAction, EmptyBlock, ErrorBlock, LoadingBlock, newKey, navigate, Notice, PageDialog, PageHeader, PageTabs, Panel, MiniStat, SelectInput, siteLanguages, TextInput, useModelReadiness,
  useAction, useHasGrant, useLoad, usePageTab, t,
} from '@ui';
import { useEffect, useMemo, useState } from 'react';
import type { components } from './gen/api.gen';

type Language = { tag: string; version: number; enabled: boolean; isDefault: boolean; automaticTranslation: boolean; direction: 'ltr' | 'rtl'; reflectionEnabled: boolean; batchOutputTokens: number; translationMemoryMinimumCharacters: number };
type DocState = 'translated' | 'translating' | 'retrying' | 'waiting';
type Progress = { documents: { documentId: string; language: string; state: DocState; previous: boolean }[]; modelReady: boolean };
type PublishedRef = components['schemas']['PublishedRevisionRef'];
type NavNode = { documentId: string; title?: string; publication?: PublishedRef };
type GlossaryTerm = components['schemas']['GlossaryTerm'];
type InterfaceString = components['schemas']['InterfaceString'];

const names = new Intl.DisplayNames([adminLanguage()], { type: 'language' });
const nameOf = (tag: string) => { try { return names.of(tag) ?? tag; } catch { return tag; } };

export default function LanguagesPage() {
  const canLanguages = useHasGrant('localization.languages');
  const canTranslate = useHasGrant('localization.manage');
  const languages = useLoad((signal) => api<{ languages: Language[] }>('/v1/languages?includeDisabled=true', { signal }).then((result) => result.languages), []);
  const [adding, setAdding] = useState(false);
  const [tab, setTab] = usePageTab('languages', canTranslate ? ['languages', 'progress', 'glossary', 'interface'] : ['languages']);
  const { busy, run } = useAction();

  const setEnabled = (language: Language, enabled: boolean) => run(async () => {
    const idempotencyKey = newKey();
    const { language: saved } = await api<{ language: Language }>(`/v1/languages/${encodeURIComponent(language.tag)}/enabled`, {
      method: 'POST', idempotencyKey, body: { tag: language.tag, enabled, expectedVersion: language.version, idempotencyKey },
    });
    languages.setData(list.map((item) => item.tag === saved.tag ? saved : item));
  }, enabled ? t('{0}已启用', nameOf(language.tag)) : t('{0}已停用', nameOf(language.tag)));

  const setAutomaticTranslation = (language: Language, automaticTranslation: boolean) => run(async () => {
    const idempotencyKey = newKey();
    const { language: saved } = await api<{ language: Language }>(`/v1/languages/${encodeURIComponent(language.tag)}`, {
      method: 'PUT', idempotencyKey,
      body: {
        expectedVersion: language.version, idempotencyKey,
        language: { ...language, version: language.version + 1, automaticTranslation },
      },
    });
    languages.setData(list.map((item) => item.tag === saved.tag ? saved : item));
  }, automaticTranslation ? t('{0}已开启自动翻译', nameOf(language.tag)) : t('{0}已关闭自动翻译', nameOf(language.tag)));

  if (languages.error && !languages.data) return <ErrorBlock error={languages.error} onRetry={languages.reload} />;
  const list = languages.data ?? [];
  const base = list.find((language) => language.isDefault);
  const targets = list.filter((language) => language.enabled && !language.isDefault);
  const add = <Button label={t('添加语言')} variant="primary" icon={<Icon icon={Plus} />}
    isDisabled={!languages.data || list.length >= siteLanguages.length} onClick={() => setAdding(true)} />;
  const languageList = (
    <List aria-label={t('站点语言')} hasDividers>
      {[...list].sort((a, b) => Number(b.isDefault) - Number(a.isDefault) || Number(b.enabled) - Number(a.enabled)).map((language) => (
        <ListItem key={language.tag} label={nameOf(language.tag)} description={language.tag}
          startContent={<Icon icon={Globe} color="secondary" />}
          endContent={language.isDefault ? <Token color="blue" label={t('基准语言')} />
            : (
              <HStack align="center" gap={4} wrap="wrap">
                <HStack align="center" gap={1.5}>
                  <Text color="secondary" type="supporting">{t('自动翻译')}</Text>
                  <Switch size="sm" isDisabled={busy || languages.loading || !canLanguages || !language.enabled} value={language.automaticTranslation}
                    label={t('{0}自动翻译', nameOf(language.tag))} onChange={(value) => void setAutomaticTranslation(language, value)} />
                </HStack>
                <HStack align="center" gap={1.5}>
                  <Text color="secondary" type="supporting">{t('启用')}</Text>
                  <Switch size="sm" isDisabled={busy || languages.loading || !canLanguages} value={language.enabled}
                    label={t('{0}对访客启用', nameOf(language.tag))} onChange={(value) => void setEnabled(language, value)} />
                </HStack>
              </HStack>
            )} />
      ))}
    </List>
  );
  return (
    <VStack gap={6}>
      <PageHeader title={t('多语言')} actions={canLanguages && tab === 'languages' && add} />
      {!languages.data ? <LoadingBlock lines={4} /> : canTranslate && base ? (
        <PageTabs label={t('多语言')} value={tab} onChange={setTab} tabs={[
          { id: 'languages', label: t('站点语言'), content: languageList },
          { id: 'progress', label: t('翻译进度'), content: <Translations base={base.tag} languages={targets} onLanguages={() => setTab('languages')} /> },
          { id: 'glossary', label: t('术语表'), content: <GlossaryTab base={base.tag} languages={targets} onLanguages={() => setTab('languages')} /> },
          { id: 'interface', label: t('界面词条'), content: <InterfaceStringsTab languages={targets} onLanguages={() => setTab('languages')} /> },
        ]} />
      ) : languageList}
      {adding && <AddLanguage existing={list.map((language) => language.tag)} onClose={() => setAdding(false)} onAdded={() => { setAdding(false); languages.reload(); }} />}
    </VStack>
  );
}

function Translations({ base, languages, onLanguages }: { base: string; languages: Language[]; onLanguages: () => void }) {
  const canModels = useHasGrant('model.manage');
  const canContent = useHasGrant('content.read');
  const [target, setTarget] = useState(languages[0]?.tag ?? '');
  useEffect(() => { if (!languages.some((language) => language.tag === target)) setTarget(languages[0]?.tag ?? ''); }, [languages, target]);
  const nodes = useLoad(async (signal) => {
    const response = await fetch(`/${base}/navigation`, { signal });
    return response.ok ? (await response.json()) as NavNode[] : [];
  }, [base]);
  const progress = useLoad((signal) => api<Progress>('/v1/translations/progress', { signal }), []);
  const { busy, run } = useAction();
  const titles = useMemo(() => new Map((nodes.data ?? []).map((node) => [node.documentId, node.title ?? node.documentId])), [nodes.data]);
  const publications = useMemo(() => new Map((nodes.data ?? []).flatMap((node) => node.publication ? [[node.documentId, node.publication] as const] : [])), [nodes.data]);
  const rows = (progress.data?.documents ?? []).filter((item) => item.language === target);
  const pending = rows.filter((item) => item.state === 'translating').length;

  useEffect(() => {
    if (!pending) return;
    const timer = setInterval(progress.reload, 5000);
    return () => clearInterval(timer);
  }, [pending, progress.reload]);

  if (!languages.length) {
    return <EmptyBlock icon={<Icon icon={Globe} />} title={t('还没有启用的其他语言')}
      action={<Button label={t('站点语言')} variant="secondary" onClick={onLanguages} />} />;
  }
  const triggerDocument = (documentId: string) => run(async () => {
    const document = publications.get(documentId);
    if (!document) return;
    const idempotencyKey = newKey();
    await api('/v1/translations', { method: 'POST', idempotencyKey, body: { document, targetLanguage: target, idempotencyKey } });
    progress.reload();
  }, t('已发起翻译'));

  const retryAll = () => run(async () => {
    const candidates = rows.filter((item) => item.state === 'retrying' || item.state === 'waiting');
    for (const row of candidates) {
      const document = publications.get(row.documentId);
      if (!document) continue;
      const idempotencyKey = newKey();
      await api('/v1/translations', { method: 'POST', idempotencyKey, body: { document, targetLanguage: target, idempotencyKey } });
    }
    progress.reload();
  }, t('已重新发起翻译'));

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
      <HStack hAlign="end" align="center" wrap="wrap" gap={2}>
        <Token label={labels[row.state][0]} color={labels[row.state][1]} />
        {row.previous && <Token label={t('暂时显示旧译文')} />}
        {progress.data?.modelReady && row.state !== 'translating' && publications.has(row.documentId) && (
          <Button
            isDisabled={busy}
            label={row.state === 'retrying' ? t('重试') : row.state === 'waiting' ? t('立即翻译') : t('重新翻译')}
            size="sm"
            variant="ghost"
            onClick={() => void triggerDocument(row.documentId)}
          />
        )}
      </HStack>
    ) },
  ];
  return (
    <Panel
      title={t('文档译文')}
      actions={(
        <HStack align="center" gap={2} wrap="wrap">
          <SelectInput aria-label={t('目标语言')} className="w-48" options={languages.map((language) => ({ value: language.tag, label: t('{0}（{1}）', nameOf(language.tag), language.tag) }))} value={target} onChange={setTarget} variant="primary" />
          <Button icon={<Icon icon={ArrowsRotateRight} />} isIconOnly isLoading={progress.loading} label={t('刷新')} size="sm" variant="secondary" onClick={progress.reload} />
        </HStack>
      )}
    >
      {progress.error ? <ErrorBlock error={progress.error} onRetry={progress.reload} /> : !progress.data ? <LoadingBlock lines={3} /> : (
        <>
          {!progress.data.modelReady && <Notice status="warning" title={t('还没有可用的翻译模型')}>
            {canModels && <Button label={t('模型接入')} variant="secondary" size="sm" onClick={() => navigate('/admin/models')} />}
          </Notice>}
          {progress.data.modelReady && retryingCount > 0 && (
            <Notice status="warning" title={t('{0} 篇文档翻译未完成，可重新发起翻译', retryingCount)}>
              <Button isDisabled={busy} label={t('全部重试')} variant="secondary" size="sm" onClick={() => void retryAll()} />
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

function GlossaryTab({ base, languages, onLanguages }: { base: string; languages: Language[]; onLanguages: () => void }) {
  const [target, setTarget] = useState(languages[0]?.tag ?? '');
  const [editing, setEditing] = useState<GlossaryTerm | 'new' | null>(null);
  useEffect(() => { if (!languages.some((language) => language.tag === target)) setTarget(languages[0]?.tag ?? ''); }, [languages, target]);
  const glossary = useLoad((signal) => target
    ? api<{ terms: GlossaryTerm[]; generation: number }>(`/v1/glossary?sourceLanguage=${encodeURIComponent(base)}&targetLanguage=${encodeURIComponent(target)}&limit=100`, { signal })
    : Promise.resolve({ terms: [] as GlossaryTerm[], generation: 0 }), [base, target]);
  const { busy, run } = useAction();

  if (!languages.length) {
    return <EmptyBlock icon={<Icon icon={Globe} />} title={t('还没有启用的其他语言')}
      action={<Button label={t('站点语言')} variant="secondary" onClick={onLanguages} />} />;
  }

  const remove = async (term: GlossaryTerm) => {
    const ok = await confirmAction({ title: t('删除术语“{0}”？', term.sourceTerm), confirmLabel: t('删除'), tone: 'danger' });
    if (!ok) return;
    await run(async () => {
      const idempotencyKey = newKey();
      await api(`/v1/glossary/${encodeURIComponent(term.termId)}?expectedVersion=${term.version}`, { method: 'DELETE', idempotencyKey });
      glossary.reload();
    }, t('术语已删除'));
  };

  const columns: TableColumn<GlossaryTerm>[] = [
    { key: 'sourceTerm', header: t('原文术语'), renderCell: (term) => <Text weight="semibold">{term.sourceTerm}</Text> },
    { key: 'targetTerm', header: t('固定译法'), renderCell: (term) => <Text>{term.targetTerm}</Text> },
    { key: 'actions', header: t('操作'), align: 'end', renderCell: (term) => (
      <HStack hAlign="end" gap={1}>
        <Button icon={<Icon icon={Pencil} />} isDisabled={busy} isIconOnly label={t('编辑')} size="sm" variant="ghost" onClick={() => setEditing(term)} />
        <Button icon={<Icon icon={TrashBin} />} isDisabled={busy} isIconOnly label={t('删除')} size="sm" variant="ghost" onClick={() => void remove(term)} />
      </HStack>
    ) },
  ];

  return (
    <Panel
      title={t('术语表')}
      description={t('指定产品名与专有词汇的固定译法，文档翻译时会自动带入。')}
      actions={(
        <HStack align="center" gap={2} wrap="wrap">
          <SelectInput aria-label={t('目标语言')} className="w-48" options={languages.map((language) => ({ value: language.tag, label: t('{0}（{1}）', nameOf(language.tag), language.tag) }))} value={target} onChange={setTarget} variant="primary" />
          <Button icon={<Icon icon={Plus} />} label={t('添加术语')} size="sm" variant="primary" onClick={() => setEditing('new')} />
        </HStack>
      )}
    >
      {glossary.error ? <ErrorBlock error={glossary.error} onRetry={glossary.reload} /> : !glossary.data ? <LoadingBlock lines={3} /> : (
        <Table aria-label={t('术语表')} columns={columns} data={glossary.data.terms} hasHover idKey="termId"
          emptyState={<Text color="secondary">{t('还没有术语。添加后，后续翻译会统一沿用这里的译法。')}</Text>} />
      )}
      {editing && (
        <GlossaryDialog
          base={base}
          target={target}
          term={editing === 'new' ? null : editing}
          onClose={() => setEditing(null)}
          onSaved={() => { setEditing(null); glossary.reload(); }}
        />
      )}
    </Panel>
  );
}

function GlossaryDialog({ base, target, term, onClose, onSaved }: { base: string; target: string; term: GlossaryTerm | null; onClose: () => void; onSaved: () => void }) {
  const [sourceTerm, setSourceTerm] = useState(term?.sourceTerm ?? '');
  const [targetTerm, setTargetTerm] = useState(term?.targetTerm ?? '');
  const { busy, run } = useAction();
  const canSave = Boolean(sourceTerm.trim() && targetTerm.trim());
  const save = async () => {
    if (!canSave || busy) return;
    const done = await run(async () => {
      const idempotencyKey = newKey();
      const termId = term?.termId ?? newKey();
      const expectedVersion = term?.version ?? 0;
      await api(`/v1/glossary/${encodeURIComponent(termId)}`, {
        method: 'PUT', idempotencyKey,
        body: {
          expectedVersion, idempotencyKey,
          term: {
            termId,
            version: expectedVersion + 1,
            sourceLanguage: base,
            targetLanguage: target,
            sourceTerm: sourceTerm.trim(),
            targetTerm: targetTerm.trim(),
            scope: 'global',
            generation: term?.generation ?? 0,
            source: 'manual',
          },
        },
      });
      return true;
    }, t('术语已保存'));
    if (done) onSaved();
  };
  return (
    <PageDialog isForm title={term ? t('编辑术语') : t('添加术语')} width="min(26rem, 94vw)" onClose={() => { if (!busy) onClose(); }}>
      <form onSubmit={(event) => { event.preventDefault(); void save(); }}>
        <VStack gap={4}>
          <TextInput autoFocus isDisabled={busy || Boolean(term)} isRequired label={t('原文术语')} maxLength={256} value={sourceTerm} onChange={setSourceTerm} />
          <TextInput isDisabled={busy} isRequired label={t('固定译法')} maxLength={256} value={targetTerm} onChange={setTargetTerm} />
          <HStack gap={2} hAlign="end">
            <Button isDisabled={busy} label={t('取消')} onClick={onClose} />
            <Button isDisabled={!canSave} isLoading={busy} label={t('保存')} type="submit" variant="primary" />
          </HStack>
        </VStack>
      </form>
    </PageDialog>
  );
}

function InterfaceStringsTab({ languages, onLanguages }: { languages: Language[]; onLanguages: () => void }) {
  const [target, setTarget] = useState(languages[0]?.tag ?? '');
  const [query, setQuery] = useState('');
  const [editing, setEditing] = useState<InterfaceString | null>(null);
  const models = useModelReadiness();
  useEffect(() => { if (!languages.some((language) => language.tag === target)) setTarget(languages[0]?.tag ?? ''); }, [languages, target]);
  const catalog = useLoad((signal) => target
    ? api<{ strings: InterfaceString[]; generation: number }>(`/v1/interface-strings/${encodeURIComponent(target)}`, { signal })
    : Promise.resolve({ strings: [] as InterfaceString[], generation: 0 }), [target]);
  const { busy, run } = useAction();

  if (!languages.length) {
    return <EmptyBlock icon={<Icon icon={Globe} />} title={t('还没有启用的其他语言')}
      action={<Button label={t('站点语言')} variant="secondary" onClick={onLanguages} />} />;
  }

  const translateMissing = () => run(async () => {
    await api(`/v1/interface-strings/${encodeURIComponent(target)}:translate`, { method: 'POST', body: { language: target } });
    setTimeout(catalog.reload, 2500);
  }, t('已触发界面词条补译'));

  const originLabels: Record<InterfaceString['origin'], [string, 'default' | 'blue' | 'green']> = {
    builtin: [t('内置'), 'default'],
    machine: [t('AI 翻译'), 'blue'],
    human: [t('人工固定'), 'green'],
  };
  const keyword = query.trim().toLowerCase();
  const items = (catalog.data?.strings ?? []).filter((item) => !keyword || `${item.key} ${item.value}`.toLowerCase().includes(keyword));
  const columns: TableColumn<InterfaceString>[] = [
    { key: 'key', header: t('中文源词条'), renderCell: (item) => <Text color="secondary">{item.key}</Text> },
    { key: 'value', header: t('当前文案'), renderCell: (item) => <Text>{item.value}</Text> },
    { key: 'origin', header: t('来源'), align: 'end', renderCell: (item) => (
      <HStack align="center" gap={2} hAlign="end">
        <Token color={originLabels[item.origin][1]} label={originLabels[item.origin][0]} />
        {!/[/\\%?#]/.test(item.key) && (
          <Button icon={<Icon icon={Pencil} />} isDisabled={busy} isIconOnly label={t('编辑')} size="sm" variant="ghost" onClick={() => setEditing(item)} />
        )}
      </HStack>
    ) },
  ];

  return (
    <Panel
      title={t('界面词条')}
      description={t('管理公开站的导航、搜索和按钮文案；人工修改后的词条不会被自动翻译覆盖。')}
      actions={(
        <HStack align="center" gap={2} wrap="wrap">
          <SelectInput aria-label={t('目标语言')} className="w-48" options={languages.map((language) => ({ value: language.tag, label: t('{0}（{1}）', nameOf(language.tag), language.tag) }))} value={target} onChange={setTarget} variant="primary" />
          <Button isDisabled={busy || models === 'missing'} label={t('AI 补译未翻译词条')} size="sm" variant="secondary" onClick={() => void translateMissing()} />
          <Button icon={<Icon icon={ArrowsRotateRight} />} isIconOnly isLoading={catalog.loading} label={t('刷新')} size="sm" variant="secondary" onClick={catalog.reload} />
        </HStack>
      )}
    >
      <TextInput aria-label={t('筛选词条')} placeholder={t('搜索源词条或译文…')} value={query} onChange={setQuery} />
      {catalog.error ? <ErrorBlock error={catalog.error} onRetry={catalog.reload} /> : !catalog.data ? <LoadingBlock lines={4} /> : (
        <Table aria-label={t('界面词条')} columns={columns} data={items} hasHover idKey="key"
          emptyState={<Text color="secondary">{t('没有匹配的界面词条。')}</Text>} />
      )}
      {editing && (
        <InterfaceStringDialog
          item={editing}
          language={target}
          onClose={() => setEditing(null)}
          onSaved={() => { setEditing(null); catalog.reload(); }}
        />
      )}
    </Panel>
  );
}

function InterfaceStringDialog({ item, language, onClose, onSaved }: { item: InterfaceString; language: string; onClose: () => void; onSaved: () => void }) {
  const [value, setValue] = useState(item.value);
  const { busy, run } = useAction();
  const canSave = Boolean(value.trim());
  const save = async () => {
    if (!canSave || busy) return;
    const done = await run(async () => {
      const idempotencyKey = newKey();
      await api(`/v1/interface-strings/${encodeURIComponent(language)}/${encodeURIComponent(item.key)}`, {
        method: 'PUT', idempotencyKey,
        body: {
          language,
          expectedVersion: item.version,
          idempotencyKey,
          string: { ...item, value: value.trim(), origin: 'human', protected: true },
        },
      });
      return true;
    }, t('词条已保存'));
    if (done) onSaved();
  };
  return (
    <PageDialog isForm title={t('编辑界面词条')} width="min(28rem, 94vw)" onClose={() => { if (!busy) onClose(); }}>
      <form onSubmit={(event) => { event.preventDefault(); void save(); }}>
        <VStack gap={4}>
          <TextInput isReadOnly label={t('中文源词条')} value={item.key} onChange={() => {}} />
          <TextInput autoFocus isDisabled={busy} isRequired label={t('当前文案')} maxLength={500} value={value} onChange={setValue} />
          <HStack gap={2} hAlign="end">
            <Button isDisabled={busy} label={t('取消')} onClick={onClose} />
            <Button isDisabled={!canSave} isLoading={busy} label={t('保存')} type="submit" variant="primary" />
          </HStack>
        </VStack>
      </form>
    </PageDialog>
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
