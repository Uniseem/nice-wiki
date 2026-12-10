import { Button } from '@astryxdesign/core/Button';
import { Token } from '@astryxdesign/core/Token';
import { Badge } from '@astryxdesign/core/Badge';
import { HStack, Layout, LayoutContent, LayoutPanel, VStack } from '@astryxdesign/core/Layout';
import { useMediaQuery } from '@astryxdesign/core/hooks';
import { List, ListItem } from '@astryxdesign/core/List';
import { Table, type TableColumn } from '@astryxdesign/core/Table';
import { Text } from '@astryxdesign/core/Text';
import { ArrowDown, ArrowUp, CirclePlay, Gear, Minus, PlugConnection, Plus, Xmark } from '@gravity-ui/icons';
import { Form } from '@heroui/react';
import {
  api, askText, CheckGroupInput, EmptyBlock, ErrorBlock, FormGrid, LoadingBlock, Mono, navigate, newKey, notify, NumberInput, PageDialog, PageHeader, PageTabs, Panel, SelectInput, TextInput, useAction, useLoad, usePageTab, useSearch, t,
} from '@ui';
import { useState, type ReactNode } from 'react';
import { AddModelsDialog, ConnectProviderDialog, makeModelId, protocolLabels } from './connect';
import { canProbe, ConnectionProbeDialog, ProviderDetail, ProviderSidebar, saveProvider, type Provider } from './connections';
import { OpenRouterSetupDialog, tasks } from './quick';

type Money = { currency: string; micros: number };
type Model = { modelId: string; version: number; providerId: string; providerModelVersion: string; capabilities: string[]; dimension: number; preprocessorVersion: string; maxInputTokens: number; maxOutputTokens: number; catalogOrigin: string; manualOverride: boolean; enabled: boolean };
type Profile = { profileId: string; version: number; costClass: string; tier: string; orderedModelIds: string[]; maximumCost: Money; dailyLimitCost: Money; concurrency: number };
type Assignment = { taskId: string; tier: string; version: number; overrideModelId?: string };
type Catalog = { providers: Provider[]; models: Model[]; profiles: Profile[]; taskAssignments: Assignment[] };

const tiers: Record<string, string> = { fast: t('快速'), accurate: t('准确'), vision: t('视觉'), embedding: t('向量'), rerank: t('重排') };
// 计费暂停：费用类别在界面上只当“用途”展示，不再有价格和费用上限。
const costClasses: Record<string, string> = { qa: t('访客问答'), background: t('后台任务'), 'admin-probe': t('连接测试') };
const capabilities = [
  { value: 'chat', label: t('对话'), description: t('回答、翻译、分类等文本生成') },
  { value: 'vision', label: t('视觉'), description: t('读图、描述画板和封面') },
  { value: 'embedding', label: t('向量'), description: t('知识库检索用的嵌入') },
  { value: 'rerank', label: t('重排'), description: t('检索结果重排序') },
];
// 目录里可能出现、但添加时不需要手选的能力，只用于显示。
const extraCapabilityLabels: Record<string, string> = { structured: t('结构化输出'), reasoning: t('推理'), translation: t('翻译'), file: t('文件') };
// 知识库按分词器估算分块的词元数，只认这两种。
const tokenizers = [
  { value: 'none;tiktoken-go@v0.7.0;cl100k_base', label: 'cl100k_base', description: t('多数向量模型可用的近似计数') },
  { value: 'none;tiktoken-go@v0.7.0;o200k_base', label: 'o200k_base', description: t('OpenAI 新一代模型的分词') },
];
const tierCapability: Record<string, string> = { fast: 'chat', accurate: 'chat', vision: 'vision', embedding: 'embedding', rerank: 'rerank' };
const idPattern = '[A-Za-z0-9._:-]+';

const sharedTextProfiles = [
  ['qa', 'accurate'], ['admin-probe', 'accurate'], ['background', 'accurate'], ['background', 'fast'],
] as const;
const modelGroups = [
  { label: t('翻译模型'), detail: t('提问、文档和界面翻译'), ids: ['qa.translate-question', 'localization.document', 'localization.ui', 'localization.review'] },
  { label: t('问答模型'), ids: ['qa.answer'] },
  { label: t('索引模型'), ids: ['knowledge.summary'] },
];
const inherit = '@default';

async function assignTask(catalog: Catalog, [taskId, tier]: [string, string, string], modelId?: string) {
  const current = catalog.taskAssignments.find((item) => item.taskId === taskId);
  if (current && current.overrideModelId === modelId) return;
  const idempotencyKey = newKey();
  await api(`/v1/task-assignments/${taskId}`, { method: 'PUT', idempotencyKey, body: {
    expectedVersion: current?.version ?? 0, idempotencyKey,
    assignment: { taskId, tier: current?.tier ?? tier, version: (current?.version ?? 0) + 1, ...(modelId && { overrideModelId: modelId }) },
  } });
}

function TextModelSettings({ catalog, loading, onChanged, setup }: { catalog: Catalog; loading: boolean; onChanged: () => void; setup: ReactNode }) {
  const { busy, run } = useAction();
  const options = catalog.models.filter((model) => model.enabled && model.capabilities.includes('chat') && catalog.providers.some((provider) => provider.providerId === model.providerId && provider.enabled && provider.credentialConfigured))
    .map((model) => ({
      value: model.modelId,
      label: model.providerModelVersion,
      description: catalog.providers.find((provider) => provider.providerId === model.providerId)?.displayName,
    })).sort((a, b) => (a.description ?? '').localeCompare(b.description ?? '') || a.label.localeCompare(b.label));
  if (!options.length) return setup;
  const profileSets = sharedTextProfiles.map(([costClass, tier]) => catalog.profiles.filter((profile) => profile.costClass === costClass && profile.tier === tier));
  const primaryModels = new Set(profileSets.flatMap((profiles) => profiles.length ? profiles.map((profile) => profile.orderedModelIds[0]) : [undefined]));
  const defaultModel = primaryModels.size === 1 ? [...primaryModels][0] ?? '' : '';
  const save = (action: () => Promise<void>) => run(async () => {
    try { await action(); }
    finally { onChanged(); }
  }, t('模型设置已保存'));

  const setDefault = (modelId: string) => save(async () => {
    for (const [index, [costClass, tier]] of sharedTextProfiles.entries()) {
      const matching = profileSets[index];
      for (const previous of matching.length ? matching : [undefined]) {
        if (previous?.orderedModelIds[0] === modelId) continue;
        const profileId = previous?.profileId ?? `${costClass}-${tier}`;
        const expectedVersion = previous?.version ?? 0;
        const idempotencyKey = newKey();
        await api(`/v1/admin/profiles/${encodeURIComponent(profileId)}`, { method: 'PUT', idempotencyKey, body: {
          expectedVersion, idempotencyKey, profile: {
            profileId, costClass, tier, version: expectedVersion + 1, concurrency: previous?.concurrency ?? (costClass === 'qa' ? 30 : 16),
            orderedModelIds: [modelId, ...(previous?.orderedModelIds.slice(1) ?? []).filter((id) => id !== modelId)],
            maximumCost: previous?.maximumCost ?? { currency: 'USD', micros: 0 },
            dailyLimitCost: previous?.dailyLimitCost ?? { currency: 'USD', micros: 0 },
          },
        } });
      }
    }
    for (const task of tasks) {
      if (modelGroups.some(({ ids }) => ids.includes(task[0])) && !catalog.taskAssignments.some((item) => item.taskId === task[0])) {
        await assignTask(catalog, task);
      }
    }
  });

  return <Panel title={t('站点默认模型')}>
    <FormGrid>
      <SelectInput searchable className="sm:col-span-2" label={t('默认文本模型')} description={t('翻译、问答和索引默认共用这个模型。')} isDisabled={busy || loading} options={options} value={defaultModel} onChange={(value) => void setDefault(value)} />
      {modelGroups.map(({ label, detail, ids }) => {
        const overrides = new Set(ids.map((id) => catalog.taskAssignments.find((item) => item.taskId === id)?.overrideModelId ?? inherit));
        const value = overrides.size === 1 ? [...overrides][0] : '';
        return <SelectInput searchable key={label} label={label} description={detail} isDisabled={busy || loading} value={value} options={[{ value: inherit, label: t('使用默认模型') }, ...options]}
          onChange={(next) => void save(async () => {
            for (const task of tasks.filter(([id]) => ids.includes(id))) await assignTask(catalog, task, next === inherit ? undefined : next);
          })} />;
      })}
    </FormGrid>
  </Panel>;
}

export default function ModelsPage() {
  const catalog = useLoad((signal) => api<Catalog>('/v1/admin/catalog', { signal }), []);
  const [locationTab, setLocationTab] = usePageTab('providers', ['providers', 'models', 'text', 'profiles', 'tasks']);
  const tab = locationTab === 'profiles' || locationTab === 'tasks' ? 'advanced' : locationTab === 'text' ? 'text' : 'providers';
  const search = useSearch();
  const wide = useMediaQuery('(min-width: 48rem)');
  const [dialog, setDialog] = useState<'quick' | 'provider' | 'models' | 'manual-model' | Profile | 'profile' | null>(null);
  const [providerSettings, setProviderSettings] = useState<Provider | null>(null);
  const [modelSettings, setModelSettings] = useState<Model | null>(null);
  const [probe, setProbe] = useState<{ providerId: string; modelId?: string } | null>(null);
  const { busy, run } = useAction();
  const c = catalog.data;
  const providerId = new URLSearchParams(search).get('provider');
  const selected = c?.providers.find((provider) => provider.providerId === providerId)
    ?? c?.providers.find((provider) => provider.enabled && provider.credentialConfigured) ?? c?.providers[0];
  const selectProvider = (id: string) => {
    const params = new URLSearchParams(location.search);
    params.set('provider', id);
    params.delete('tab');
    navigate(location.pathname + '?' + params);
  };
  const testProvider = probe && c?.providers.find((provider) => provider.providerId === probe.providerId);
  const selectedModels = c?.models.filter((model) => model.providerId === selected?.providerId) ?? [];

  const saveSecret = async (provider: Provider) => {
    const secret = (await askText({
      title: provider.credentialConfigured ? t('轮换“{0}”的密钥', provider.displayName) : t('设置“{0}”的密钥', provider.displayName),
      label: t('API 密钥'), type: 'password', confirmLabel: t('保存密钥'),
    }))?.trim();
    if (!secret) return;
    await run(async () => {
      const idempotencyKey = newKey();
      const rotate = provider.credentialVersion > 0;
      const body = rotate ? { newSecret: secret } : { secret };
      await api(`/v1/admin/providers/${encodeURIComponent(provider.providerId)}/credentials${rotate ? '/rotate' : ''}`, {
        method: 'POST', idempotencyKey, body: { providerId: provider.providerId, ...body, expectedVersion: provider.credentialVersion, idempotencyKey },
      });
      catalog.reload();
    }, t('密钥已加密保存'));
  };

  const toggleProvider = (provider: Provider) => run(async () => {
    await saveProvider(provider, { enabled: !provider.enabled });
    catalog.reload();
  }, provider.enabled ? t('供应方已停用，档位里不会再选它的模型') : t('供应方已启用'));

  const changeAddress = (provider: Provider, baseUrl: string) => run(async () => {
    await saveProvider(provider, { baseUrl });
    catalog.reload();
    return true;
  }, t('模型设置已保存'));

  const toggleModel = (model: Model) => run(async () => {
    const idempotencyKey = newKey();
    await api(`/v1/admin/models/${encodeURIComponent(model.modelId)}`, { method: 'PUT', idempotencyKey, body: { expectedVersion: model.version, idempotencyKey, model: { ...model, version: model.version + 1, enabled: !model.enabled } } });
    catalog.reload();
  }, model.enabled ? t('模型已停用，档位里不会再选它') : t('模型已启用'));

  const assign = (task: [string, string, string], modelId: string) => run(async () => {
    try { await assignTask(catalog.data!, task, modelId || undefined); }
    finally { catalog.reload(); }
  }, t('任务分配已保存'));

  if (catalog.error && !catalog.data) return <ErrorBlock error={catalog.error} onRetry={catalog.reload} />;
  const modelName = (id: string) => c?.models.find((model) => model.modelId === id)?.providerModelVersion ?? id;
  const modelList = (query: string) => {
    const keyword = query.trim().toLowerCase();
    const visible = selectedModels.filter((model) => `${model.providerModelVersion} ${model.modelId}`.toLowerCase().includes(keyword));
    if (!visible.length) return <Text color="secondary">{keyword ? t('没有匹配的模型。') : t('还没有模型。')}</Text>;
    return (
      <List aria-label={t('模型')} hasDividers>
        {visible.map((model) => (
          <ListItem key={model.modelId} label={model.providerModelVersion}
            description={<HStack gap={1} wrap="wrap" align="center">
              {model.modelId !== model.providerModelVersion && <Mono>{model.modelId}</Mono>}
              {model.capabilities.map((cap) => <Token label={capabilities.find((item) => item.value === cap)?.label ?? extraCapabilityLabels[cap] ?? cap} key={cap} size="sm" />)}
              {!model.enabled && <Token label={t('已停用')} size="sm" />}
            </HStack>}
            endContent={<HStack gap={1} align="center">
              {selected?.enabled && selected.credentialConfigured && canProbe(model) && <Button label={t('测试连接')} icon={<CirclePlay />} isIconOnly size="sm" variant="ghost"
                isDisabled={busy} onClick={() => setProbe({ providerId: model.providerId, modelId: model.modelId })} />}
              <Button label={t('编辑')} icon={<Gear />} isIconOnly size="sm" variant="ghost" isDisabled={busy} onClick={() => setModelSettings(model)} />
              <Button label={model.enabled ? t('停用') : t('启用')} icon={model.enabled ? <Minus /> : <Plus />} isIconOnly
                isDisabled={busy} size="sm" variant="ghost" onClick={() => void toggleModel(model)} />
            </HStack>} />
        ))}
      </List>
    );
  };
  const setup = <EmptyBlock title={t('还没配好模型')} description={t('添加文本模型后，就能为翻译和问答选择模型。')}
    action={<Button label={t('供应方')} variant="primary" onClick={() => setLocationTab('providers')} />} />;
  const sidebar = <ProviderSidebar providers={c?.providers ?? []} selected={selected?.providerId} section={tab}
    onSelect={selectProvider} onSection={setLocationTab} onAdd={() => setDialog('provider')} onQuick={() => setDialog('quick')} />;
  const detail = !c ? <VStack padding={6}><LoadingBlock lines={6} /></VStack> : tab === 'providers' ? (
    selected ? <ProviderDetail key={selected.providerId} provider={selected} models={selectedModels} busy={busy || catalog.loading}
      onSync={() => setDialog('models')} onManual={() => setDialog('manual-model')} onKey={() => void saveSecret(selected)} onToggle={() => void toggleProvider(selected)}
      onEdit={() => setProviderSettings(selected)} onAddress={(base) => changeAddress(selected, base)}
      onTest={() => setProbe({ providerId: selected.providerId })} renderModels={modelList} />
      : <VStack padding={6}><EmptyBlock icon={<PlugConnection />} title={t('还没有供应方。先添加一个，再设置密钥。')}
          action={<Button label={t('接入供应方')} variant="primary" icon={<Plus />} onClick={() => setDialog('provider')} />} /></VStack>
  ) : tab === 'text' ? (
    <VStack isScrollable gap={5} padding={6} className="h-full w-full max-w-5xl">
      <PageHeader title={t('默认模型')} />
      <TextModelSettings catalog={c} loading={catalog.loading} onChanged={catalog.reload} setup={setup} />
    </VStack>
  ) : (
    <VStack isScrollable gap={5} padding={6} className="h-full">
      <PageHeader title={t('高级设置')} />
            <PageTabs label={t('高级设置')} value={locationTab === 'tasks' ? 'tasks' : 'profiles'} onChange={setLocationTab} tabs={[
            { id: 'profiles', label: t('档位'), endContent: <Badge label={c.profiles.length} />, content: (
              <Section action={<Button label={t('新建档位')} isDisabled={!c.models.length} variant="secondary" onClick={() => setDialog('profile')} icon={<Plus />} />} hint={t('档位把模型按“快速/准确/视觉/向量/重排”分级并区分用途（访客问答或后台任务）；同一档位里排第一的模型为主，其余是备用。')}>
                <DataTable label={t('档位')} columns={[t('档位'), t('用途'), t('级别'), t('模型（按顺序）'), t('并发'), '']} empty={t('还没有档位。可以点右上角一键生成。')} rows={c.profiles.map((profile) => [
                  profile.profileId,
                  <Mono>{profile.profileId}</Mono>,
                  costClasses[profile.costClass] ?? profile.costClass,
                  <Token label={tiers[profile.tier] ?? profile.tier} />,
                  <Text>{profile.orderedModelIds.map(modelName).join(' → ')}</Text>,
                  <Text hasTabularNumbers>{profile.concurrency}</Text>,
                  <Button label={t('编辑')} size="sm" variant="ghost" onClick={() => setDialog(profile)} />,
                ])} />
              </Section>
            ) },
            { id: 'tasks', label: t('任务分配'), endContent: <Badge label={c.taskAssignments.length} />, content: (
              <Section hint={t('每个 AI 任务默认走对应级别的档位；需要时可以为单个任务指定某个模型。')}>
                <DataTable label={t('任务分配')} columns={[t('任务'), t('默认级别'), t('指定模型'), t('状态')]} empty="" rows={tasks.map((task) => {
                  const current = c.taskAssignments.find((item) => item.taskId === task[0]);
                  // 只列出启用且具备该级别能力的模型（服务端同样会拒绝其他模型）；已指定的旧模型仍保留在列表里。
                  const eligible = c.models.filter((model) => (model.enabled && model.capabilities.includes(tierCapability[task[1]])) || model.modelId === current?.overrideModelId);
                  return [
                    task[0],
                    <VStack gap={1}><Text>{task[2]}</Text><Mono>{task[0]}</Mono></VStack>,
                    <Token label={tiers[task[1]]} />,
                    <SelectInput aria-label={t('{0}指定模型', task[2])} className="w-56" isDisabled={busy || catalog.loading} options={[{ value: '__tier', label: t('按档位') }, ...eligible.map((model) => ({ value: model.modelId, label: model.providerModelVersion }))]} value={current?.overrideModelId ?? '__tier'} onChange={(value) => void assign(task, value === '__tier' ? '' : value)} variant="primary" />,
                    current ? <Token label={t('已分配')} color="green" /> : <Token label={t('未分配')} color="orange" />,
                  ];
                })} />
              </Section>
            ) },
            ]} />
    </VStack>
  );
  return (
    <>
      {wide ? (
        <Layout padding={0}
          start={<LayoutPanel role="complementary" width="15rem" padding={0} hasDivider isScrollable={false}>{sidebar}</LayoutPanel>}
          content={<LayoutContent padding={0} isScrollable={false}>{detail}</LayoutContent>} />
      ) : (
        <VStack isScrollable className="min-h-0 flex-1">
          <VStack className="shrink-0 border-b border-border">{sidebar}</VStack>
          <VStack className="min-w-0 flex-1">{detail}</VStack>
        </VStack>
      )}
      {dialog === 'quick' && <OpenRouterSetupDialog onClose={() => setDialog(null)} onDone={() => { setDialog(null); catalog.reload(); selectProvider('openrouter'); }} />}
      {probe && testProvider && c && <ConnectionProbeDialog provider={testProvider} models={c.models.filter((model) => model.providerId === probe.providerId)} initialModel={probe.modelId} onClose={() => setProbe(null)} onChanged={catalog.reload} />}
      {providerSettings && <ProviderSettingsDialog provider={providerSettings} onClose={() => setProviderSettings(null)} onSaved={() => { setProviderSettings(null); catalog.reload(); }} />}
      {modelSettings && <ModelLimitsDialog model={modelSettings} onClose={() => setModelSettings(null)} onSaved={() => { setModelSettings(null); catalog.reload(); }} />}
      {dialog === 'provider' && c && <ConnectProviderDialog existing={c.providers} onClose={() => { setDialog(null); catalog.reload(); }} onConnected={(id) => { setDialog(null); selectProvider(id); catalog.reload(); }} />}
      {dialog === 'models' && c && selected && <AddModelsDialog provider={selected} models={c.models} onChanged={catalog.reload} onClose={() => setDialog(null)} onManual={() => setDialog('manual-model')} onSaved={() => { setDialog(null); catalog.reload(); }} />}
      {dialog === 'manual-model' && selected && c && <ModelDialog provider={selected} models={c.models} onClose={() => setDialog(null)} onSaved={() => { setDialog(null); catalog.reload(); }} />}
      {(dialog === 'profile' || (dialog && typeof dialog === 'object')) && c && (
        <ProfileDialog models={c.models} profile={typeof dialog === 'object' ? dialog : null} onClose={() => setDialog(null)} onSaved={() => { setDialog(null); catalog.reload(); }} />
      )}
    </>
  );
}

function Section({ hint, action, children }: { hint: string; action?: ReactNode; children: ReactNode }) {
  return (
    <VStack gap={4}>
      <HStack align="center" hAlign="between" wrap="wrap" gap={3}>
        <Text color="secondary" className="max-w-3xl">{hint}</Text>
        {action}
      </HStack>
      {children}
    </VStack>
  );
}

function DataTable({ label, columns, rows, empty }: { label: string; columns: string[]; rows: ReactNode[][]; empty: string }) {
  const data = rows.map(([id, ...cells]) => ({ id: String(id), cells }));
  const tableColumns: TableColumn<(typeof data)[number]>[] = columns.map((column, index) => ({
    key: String(index),
    header: column,
    align: index === columns.length - 1 && !column ? 'end' : 'start',
    renderCell: (row) => row.cells[index],
  }));
  return <Table aria-label={label} columns={tableColumns} data={data} idKey="id" emptyState={empty ? <Text color="secondary">{empty}</Text> : false} hasHover />;
}

function Dialog({ title, onClose, onSubmit, busy, submitLabel, children }: { title: string; onClose: () => void; onSubmit: () => void; busy: boolean; submitLabel: string; children: ReactNode }) {
  return (
    <PageDialog title={title} onClose={() => { if (!busy) onClose(); }} width="min(38rem, 94vw)" isForm>
      <Form onSubmit={(event) => { event.preventDefault(); if (!busy) onSubmit(); }}>
        <VStack gap={4}>
          {children}
          <HStack hAlign="end" gap={2}>
            <Button label={t('取消')} isDisabled={busy} onClick={onClose} />
            <Button label={submitLabel} variant="primary" isLoading={busy} type="submit" />
          </HStack>
        </VStack>
      </Form>
    </PageDialog>
  );
}

function ModelDialog({ provider, models, onClose, onSaved }: { provider: Provider; models: Model[]; onClose: () => void; onSaved: () => void }) {
  const [form, setForm] = useState({ providerModelVersion: '', capabilities: ['chat'] as string[], dimension: 1024, tokenizer: tokenizers[0].value, maxInputTokens: 128000, maxOutputTokens: 4096 });
  const { busy, run } = useAction();
  const embedding = form.capabilities.includes('embedding');
  const chat = form.capabilities.includes('chat');
  const submit = async () => {
    const providerModelVersion = form.providerModelVersion.trim();
    if (!providerModelVersion || !form.capabilities.length) return;
    if (models.some((model) => model.providerId === provider.providerId && model.providerModelVersion === providerModelVersion)) {
      notify.error(t('这个供应方已添加该模型。'));
      return;
    }
    const modelId = makeModelId(provider.providerId, providerModelVersion, new Set(models.map((model) => model.modelId)));
    const done = await run(async () => {
      const idempotencyKey = newKey();
      await api(`/v1/admin/models/${encodeURIComponent(modelId)}`, {
        method: 'PUT', idempotencyKey, body: {
          expectedVersion: 0, idempotencyKey,
          model: {
            modelId, version: 1, providerId: provider.providerId, providerModelVersion, capabilities: form.capabilities,
            dimension: embedding ? form.dimension : 0, preprocessorVersion: embedding ? form.tokenizer : 'none',
            maxInputTokens: form.maxInputTokens, maxOutputTokens: embedding && !chat ? 0 : form.maxOutputTokens,
            catalogOrigin: 'manual', manualOverride: true, enabled: true,
          },
        },
      });
      return true;
    }, t('模型已添加'));
    if (done) onSaved();
  };
  return (
    <Dialog busy={busy} submitLabel={t('添加')} title={t('手动添加模型')} onClose={onClose} onSubmit={() => void submit()}>
      <Text color="secondary">{provider.displayName}</Text>
      <TextInput isRequired autoFocus description={t('调用时传给供应方的模型名。')} label={t('供应方模型名')} value={form.providerModelVersion} onChange={(providerModelVersion) => setForm({ ...form, providerModelVersion })} />
      <CheckGroupInput label={t('能力')} options={capabilities} value={form.capabilities} onChange={(value) => setForm({ ...form, capabilities: value })} />
      <FormGrid>
        <NumberInput label={t('上下文窗口（词元）')} minValue={1} value={form.maxInputTokens} onChange={(maxInputTokens) => setForm({ ...form, maxInputTokens })} />
        {(!embedding || chat) && <NumberInput label={t('最大输出（词元）')} minValue={chat ? 1 : 0} value={form.maxOutputTokens} onChange={(maxOutputTokens) => setForm({ ...form, maxOutputTokens })} />}
      </FormGrid>
      {embedding && (
        <FormGrid>
          <NumberInput description={t('向量模型的输出维度。')} label={t('向量维度')} minValue={1} value={form.dimension} onChange={(dimension) => setForm({ ...form, dimension })} />
          <SelectInput description={t('知识库用它估算分块词元数。')} label={t('分词器')} options={tokenizers} value={form.tokenizer} onChange={(tokenizer) => setForm({ ...form, tokenizer })} />
        </FormGrid>
      )}
    </Dialog>
  );
}

function ProviderSettingsDialog({ provider, onClose, onSaved }: { provider: Provider; onClose: () => void; onSaved: () => void }) {
  const [form, setForm] = useState({
    displayName: provider.displayName, adapter: provider.adapter,
    concurrencyLimit: provider.concurrencyLimit, connectTimeoutMs: provider.connectTimeoutMs,
    requestTimeoutMs: provider.requestTimeoutMs, streamIdleTimeoutMs: provider.streamIdleTimeoutMs,
  });
  const { busy, run } = useAction();
  const save = async () => {
    const done = await run(async () => {
      await saveProvider(provider, { ...form, displayName: form.displayName.trim() });
      return true;
    }, t('模型设置已保存'));
    if (done) onSaved();
  };
  return <Dialog busy={busy} submitLabel={t('保存')} title={t('连接设置')} onClose={onClose} onSubmit={() => void save()}>
    <FormGrid>
      <TextInput isRequired label={t('显示名')} value={form.displayName} onChange={(displayName) => setForm({ ...form, displayName })} />
      <SelectInput label={t('协议')} value={form.adapter} options={Object.entries(protocolLabels).map(([value, label]) => ({ value: value as Provider['adapter'], label }))} onChange={(adapter) => setForm({ ...form, adapter })} />
    </FormGrid>
    <FormGrid columns={2}>
      <NumberInput label={t('并发')} minValue={0} value={form.concurrencyLimit} onChange={(concurrencyLimit) => setForm({ ...form, concurrencyLimit })} />
      <NumberInput label={t('连接超时（毫秒）')} minValue={0} maxValue={10000} value={form.connectTimeoutMs} onChange={(connectTimeoutMs) => setForm({ ...form, connectTimeoutMs })} />
      <NumberInput label={t('请求超时（毫秒）')} minValue={0} maxValue={180000} value={form.requestTimeoutMs} onChange={(requestTimeoutMs) => setForm({ ...form, requestTimeoutMs })} />
      <NumberInput label={t('流式空闲超时（毫秒）')} minValue={0} value={form.streamIdleTimeoutMs} onChange={(streamIdleTimeoutMs) => setForm({ ...form, streamIdleTimeoutMs })} />
    </FormGrid>
  </Dialog>;
}

function ModelLimitsDialog({ model, onClose, onSaved }: { model: Model; onClose: () => void; onSaved: () => void }) {
  const [maxInputTokens, setInput] = useState(model.maxInputTokens);
  const [maxOutputTokens, setOutput] = useState(model.maxOutputTokens);
  const { busy, run } = useAction();
  const save = async () => {
    const done = await run(async () => {
      const idempotencyKey = newKey();
      await api(`/v1/admin/models/${encodeURIComponent(model.modelId)}`, { method: 'PUT', idempotencyKey, body: {
        expectedVersion: model.version, idempotencyKey,
        model: { ...model, version: model.version + 1, maxInputTokens, maxOutputTokens, manualOverride: true },
      } });
      return true;
    }, t('模型设置已保存'));
    if (done) onSaved();
  };
  return <Dialog busy={busy} submitLabel={t('保存')} title={model.providerModelVersion} onClose={onClose} onSubmit={() => void save()}>
    <FormGrid columns={2}>
      <NumberInput label={t('上下文窗口（词元）')} minValue={1} value={maxInputTokens} onChange={setInput} />
      <NumberInput label={t('最大输出（词元）')} minValue={0} value={maxOutputTokens} onChange={setOutput} />
    </FormGrid>
  </Dialog>;
}

function ProfileDialog({ models, profile, onClose, onSaved }: { models: Model[]; profile: Profile | null; onClose: () => void; onSaved: () => void }) {
  const [form, setForm] = useState({
    profileId: profile?.profileId ?? '', costClass: profile?.costClass ?? 'background', tier: profile?.tier ?? 'fast', modelIds: profile?.orderedModelIds ?? [] as string[],
    concurrency: profile?.concurrency ?? 4,
  });
  const { busy, run } = useAction();
  const move = (index: number, delta: number) => setForm((current) => {
    const ids = [...current.modelIds];
    const target = index + delta;
    if (target < 0 || target >= ids.length) return current;
    [ids[index], ids[target]] = [ids[target], ids[index]];
    return { ...current, modelIds: ids };
  });
  const submit = async () => {
    if (!form.modelIds.length) {
      notify.error(t('从下面选择至少一个模型。'));
      return;
    }
    const done = await run(async () => {
      const idempotencyKey = newKey();
      await api(`/v1/admin/profiles/${form.profileId}`, {
        method: 'PUT', idempotencyKey, body: {
          expectedVersion: profile?.version ?? 0, idempotencyKey, profile: {
            profileId: form.profileId, version: (profile?.version ?? 0) + 1, costClass: form.costClass, tier: form.tier, orderedModelIds: form.modelIds,
            // 费用上限不再展示：沿用已有值（计费暂停期间不生效），新档位为不限。
            maximumCost: profile?.maximumCost ?? { currency: 'USD', micros: 0 }, concurrency: form.concurrency, dailyLimitCost: profile?.dailyLimitCost ?? { currency: 'USD', micros: 0 },
          },
        },
      });
      return true;
    }, t('档位已保存'));
    if (done) onSaved();
  };
  // 只列出具备该级别所需能力的模型（快速/准确要对话，视觉要视觉……）。
  const remaining = models.filter((model) => model.enabled && !form.modelIds.includes(model.modelId) && model.capabilities.includes(tierCapability[form.tier] ?? 'chat'));
  return (
    <Dialog busy={busy} submitLabel={t('保存')} title={profile ? t('编辑档位 {0}', profile.profileId) : t('新建档位')} onClose={onClose} onSubmit={() => void submit()}>
      <FormGrid columns={3}>
        <TextInput isReadOnly={!!profile} isRequired label={t('档位 ID')} pattern={idPattern} placeholder="background-fast" value={form.profileId} onChange={(profileId) => setForm({ ...form, profileId })} />
        <SelectInput label={t('用途')} options={Object.entries(costClasses).map(([value, label]) => ({ value, label }))} value={form.costClass} onChange={(costClass) => setForm({ ...form, costClass })} />
        <SelectInput label={t('级别')} options={Object.entries(tiers).map(([value, label]) => ({ value, label }))} value={form.tier} onChange={(tier) => setForm({ ...form, tier })} />
      </FormGrid>
      <div className="flex flex-col gap-2">
        <span className="text-sm font-medium text-foreground">{t('模型（排第一的为主，其余按顺序备用）')}</span>
        {!form.modelIds.length && <p className="text-sm text-muted">{t('从下面选择至少一个模型。')}</p>}
        <ol className="flex flex-col gap-1.5">
          {form.modelIds.map((id, index) => (
            <li key={id} className="flex items-center gap-2 rounded-xl border border-border bg-surface-secondary px-3 py-2 text-sm">
              <span className="flex size-5 items-center justify-center rounded-full bg-default text-xs font-semibold">{index + 1}</span>
              <span className="flex-1 truncate">{models.find((model) => model.modelId === id)?.providerModelVersion ?? id}</span>
              {models.find((model) => model.modelId === id)?.enabled === false && <Token label={t('已停用')} color="orange" />}
              <Button label={t('上移')} isDisabled={index === 0} size="sm" variant="ghost" onClick={() => move(index, -1)} icon={<ArrowUp />} isIconOnly />
              <Button label={t('下移')} isDisabled={index === form.modelIds.length - 1} size="sm" variant="ghost" onClick={() => move(index, 1)} icon={<ArrowDown />} isIconOnly />
              <Button label={t('移除')} size="sm" variant="ghost" onClick={() => setForm({ ...form, modelIds: form.modelIds.filter((item) => item !== id) })} icon={<Xmark />} isIconOnly />
            </li>
          ))}
        </ol>
        {remaining.length > 0 && (
          <div className="flex flex-wrap gap-1.5">
            {remaining.map((model) => <Button label={model.providerModelVersion} key={model.modelId} size="sm" variant="ghost" onClick={() => setForm({ ...form, modelIds: [...form.modelIds, model.modelId] })} icon={<Plus />} />)}
          </div>
        )}
      </div>
      <NumberInput className="max-w-48" description={t('同时进行的调用数。')} label={t('并发')} minValue={0} value={form.concurrency} onChange={(concurrency) => setForm({ ...form, concurrency })} />
    </Dialog>
  );
}
