import { Badge, Button, HStack, List, ListItem, Table, type TableColumn, Text, Token, useMediaQuery, VStack } from '@ui/kit';
import { ArrowDownRegular as ArrowDown, ArrowUpRegular as ArrowUp, PlayCircleRegular as CirclePlay, SettingsRegular as Gear, SubtractRegular as Minus, PlugConnectedRegular as PlugConnection, AddRegular as Plus, DismissRegular as Xmark } from '@fluentui/react-icons';
import {
  api, CheckGroupInput, EmptyBlock, ErrorBlock, FormGrid, LoadingBlock, modelReadiness, Mono, navigate, newKey, Notice, notify, NumberInput, PageDialog, PageHeader, PageTabs, Panel, SelectInput, TextInput, useAction, useHasGrant, useLoad, usePageTab, useSearch, t,
} from '@ui';
import { useState, type ReactNode } from 'react';
import { AddModelsDialog, ConnectProviderDialog, makeModelId, protocolLabels } from './connect';
import { canProbe, ConnectionProbeDialog, ProviderDetail, ProviderSidebar, saveProvider, type Provider } from './connections';
import { ProviderKeysDialog, type ProviderKey } from './credentials';
import { applyTierModel, ensureDefaultTextModel, OpenRouterSetupDialog, sharedTextProfiles } from './quick';

type Money = { currency: string; micros: number };
type Model = { modelId: string; version: number; providerId: string; providerModelVersion: string; capabilities: string[]; dimension: number; preprocessorVersion: string; maxInputTokens: number; maxOutputTokens: number; catalogOrigin: string; manualOverride: boolean; enabled: boolean };
type Profile = { profileId: string; version: number; costClass: string; tier: string; orderedModelIds: string[]; maximumCost: Money; dailyLimitCost: Money; concurrency: number };
type Assignment = { taskId: string; tier: string; version: number; overrideModelId?: string };
type Catalog = { providers: Provider[]; models: Model[]; profiles: Profile[]; taskAssignments: Assignment[] };

const capabilities = [
  { value: 'chat', label: t('对话'), description: t('回答、翻译、摘要等文本生成') },
  { value: 'vision', label: t('视觉'), description: t('读图') },
];
// 目录里可能出现、但添加时不需要手选的能力，只用于显示。
const extraCapabilityLabels: Record<string, string> = { structured: t('结构化输出'), reasoning: t('推理'), translation: t('翻译'), file: t('文件'), embedding: t('向量'), rerank: t('重排') };
const modelRoles = [
  { tier: 'accurate' as const, label: t('问答模型'), description: t('AI 问答、提问翻译、文档和界面翻译。') },
  { tier: 'fast' as const, label: t('知识库模型'), description: t('PageIndex 章节摘要、全站概括、发布时生成路径名和 SEO 描述、语言切换建议。') },
];

function TextModelSettings({ catalog, loading, onChanged, setup }: { catalog: Catalog; loading: boolean; onChanged: () => void; setup: ReactNode }) {
  const { busy, run } = useAction();
  const options = catalog.models.filter((model) => model.enabled && model.capabilities.includes('chat') && catalog.providers.some((provider) => provider.providerId === model.providerId && provider.enabled && provider.credentialConfigured))
    .map((model) => ({
      value: model.modelId,
      label: model.providerModelVersion,
      description: catalog.providers.find((provider) => provider.providerId === model.providerId)?.displayName,
    })).sort((a, b) => (a.description ?? '').localeCompare(b.description ?? '') || a.label.localeCompare(b.label));
  if (!options.length) return setup;
  // 档位里排第一的模型就是当前选择；几个用途不一致（旧配置）时显示为空，重新选一次即统一。
  const current = (tier: string) => {
    const primary = new Set(sharedTextProfiles.filter(([, profileTier]) => profileTier === tier).flatMap(([costClass]) => {
      const profiles = catalog.profiles.filter((profile) => profile.costClass === costClass && profile.tier === tier);
      return profiles.length ? profiles.map((profile) => profile.orderedModelIds[0]) : [undefined];
    }));
    return primary.size === 1 ? [...primary][0] ?? '' : '';
  };
  const choose = (tier: 'accurate' | 'fast', modelId: string) => run(async () => {
    try { await applyTierModel(catalog, tier, modelId); }
    finally { onChanged(); }
  }, t('模型设置已保存'));

  return <Panel title={t('站点模型')} description={t('整个站点只用两个模型。可以选同一个。')}>
    <FormGrid>
      {modelRoles.map(({ tier, label, description }) => (
        <SelectInput searchable key={tier} label={label} description={description} isDisabled={busy || loading} options={options} value={current(tier)} onChange={(value) => void choose(tier, value)} />
      ))}
    </FormGrid>
  </Panel>;
}

export default function ModelsPage() {
  const catalog = useLoad((signal) => api<Catalog>('/v1/admin/catalog', { signal }), []);
  const [locationTab, setLocationTab] = usePageTab('providers', ['providers', 'models', 'text']);
  const tab = locationTab === 'text' ? 'text' : 'providers';
  const search = useSearch();
  const wide = useMediaQuery('(min-width: 48rem)');
  const [dialog, setDialog] = useState<'quick' | 'provider' | 'models' | 'manual-model' | null>(null);
  const [providerSettings, setProviderSettings] = useState<Provider | null>(null);
  const [modelSettings, setModelSettings] = useState<Model | null>(null);
  const [keysProviderId, setKeysProviderId] = useState<string | null>(null);
  const [probe, setProbe] = useState<{ providerId: string; modelId?: string; key?: ProviderKey } | null>(null);
  const isSuperadmin = useHasGrant('superadmin');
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
  const keysProvider = c?.providers.find((provider) => provider.providerId === keysProviderId);
  const selectedModels = c?.models.filter((model) => model.providerId === selected?.providerId) ?? [];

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

  if (catalog.error && !catalog.data) return <ErrorBlock error={catalog.error} onRetry={catalog.reload} />;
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
              {isSuperadmin && selected?.enabled && selected.credentialConfigured && canProbe(model) && <Button label={t('测试连接')} icon={<CirclePlay />} isIconOnly size="sm" variant="ghost"
                isDisabled={busy} onClick={() => setProbe({ providerId: model.providerId, modelId: model.modelId })} />}
              <Button label={t('编辑')} icon={<Gear />} isIconOnly size="sm" variant="ghost" isDisabled={busy} onClick={() => setModelSettings(model)} />
              <Button label={model.enabled ? t('停用') : t('启用')} icon={model.enabled ? <Minus /> : <Plus />} isIconOnly
                isDisabled={busy} size="sm" variant="ghost" onClick={() => void toggleModel(model)} />
            </HStack>} />
        ))}
      </List>
    );
  };
  const setup = <EmptyBlock title={t('还没配好模型')} description={t('添加对话模型后，就能选择问答模型和知识库模型。')}
    action={<Button label={t('供应方')} variant="primary" onClick={() => setLocationTab('providers')} />} />;
  const sidebar = <ProviderSidebar providers={c?.providers ?? []} selected={selected?.providerId} section={tab}
    onSelect={selectProvider} onSection={setLocationTab} onAdd={() => setDialog('provider')} onQuick={() => setDialog('quick')} />;
  const hasChatCandidate = !!c && c.models.some((model) => model.enabled && model.capabilities.includes('chat') && c.providers.some((provider) => provider.providerId === model.providerId && provider.enabled && provider.credentialConfigured));
  const missingDefaultRoute = !!c && hasChatCandidate && modelReadiness(c) === 'missing';
  const detail = !c ? <VStack padding={6}><LoadingBlock lines={6} /></VStack> : tab === 'providers' ? (
    selected ? <>
      {missingDefaultRoute && (
        <div className="px-6 pt-4">
          <Notice status="warning" title={t('还没有选定站点模型')}>
            <HStack align="center" gap={2} wrap="wrap">
              <Text color="secondary">{t('已有可用的对话模型，选择问答模型和知识库模型后翻译、AI 问答和知识库才会生效。')}</Text>
              <Button label={t('站点模型')} size="sm" variant="secondary" onClick={() => setLocationTab('text')} />
            </HStack>
          </Notice>
        </div>
      )}
      <ProviderDetail key={selected.providerId} provider={selected} models={selectedModels} busy={busy || catalog.loading}
        onSync={() => setDialog('models')} onManual={() => setDialog('manual-model')} onKey={isSuperadmin ? () => setKeysProviderId(selected.providerId) : undefined} onToggle={() => void toggleProvider(selected)}
        onEdit={() => setProviderSettings(selected)} onAddress={(base) => changeAddress(selected, base)}
        onTest={isSuperadmin ? () => setProbe({ providerId: selected.providerId }) : undefined} renderModels={modelList} />
    </>
      : <VStack padding={6}><EmptyBlock icon={<PlugConnection />} title={t('还没有接入模型')}
          description={t('翻译、问答和知识库都需要模型。最快的方式是 OpenRouter 一键配置：填一个密钥，供应方和模型一次配好；也可以手动接入其他供应方。')}
          action={<>
            <Button label={t('OpenRouter 一键配置')} variant="primary" onClick={() => setDialog('quick')} />
            <Button label={t('手动接入供应方')} icon={<Plus />} onClick={() => setDialog('provider')} />
          </>} /></VStack>
  ) : (
    <VStack isScrollable gap={5} padding={6} className="h-full w-full max-w-5xl">
      <PageHeader title={t('站点模型')} />
      <TextModelSettings catalog={c} loading={catalog.loading} onChanged={catalog.reload} setup={setup} />
    </VStack>
  );
  return (
    <>
      {wide ? (
        <div className="flex min-h-0 flex-1">
          <aside className="flex min-h-0 w-60 shrink-0 flex-col border-e border-separator bg-surface">{sidebar}</aside>
          <section className="flex min-h-0 min-w-0 flex-1 flex-col">{detail}</section>
        </div>
      ) : (
        <VStack isScrollable className="min-h-0 flex-1">
          <VStack className="shrink-0 border-b border-border">{sidebar}</VStack>
          <VStack className="min-w-0 flex-1">{detail}</VStack>
        </VStack>
      )}
      {dialog === 'quick' && <OpenRouterSetupDialog onClose={() => setDialog(null)} onDone={() => { setDialog(null); catalog.reload(); selectProvider('openrouter'); }} />}
      {probe && testProvider && c && <ConnectionProbeDialog provider={testProvider}
        models={c.models.filter((model) => model.providerId === probe.providerId)} initialModel={probe.modelId}
        credential={probe.key} onClose={() => setProbe(null)} onChanged={catalog.reload} />}
      {!probe && keysProvider && c && isSuperadmin && <ProviderKeysDialog key={keysProvider.providerId} provider={keysProvider}
        canTest={c.models.some((model) => model.providerId === keysProvider.providerId && canProbe(model))}
        onTest={(key) => setProbe({ providerId: keysProvider.providerId, key })}
        onClose={() => setKeysProviderId(null)} onChanged={catalog.reload} />}
      {providerSettings && <ProviderSettingsDialog provider={providerSettings} onClose={() => setProviderSettings(null)} onSaved={() => { setProviderSettings(null); catalog.reload(); }} />}
      {modelSettings && <ModelLimitsDialog model={modelSettings} onClose={() => setModelSettings(null)} onSaved={() => { setModelSettings(null); catalog.reload(); }} />}
      {dialog === 'provider' && c && <ConnectProviderDialog existing={c.providers} onClose={() => { setDialog(null); catalog.reload(); }} onConnected={(id) => { setDialog(null); selectProvider(id); catalog.reload(); }} />}
      {dialog === 'models' && c && selected && <AddModelsDialog provider={selected} models={c.models} onChanged={catalog.reload} onClose={() => setDialog(null)} onManual={() => setDialog('manual-model')} onSaved={() => { setDialog(null); catalog.reload(); }} />}
      {dialog === 'manual-model' && selected && c && <ModelDialog provider={selected} models={c.models} onClose={() => setDialog(null)} onSaved={() => { setDialog(null); catalog.reload(); }} />}
    </>
  );
}

function Dialog({ title, onClose, onSubmit, busy, submitLabel, children }: { title: string; onClose: () => void; onSubmit: () => void; busy: boolean; submitLabel: string; children: ReactNode }) {
  return (
    <PageDialog title={title} onClose={() => { if (!busy) onClose(); }} width="min(38rem, 94vw)" isForm>
      <form onSubmit={(event) => { event.preventDefault(); if (!busy) onSubmit(); }}>
        <VStack gap={4}>
          {children}
          <HStack hAlign="end" gap={2}>
            <Button label={t('取消')} isDisabled={busy} onClick={onClose} />
            <Button label={submitLabel} variant="primary" isLoading={busy} type="submit" />
          </HStack>
        </VStack>
      </form>
    </PageDialog>
  );
}

function ModelDialog({ provider, models, onClose, onSaved }: { provider: Provider; models: Model[]; onClose: () => void; onSaved: () => void }) {
  const [form, setForm] = useState({ providerModelVersion: '', capabilities: ['chat'] as string[], maxInputTokens: 128000, maxOutputTokens: 4096 });
  const { busy, run } = useAction();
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
            dimension: 0, preprocessorVersion: 'none',
            maxInputTokens: form.maxInputTokens, maxOutputTokens: form.maxOutputTokens,
            catalogOrigin: 'manual', manualOverride: true, enabled: true,
          },
        },
      });
      if (chat) await ensureDefaultTextModel(modelId);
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
        <NumberInput label={t('最大输出（词元）')} minValue={1} value={form.maxOutputTokens} onChange={(maxOutputTokens) => setForm({ ...form, maxOutputTokens })} />
      </FormGrid>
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
