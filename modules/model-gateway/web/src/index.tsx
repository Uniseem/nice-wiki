import { ArrowDown, ArrowUp, Key as KeyIcon, Plus, Thunderbolt, Xmark } from '@gravity-ui/icons';
import { Button, Chip, Form, Modal, Table, Tabs } from '@heroui/react';
import {
  api, askText, CheckGroupInput, ErrorBlock, FormGrid, LoadingBlock, Mono, newKey, Notice, notify, NumberInput, PageHeader, SelectInput, TextInput, useAction, useLoad, t,
} from '@ui';
import { useState, type ReactNode } from 'react';
import { AddModelsDialog, ConnectProviderDialog, protocolLabels } from './connect';
import { OpenRouterSetupDialog, tasks } from './quick';

type Money = { currency: string; micros: number };
type Provider = {
  providerId: string; version: number; displayName: string; adapter: string; baseUrl: string; enabled: boolean; credentialConfigured: boolean; credentialVersion: number;
  connectTimeoutMs: number; requestTimeoutMs: number; extraHeaderNames: string[]; concurrencyLimit: number; streamIdleTimeoutMs: number;
};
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
  { label: t('索引模型'), detail: t('文档卡片、层级摘要和检索片段背景'), ids: ['knowledge.context', 'knowledge.summary'] },
];
const inherit = '@default';

async function assignTask(catalog: Catalog, [taskId, tier]: [string, string, string], modelId?: string) {
  const current = catalog.taskAssignments.find((item) => item.taskId === taskId);
  if (current && current.overrideModelId === modelId) return;
  const idempotencyKey = newKey();
  await api(`/v1/task-assignments/${taskId}`, { method: 'PUT', idempotencyKey, body: {
    expectedVersion: current?.version ?? 0, idempotencyKey,
    assignment: { taskId, tier, version: (current?.version ?? 0) + 1, ...(modelId && { overrideModelId: modelId }) },
  } });
}

function TextModelSettings({ catalog, loading, onChanged }: { catalog: Catalog; loading: boolean; onChanged: () => void }) {
  const { busy, run } = useAction();
  const options = catalog.models.filter((model) => model.enabled && model.capabilities.includes('chat') && catalog.providers.some((provider) => provider.providerId === model.providerId && provider.enabled && provider.credentialConfigured))
    .map((model) => ({ value: model.modelId, label: model.providerModelVersion }));
  if (!options.length) return null;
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
            profileId, costClass, tier, version: expectedVersion + 1, concurrency: previous?.concurrency ?? 16,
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

  return <section className="rounded-2xl border border-border bg-surface p-6">
    <h2 className="text-lg font-semibold">{t('文本模型')}</h2>
    <div className="mt-4 grid gap-5 sm:grid-cols-2">
      <SelectInput className="sm:col-span-2" label={t('默认文本模型')} description={t('翻译、问答和索引默认共用这个模型。')} isDisabled={busy || loading} options={options} value={defaultModel} onChange={(value) => void setDefault(value)} />
      {modelGroups.map(({ label, detail, ids }) => {
        const overrides = new Set(ids.map((id) => catalog.taskAssignments.find((item) => item.taskId === id)?.overrideModelId ?? inherit));
        const value = overrides.size === 1 ? [...overrides][0] : '';
        return <SelectInput key={label} label={label} description={detail} isDisabled={busy || loading} value={value} options={[{ value: inherit, label: t('使用默认模型') }, ...options]}
          onChange={(next) => void save(async () => {
            for (const task of tasks.filter(([id]) => ids.includes(id))) await assignTask(catalog, task, next === inherit ? undefined : next);
          })} />;
      })}
    </div>
  </section>;
}

export default function ModelsPage() {
  const [advanced, setAdvanced] = useState(false);
  if (advanced) return <AdvancedModelsPage onBack={() => setAdvanced(false)} />;
  return <ModelSettingsPage onAdvanced={() => setAdvanced(true)} />;
}

function ModelSettingsPage({ onAdvanced }: { onAdvanced: () => void }) {
  const catalog = useLoad((signal) => api<Catalog>('/v1/admin/catalog', { signal }), []);
  const [dialog, setDialog] = useState<'quick' | 'models' | 'manual-model' | null>(null);
  if (catalog.error && !catalog.data) return <ErrorBlock error={catalog.error} onRetry={catalog.reload} />;
  if (!catalog.data) return <LoadingBlock lines={4} />;
  const provider = catalog.data.providers.find((item) => item.providerId === 'openrouter');
  const ready = !!provider?.enabled && provider.credentialConfigured;
  return <div className="flex flex-col gap-6">
    <PageHeader title={t('模型接入')} description={t('使用 OpenRouter 一键配置问答、翻译和知识索引。')} actions={<Button variant="secondary" onPress={onAdvanced}>{t('高级设置')}</Button>} />
    <section className="rounded-2xl border border-border bg-surface p-6">
      <div className="flex flex-wrap items-start justify-between gap-4"><div><h2 className="text-lg font-semibold">OpenRouter</h2><p className="mt-2 text-sm text-muted">{t('首次配置使用 DeepSeek Flash 作为默认文本模型。')}</p></div><Chip color={ready ? 'success' : 'default'} variant="soft">{ready ? t('已配置') : t('未配置')}</Chip></div>
      <div className="mt-6 flex flex-wrap items-center gap-3"><Button onPress={() => setDialog('quick')}><Thunderbolt />{t('OpenRouter 一键配置')}</Button>{catalog.data.providers.some((item) => item.credentialConfigured) && <Button variant="secondary" onPress={() => setDialog('models')}><Plus />{t('添加模型')}</Button>}<a className="text-sm text-accent hover:underline" href="https://openrouter.ai/settings/keys" target="_blank" rel="noreferrer">{t('获取 API 密钥')}</a></div>
    </section>
    <TextModelSettings catalog={catalog.data} loading={catalog.loading} onChanged={catalog.reload} />
    {dialog === 'quick' && <OpenRouterSetupDialog onClose={() => setDialog(null)} onDone={() => { setDialog(null); catalog.reload(); }} />}
    {dialog === 'models' && <AddModelsDialog providers={catalog.data.providers} models={catalog.data.models} onChanged={catalog.reload} onClose={() => setDialog(null)} onSaved={() => { setDialog(null); catalog.reload(); }} onManual={() => setDialog('manual-model')} />}
    {dialog === 'manual-model' && <ModelDialog providers={catalog.data.providers} onClose={() => setDialog(null)} onSaved={() => { setDialog(null); catalog.reload(); }} />}
  </div>;
}

function AdvancedModelsPage({ onBack }: { onBack: () => void }) {
  const catalog = useLoad((signal) => api<Catalog>('/v1/admin/catalog', { signal }), []);
  const [tab, setTab] = useState('providers');
  const [dialog, setDialog] = useState<'quick' | 'provider' | 'models' | 'manual-model' | Profile | 'profile' | null>(null);
  const [modelsProvider, setModelsProvider] = useState<string | undefined>();
  const [providerSettings, setProviderSettings] = useState<Provider | null>(null);
  const [modelSettings, setModelSettings] = useState<Model | null>(null);
  const { busy, run } = useAction();

  const saveSecret = async (provider: Provider) => {
    const secret = await askText({ title: provider.credentialConfigured ? t('轮换“{0}”的密钥', provider.displayName) : t('设置“{0}”的密钥', provider.displayName), label: t('API 密钥'), type: 'password', description: t('只在提交时传输一次，保存后加密存放，界面不会再显示。'), confirmLabel: t('保存密钥') });
    if (!secret) return;
    await run(async () => {
      const idempotencyKey = newKey();
      const body = provider.credentialConfigured ? { newSecret: secret } : { secret };
      await api(`/v1/admin/providers/${provider.providerId}/credentials${provider.credentialConfigured ? '/rotate' : ''}`, { method: 'POST', idempotencyKey, body: { providerId: provider.providerId, ...body, expectedVersion: provider.credentialVersion, idempotencyKey } });
      catalog.reload();
    }, t('密钥已加密保存'));
  };

  // 供应方不能删除（模型和历史调用仍引用它）；停用后路由不再选它的模型。后台从不创建额外请求头，停用/启用时保留空列表。
  const toggleProvider = (provider: Provider) => run(async () => {
    const idempotencyKey = newKey();
    const { credentialConfigured: _configured, ...fields } = provider;
    await api(`/v1/admin/providers/${encodeURIComponent(provider.providerId)}`, { method: 'PUT', idempotencyKey, body: { expectedVersion: provider.version, idempotencyKey, provider: { ...fields, lastProbe: undefined, version: provider.version + 1, enabled: !provider.enabled, extraHeaderSecretRefs: [] } } });
    catalog.reload();
  }, provider.enabled ? t('供应方已停用，档位里不会再选它的模型') : t('供应方已启用'));

  const toggleModel = (model: Model) => run(async () => {
    const idempotencyKey = newKey();
    await api(`/v1/admin/models/${encodeURIComponent(model.modelId)}`, { method: 'PUT', idempotencyKey, body: { expectedVersion: model.version, idempotencyKey, model: { ...model, version: model.version + 1, enabled: !model.enabled } } });
    catalog.reload();
  }, model.enabled ? t('模型已停用，档位里不会再选它') : t('模型已启用'));

  const assign = (task: [string, string, string], modelId: string) => run(async () => {
    await assignTask(catalog.data!, task, modelId || undefined);
    catalog.reload();
  }, t('任务分配已保存'));

  if (catalog.error && !catalog.data) return <ErrorBlock error={catalog.error} onRetry={catalog.reload} />;
  const c = catalog.data;
  const modelName = (id: string) => c?.models.find((model) => model.modelId === id)?.providerModelVersion ?? id;
  const ready = !!c && c.providers.some((provider) => provider.credentialConfigured) && c.models.length > 0 && c.taskAssignments.length >= tasks.length;

  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title={t('高级设置')}
        actions={<Button variant="secondary" onPress={onBack}>{t('文本模型')}</Button>}
      />
      {!c ? <LoadingBlock lines={6} /> : (
        <>
          {!ready && (
            <Notice status="accent" title={t('还没配好模型')}>
              <span className="flex flex-wrap items-center gap-2">{t('填入 OpenRouter 密钥即可一键配好全部 AI；也可以在下面手动接入供应方和模型。')}
                <Button size="sm" onPress={() => setDialog('quick')}><Thunderbolt />{t('OpenRouter 一键配置')}</Button>
              </span>
            </Notice>
          )}
          <Tabs selectedKey={tab} onSelectionChange={(key) => setTab(String(key))}>
            <Tabs.ListContainer className="mb-4 overflow-x-auto">
              <Tabs.List aria-label={t('模型配置')}>
                <Tabs.Tab id="providers">{t('供应方')} <Count n={c.providers.length} /><Tabs.Indicator /></Tabs.Tab>
                <Tabs.Tab id="models">{t('模型')} <Count n={c.models.length} /><Tabs.Indicator /></Tabs.Tab>
                <Tabs.Tab id="profiles">{t('档位')} <Count n={c.profiles.length} /><Tabs.Indicator /></Tabs.Tab>
                <Tabs.Tab id="tasks">{t('任务分配')} <Count n={c.taskAssignments.length} /><Tabs.Indicator /></Tabs.Tab>
              </Tabs.List>
            </Tabs.ListContainer>
            <Tabs.Panel id="providers">
              <Section action={<Button variant="secondary" onPress={() => setDialog('provider')}><Plus />{t('接入供应方')}</Button>} hint={t('从 models.dev 目录里选供应方，只需填密钥；同一个供应方的对话和向量模型共用一个接入。')}>
                <DataTable label={t('供应方')} columns={[t('名称'), t('协议'), t('地址'), t('密钥'), t('并发'), t('状态'), '']} empty={t('还没有供应方。先添加一个，再设置密钥。')} rows={c.providers.map((provider) => [
                  provider.providerId,
                  <span><span className="block font-medium">{provider.displayName}</span><Mono>{provider.providerId}</Mono></span>,
                  protocolLabels[provider.adapter] ?? provider.adapter,
                  <span className="break-all text-sm text-muted">{provider.baseUrl}</span>,
                  provider.credentialConfigured ? <Chip color="success" size="sm" variant="soft">{t('已配置 · v{0}', provider.credentialVersion)}</Chip> : <Chip color="warning" size="sm" variant="soft">{t('未配置')}</Chip>,
                  <span className="tabular-nums">{provider.concurrencyLimit}</span>,
                  <Chip color={provider.enabled ? 'success' : 'default'} size="sm" variant="soft">{provider.enabled ? t('启用') : t('停用')}</Chip>,
                  <span className="inline-flex gap-2">
                    <Button isDisabled={busy} size="sm" variant="tertiary" onPress={() => setProviderSettings(provider)}>{t('编辑')}</Button>
                    <Button isDisabled={busy} size="sm" variant="secondary" onPress={() => saveSecret(provider)}><KeyIcon />{provider.credentialConfigured ? t('轮换') : t('设置密钥')}</Button>
                    {!provider.extraHeaderNames.length && <Button isDisabled={busy} size="sm" variant="tertiary" onPress={() => void toggleProvider(provider)}>{provider.enabled ? t('停用') : t('启用')}</Button>}
                  </span>,
                ])} />
              </Section>
            </Tabs.Panel>
            <Tabs.Panel id="models">
              <Section action={<Button isDisabled={!c.providers.length} variant="secondary" onPress={() => { setModelsProvider(undefined); setDialog('models'); }}><Plus />{t('添加模型')}</Button>} hint={t('从供应方拉取账号可用的模型勾选添加；能力决定它能进入哪个级别的档位。停用的模型不会再被选进档位。')}>
                <DataTable label={t('模型')} columns={[t('模型'), t('供应方'), t('能力'), t('上下文 / 输出'), t('状态'), '']} empty={t('还没有模型。')} rows={c.models.map((model) => [
                  model.modelId,
                  <span><span className="block font-medium">{model.providerModelVersion}</span><Mono>{model.modelId}</Mono></span>,
                  c.providers.find((provider) => provider.providerId === model.providerId)?.displayName ?? model.providerId,
                  <span className="flex flex-wrap gap-1">{model.capabilities.map((cap) => <Chip key={cap} size="sm" variant="soft">{capabilities.find((item) => item.value === cap)?.label ?? extraCapabilityLabels[cap] ?? cap}</Chip>)}</span>,
                  <span className="tabular-nums">{model.maxInputTokens.toLocaleString()} / {model.maxOutputTokens.toLocaleString()}</span>,
                  <Chip color={model.enabled ? 'success' : 'default'} size="sm" variant="soft">{model.enabled ? t('启用') : t('停用')}</Chip>,
                  <span className="inline-flex gap-2"><Button size="sm" variant="tertiary" onPress={() => setModelSettings(model)}>{t('编辑')}</Button><Button isDisabled={busy} size="sm" variant="tertiary" onPress={() => void toggleModel(model)}>{model.enabled ? t('停用') : t('启用')}</Button></span>,
                ])} />
              </Section>
            </Tabs.Panel>
            <Tabs.Panel id="profiles">
              <Section action={<Button isDisabled={!c.models.length} variant="secondary" onPress={() => setDialog('profile')}><Plus />{t('新建档位')}</Button>} hint={t('档位把模型按“快速/准确/视觉/向量/重排”分级并区分用途（访客问答或后台任务）；同一档位里排第一的模型为主，其余是备用。')}>
                <DataTable label={t('档位')} columns={[t('档位'), t('用途'), t('级别'), t('模型（按顺序）'), t('并发'), '']} empty={t('还没有档位。可以点右上角一键生成。')} rows={c.profiles.map((profile) => [
                  profile.profileId,
                  <Mono>{profile.profileId}</Mono>,
                  costClasses[profile.costClass] ?? profile.costClass,
                  <Chip size="sm" variant="soft">{tiers[profile.tier] ?? profile.tier}</Chip>,
                  <span className="text-sm">{profile.orderedModelIds.map(modelName).join(' → ')}</span>,
                  <span className="tabular-nums">{profile.concurrency}</span>,
                  <Button size="sm" variant="tertiary" onPress={() => setDialog(profile)}>{t('编辑')}</Button>,
                ])} />
              </Section>
            </Tabs.Panel>
            <Tabs.Panel id="tasks">
              <Section hint={t('每个 AI 任务默认走对应级别的档位；需要时可以为单个任务指定某个模型。')}>
                <DataTable label={t('任务分配')} columns={[t('任务'), t('默认级别'), t('指定模型'), t('状态')]} empty="" rows={tasks.map((task) => {
                  const current = c.taskAssignments.find((item) => item.taskId === task[0]);
                  // 只列出启用且具备该级别能力的模型（服务端同样会拒绝其他模型）；已指定的旧模型仍保留在列表里。
                  const eligible = c.models.filter((model) => (model.enabled && model.capabilities.includes(tierCapability[task[1]])) || model.modelId === current?.overrideModelId);
                  return [
                    task[0],
                    <span><span className="block">{task[2]}</span><Mono>{task[0]}</Mono></span>,
                    <Chip size="sm" variant="soft">{tiers[task[1]]}</Chip>,
                    <SelectInput aria-label={t('{0}指定模型', task[2])} className="w-56" isDisabled={busy} options={[{ value: '__tier', label: t('按档位') }, ...eligible.map((model) => ({ value: model.modelId, label: model.providerModelVersion }))]} value={current?.overrideModelId ?? '__tier'} onChange={(value) => void assign(task, value === '__tier' ? '' : value)} variant="primary" />,
                    current ? <Chip color="success" size="sm" variant="soft">{t('已分配')}</Chip> : <Chip color="warning" size="sm" variant="soft">{t('未分配')}</Chip>,
                  ];
                })} />
              </Section>
            </Tabs.Panel>
          </Tabs>
        </>
      )}
      {dialog === 'quick' && <OpenRouterSetupDialog onClose={() => setDialog(null)} onDone={() => { setDialog(null); catalog.reload(); }} />}
      {providerSettings && <ProviderSettingsDialog provider={providerSettings} onClose={() => setProviderSettings(null)} onSaved={() => { setProviderSettings(null); catalog.reload(); }} />}
      {modelSettings && <ModelLimitsDialog model={modelSettings} onClose={() => setModelSettings(null)} onSaved={() => { setModelSettings(null); catalog.reload(); }} />}
      {dialog === 'provider' && c && <ConnectProviderDialog existing={c.providers} onClose={() => { setDialog(null); catalog.reload(); }} onConnected={(providerId) => { catalog.reload(); setModelsProvider(providerId); setDialog('models'); }} />}
      {dialog === 'models' && c && <AddModelsDialog initialProviderId={modelsProvider} models={c.models} providers={c.providers} onChanged={catalog.reload} onClose={() => setDialog(null)} onManual={() => setDialog('manual-model')} onSaved={() => { setDialog(null); catalog.reload(); setTab('models'); }} />}
      {dialog === 'manual-model' && c && <ModelDialog providers={c.providers} onClose={() => setDialog(null)} onSaved={() => { setDialog(null); catalog.reload(); setTab('models'); }} />}
      {(dialog === 'profile' || (dialog && typeof dialog === 'object')) && c && (
        <ProfileDialog models={c.models} profile={typeof dialog === 'object' ? dialog : null} onClose={() => setDialog(null)} onSaved={() => { setDialog(null); catalog.reload(); }} />
      )}
    </div>
  );
}

function Count({ n }: { n: number }) {
  return <span className="ms-1.5 rounded-full bg-default px-1.5 text-xs tabular-nums text-muted">{n}</span>;
}

function Section({ hint, action, children }: { hint: string; action?: ReactNode; children: ReactNode }) {
  return (
    <div className="flex flex-col gap-4">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <p className="max-w-3xl text-sm text-muted">{hint}</p>
        {action}
      </div>
      {children}
    </div>
  );
}

function DataTable({ label, columns, rows, empty }: { label: string; columns: string[]; rows: (string | ReactNode)[][]; empty: string }) {
  return (
    <Table>
      <Table.ScrollContainer>
        <Table.Content aria-label={label} className="min-w-[640px]">
          <Table.Header>
            {columns.map((column, index) => <Table.Column key={index} isRowHeader={index === 0} className={index === columns.length - 1 && !column ? 'text-end' : undefined}>{column}</Table.Column>)}
          </Table.Header>
          <Table.Body renderEmptyState={() => <p className="py-8 text-center text-sm text-muted">{empty}</p>}>
            {rows.map(([id, ...cells]) => (
              <Table.Row key={String(id)} id={String(id)}>
                {cells.map((cell, index) => <Table.Cell key={index} className={index === cells.length - 1 && !columns[index] ? 'text-end' : undefined}>{cell}</Table.Cell>)}
              </Table.Row>
            ))}
          </Table.Body>
        </Table.Content>
      </Table.ScrollContainer>
    </Table>
  );
}

function Dialog({ title, onClose, onSubmit, busy, submitLabel, children }: { title: string; onClose: () => void; onSubmit: () => void; busy: boolean; submitLabel: string; children: ReactNode }) {
  return (
    <Modal.Backdrop isOpen onOpenChange={(open) => { if (!open) onClose(); }}>
      <Modal.Container scroll="outside" size="lg">
        <Modal.Dialog>
          <Modal.CloseTrigger aria-label={t('关闭')} />
          <Modal.Header><Modal.Heading>{title}</Modal.Heading></Modal.Header>
          <Form className="flex flex-col" onSubmit={(event) => { event.preventDefault(); onSubmit(); }}>
            <Modal.Body className="flex flex-col gap-4">{children}</Modal.Body>
            <Modal.Footer>
              <Button variant="tertiary" onPress={onClose}>{t('取消')}</Button>
              <Button isPending={busy} type="submit">{submitLabel}</Button>
            </Modal.Footer>
          </Form>
        </Modal.Dialog>
      </Modal.Container>
    </Modal.Backdrop>
  );
}

function ModelDialog({ providers, onClose, onSaved }: { providers: Provider[]; onClose: () => void; onSaved: () => void }) {
  const [form, setForm] = useState({ modelId: '', providerId: providers[0]?.providerId ?? '', providerModelVersion: '', capabilities: ['chat'] as string[], dimension: 0, tokenizer: tokenizers[0].value, maxInputTokens: 128000, maxOutputTokens: 4096 });
  const { busy, run } = useAction();
  const submit = async () => {
    const done = await run(async () => {
      const idempotencyKey = newKey();
      await api(`/v1/admin/models/${form.modelId}`, {
        method: 'PUT', idempotencyKey, body: {
          expectedVersion: 0, idempotencyKey,
          model: {
            modelId: form.modelId, version: 1, providerId: form.providerId, providerModelVersion: form.providerModelVersion, capabilities: form.capabilities, dimension: form.dimension,
            preprocessorVersion: form.capabilities.includes('embedding') ? form.tokenizer : 'none', maxInputTokens: form.maxInputTokens, maxOutputTokens: form.maxOutputTokens, catalogOrigin: 'manual', manualOverride: true, enabled: true,
          },
        },
      });
      return true;
    }, t('模型已添加'));
    if (done) onSaved();
  };
  return (
    <Dialog busy={busy} submitLabel={t('添加')} title={t('手动添加模型')} onClose={onClose} onSubmit={() => void submit()}>
      <FormGrid>
        <TextInput isRequired description={t('网关内部使用的 ID。')} label={t('模型 ID')} pattern={idPattern} placeholder="gpt-main" value={form.modelId} onChange={(modelId) => setForm({ ...form, modelId })} />
        <SelectInput isRequired label={t('供应方')} options={providers.map((provider) => ({ value: provider.providerId, label: provider.displayName }))} value={form.providerId} onChange={(providerId) => setForm({ ...form, providerId })} />
      </FormGrid>
      <TextInput isRequired description={t('调用时传给供应方的模型名。')} label={t('供应方模型名')} value={form.providerModelVersion} onChange={(providerModelVersion) => setForm({ ...form, providerModelVersion })} />
      <CheckGroupInput label={t('能力')} options={capabilities} value={form.capabilities} onChange={(value) => setForm({ ...form, capabilities: value })} />
      <FormGrid>
        <NumberInput label={t('上下文窗口（词元）')} minValue={1} value={form.maxInputTokens} onChange={(maxInputTokens) => setForm({ ...form, maxInputTokens })} />
        <NumberInput label={t('最大输出（词元）')} minValue={1} value={form.maxOutputTokens} onChange={(maxOutputTokens) => setForm({ ...form, maxOutputTokens })} />
      </FormGrid>
      {form.capabilities.includes('embedding') && (
        <FormGrid>
          <NumberInput description={t('向量模型的输出维度。')} label={t('向量维度')} minValue={0} value={form.dimension} onChange={(dimension) => setForm({ ...form, dimension })} />
          <SelectInput description={t('知识库用它估算分块的词元数。')} label={t('分词器')} options={tokenizers} value={form.tokenizer} onChange={(tokenizer) => setForm({ ...form, tokenizer })} />
        </FormGrid>
      )}
    </Dialog>
  );
}

function ProviderSettingsDialog({ provider, onClose, onSaved }: { provider: Provider; onClose: () => void; onSaved: () => void }) {
  const [form, setForm] = useState({
    concurrencyLimit: provider.concurrencyLimit, connectTimeoutMs: provider.connectTimeoutMs,
    requestTimeoutMs: provider.requestTimeoutMs, streamIdleTimeoutMs: provider.streamIdleTimeoutMs,
  });
  const { busy, run } = useAction();
  const save = async () => {
    const done = await run(async () => {
      const { credentialConfigured: _configured, ...fields } = provider;
      const idempotencyKey = newKey();
      await api(`/v1/admin/providers/${encodeURIComponent(provider.providerId)}`, {
        method: 'PUT', idempotencyKey, body: {
          expectedVersion: provider.version, idempotencyKey, provider: {
            ...fields, ...form, version: provider.version + 1, lastProbe: undefined, extraHeaderNames: [], extraHeaderSecretRefs: [],
          },
        },
      });
      return true;
    }, t('模型设置已保存'));
    if (done) onSaved();
  };
  return <Dialog busy={busy} submitLabel={t('保存')} title={provider.displayName} onClose={onClose} onSubmit={() => void save()}>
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
              {models.find((model) => model.modelId === id)?.enabled === false && <Chip color="warning" size="sm" variant="soft">{t('已停用')}</Chip>}
              <Button isIconOnly aria-label={t('上移')} isDisabled={index === 0} size="sm" variant="ghost" onPress={() => move(index, -1)}><ArrowUp /></Button>
              <Button isIconOnly aria-label={t('下移')} isDisabled={index === form.modelIds.length - 1} size="sm" variant="ghost" onPress={() => move(index, 1)}><ArrowDown /></Button>
              <Button isIconOnly aria-label={t('移除')} size="sm" variant="ghost" onPress={() => setForm({ ...form, modelIds: form.modelIds.filter((item) => item !== id) })}><Xmark /></Button>
            </li>
          ))}
        </ol>
        {remaining.length > 0 && (
          <div className="flex flex-wrap gap-1.5">
            {remaining.map((model) => <Button key={model.modelId} size="sm" variant="tertiary" onPress={() => setForm({ ...form, modelIds: [...form.modelIds, model.modelId] })}><Plus />{model.providerModelVersion}</Button>)}
          </div>
        )}
      </div>
      <NumberInput className="max-w-48" description={t('同时进行的调用数。')} label={t('并发')} minValue={0} value={form.concurrency} onChange={(concurrency) => setForm({ ...form, concurrency })} />
    </Dialog>
  );
}
