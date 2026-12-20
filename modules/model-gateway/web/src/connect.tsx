import { Button, CheckboxInput, Heading, HStack, List, ListItem, Text, Token, VStack } from '@ui/kit';
import { PageDialog } from '@ui';
// 供应方接入与模型获取，参照 opencode（MIT，https://github.com/anomalyco/opencode）的做法：
// 先从 models.dev 目录里选供应方、只填密钥；再从供应方拉取账号可用的模型勾选添加。未复制其源码。
import { ArrowLeftRegular as ArrowLeft } from '@fluentui/react-icons';
import { api, ErrorBlock, FormGrid, LoadingBlock, newKey, Notice, NumberInput, SelectInput, TextInput, useAction, useLoad, t } from '@ui';
import { useMemo, useState, type ReactNode } from 'react';
import { ensureDefaultTextModel } from './quick';

export type CatalogProvider = { catalogId: string; name: string; baseUrl: string; adapter: string; keyNames: string[]; modelCount: number; popular: number };
type AvailableModel = { providerModelId: string; name: string; capabilities: string[]; contextWindow?: number; maxOutputTokens?: number; inCatalog: boolean; listedByProvider: boolean };
type Discovery = { listed: boolean; listProblem?: string; catalogId?: string; models: AvailableModel[] };
type ExistingProvider = { providerId: string; displayName: string; credentialConfigured: boolean };
type ExistingModel = { modelId: string; version: number; providerId: string; providerModelVersion: string; capabilities: string[]; maxInputTokens: number; maxOutputTokens: number } & Record<string, unknown>;

export const protocolLabels: Record<string, string> = {
  openai_chat: t('OpenAI 兼容（对话与向量）'), anthropic_messages: 'Anthropic', gemini: 'Gemini',
  openai_embeddings: t('OpenAI 兼容（仅向量，旧）'), gemini_embeddings: t('Gemini 向量（旧）'), rerank: t('重排序接口'),
};
// 目录里是英文名；国内常用的几家给中文名，也让“百炼”“硅基流动”这类搜索能命中。
const chineseNames: Record<string, string> = {
  'alibaba-cn': t('阿里云百炼'), alibaba: t('阿里云百炼（国际）'), 'moonshotai-cn': t('月之暗面 Kimi'), moonshotai: t('月之暗面 Kimi（国际）'), zhipuai: t('智谱 AI'), zai: t('智谱 Z.AI（国际）'),
  'siliconflow-cn': t('硅基流动'), siliconflow: t('硅基流动（国际）'), volcengine: t('火山方舟（豆包）'), deepseek: t('DeepSeek 深度求索'),
};
const displayName = (item: CatalogProvider) => chineseNames[item.catalogId] ?? item.name;
const capabilityLabels: Record<string, string> = { chat: t('对话'), vision: t('视觉'), embedding: t('向量'), rerank: t('重排'), reasoning: t('推理') };
const tokenizers = [
  { value: 'none;tiktoken-go@v0.7.0;cl100k_base', label: 'cl100k_base' },
  { value: 'none;tiktoken-go@v0.7.0;o200k_base', label: 'o200k_base' },
];
const idChars = /[^A-Za-z0-9._:-]+/g;
export function makeModelId(providerId: string, remoteId: string, taken: Set<string>): string {
  const base = remoteId.replace(idChars, '-').replace(/^-+|-+$/g, '') || 'model';
  const short = base.slice(0, 128);
  if (!taken.has(short)) return short;
  const named = `${providerId.slice(0, 48)}.${base.slice(0, 70)}`;
  let id = named;
  for (let n = 2; taken.has(id); n++) id = `${named}-${n}`;
  return id;
}
const fmtTokens = (value?: number) => !value ? '' : value >= 1_000_000 ? `${+(value / 1_000_000).toFixed(1)}M` : value >= 1000 ? `${Math.round(value / 1000)}K` : String(value);
const hostOf = (url: string) => { try { return new URL(url).host; } catch { return url; } };

function Shell({ title, onClose, children, footer, onSubmit }: { title: string; onClose: () => void; children: ReactNode; footer: ReactNode; onSubmit?: () => void }) {
  return (
    <PageDialog title={title} onClose={onClose} width="min(44rem, 94vw)" isForm={!!onSubmit}>
      <form className="min-h-0" onSubmit={(event) => { event.preventDefault(); onSubmit?.(); }}>
        <VStack gap={4}>
          {children}
          <HStack hAlign="end" wrap="wrap" gap={2}>{footer}</HStack>
        </VStack>
      </form>
    </PageDialog>
  );
}

function SearchField({ value, onChange, placeholder }: { value: string; onChange: (value: string) => void; placeholder: string }) {
  return <TextInput aria-label={placeholder} type="search" placeholder={placeholder} value={value} onChange={onChange} />;
}

// 先保存连接和密钥，再进入该供应方详情。
export function ConnectProviderDialog({ existing, onClose, onConnected }: { existing: ExistingProvider[]; onClose: () => void; onConnected: (providerId: string) => void }) {
  const directory = useLoad((signal) => api<{ providers: CatalogProvider[] }>('/v1/admin/provider-catalog', { signal }).then((result) => result.providers), []);
  const [query, setQuery] = useState('');
  const [picked, setPicked] = useState<CatalogProvider | 'custom' | null>(null);
  const [form, setForm] = useState({ providerId: '', displayName: '', adapter: 'openai_chat', baseUrl: 'https://', secret: '' });
  // 供应方建好但密钥没存上时，重试只补存密钥，不再重复创建。
  const [created, setCreated] = useState('');
  const { busy, run } = useAction();

  const choose = (item: CatalogProvider | 'custom') => {
    setPicked(item);
    if (item === 'custom') { setForm({ providerId: '', displayName: '', adapter: 'openai_chat', baseUrl: 'https://', secret: '' }); return; }
    // 同一目录供应方接第二个账号时自动加序号，避免 ID 冲突。
    const base = item.catalogId.replace(idChars, '-');
    let providerId = base;
    for (let n = 2; existing.some((provider) => provider.providerId === providerId); n++) providerId = `${base}-${n}`;
    setForm({ providerId, displayName: displayName(item), adapter: item.adapter, baseUrl: item.baseUrl, secret: '' });
  };

  const list = useMemo(() => {
    const keyword = query.trim().toLowerCase();
    const all = directory.data ?? [];
    const matched = keyword ? all.filter((item) => `${displayName(item)} ${item.name} ${item.catalogId} ${item.baseUrl}`.toLowerCase().includes(keyword)) : all;
    return { popular: keyword ? [] : matched.filter((item) => item.popular > 0), rest: keyword ? matched : matched.filter((item) => item.popular === 0) };
  }, [directory.data, query]);

  const submit = async () => {
    if (!form.secret.trim()) return;
    const done = await run(async () => {
      let key = newKey();
      if (created !== form.providerId) await api(`/v1/admin/providers/${form.providerId}`, {
        method: 'PUT', idempotencyKey: key, body: {
          expectedVersion: 0, idempotencyKey: key, provider: {
            providerId: form.providerId, version: 1, adapter: form.adapter, baseUrl: form.baseUrl.trim().replace(/\/+$/, ''), enabled: true, credentialVersion: 0, connectTimeoutMs: 5000, requestTimeoutMs: 180000,
            displayName: form.displayName || form.providerId, extraHeaderNames: [], extraHeaderSecretRefs: [], concurrencyLimit: 32, streamIdleTimeoutMs: 30000,
          },
        },
      });
      setCreated(form.providerId);
      key = newKey();
      await api(`/v1/admin/providers/${form.providerId}/credentials`, { method: 'POST', idempotencyKey: key, body: { providerId: form.providerId, secret: form.secret.trim(), expectedVersion: 0, idempotencyKey: key } });
      return true;
    }, t('供应方已接入'));
    if (done) onConnected(form.providerId);
  };

  if (!picked) {
    return (
      <Shell footer={<Button label={t('取消')} onClick={onClose} />} title={t('接入供应方')} onClose={onClose}>
        <SearchField placeholder={t('搜索供应方，如 百炼、DeepSeek、OpenRouter')} value={query} onChange={setQuery} />
        {directory.error ? <ErrorBlock error={directory.error} onRetry={directory.reload} /> : !directory.data ? <LoadingBlock lines={4} /> : (
          <div className="-mx-1 max-h-[55dvh] overflow-y-auto px-1">
            {list.popular.length > 0 && <Group items={list.popular} label={t('常用')} onPick={choose} />}
            <Group items={list.rest} label={query ? t('找到 {0} 个', list.rest.length) : t('全部')} onPick={choose} />
          </div>
        )}
        <Button label={t('自定义供应方')} variant="secondary" onClick={() => choose('custom')} />
      </Shell>
    );
  }

  const keyHint = picked !== 'custom' && picked.keyNames.length ? t('通常叫 {0}。', picked.keyNames.join(' / ')) : '';
  return (
    <Shell
      footer={<><Button label={t('重新选择')} variant="ghost" onClick={() => setPicked(null)} icon={<ArrowLeft className="rtl:-scale-x-100" />} isDisabled={busy || !!created} /><Button label={t('接入')} type="submit" variant="primary" isLoading={busy} /></>}
      title={picked === 'custom' ? t('自定义供应方') : t('接入 {0}', displayName(picked))}
      onClose={() => { if (!busy) onClose(); }}
      onSubmit={() => void submit()}
    >
      <FormGrid>
        <TextInput isRequired description={t('字母、数字和 . _ : -，之后不能改。')} isReadOnly={!!created && created === form.providerId} label={t('供应方 ID')} pattern="[A-Za-z0-9._:-]+" value={form.providerId} onChange={(providerId) => setForm({ ...form, providerId })} />
        <TextInput label={t('显示名')} value={form.displayName} onChange={(displayName) => setForm({ ...form, displayName })} />
      </FormGrid>
      <SelectInput label={t('协议')} options={['openai_chat', 'anthropic_messages', 'gemini'].map((value) => ({ value, label: protocolLabels[value] }))} value={form.adapter} onChange={(adapter) => setForm({ ...form, adapter })} />
      <TextInput isRequired description={t('接口根地址；从目录选的一般不用改。')} label={t('地址')} type="url" value={form.baseUrl} onChange={(baseUrl) => setForm({ ...form, baseUrl: baseUrl.replace(/^https?:\/\/(?=https?:\/\/)/i, '') })} />
      <TextInput isRequired autoComplete="off" description={keyHint || undefined} label={t('API 密钥')} type="password" value={form.secret} onChange={(secret) => setForm({ ...form, secret })} />
    </Shell>
  );
}

function Group({ label, items, onPick }: { label: string; items: CatalogProvider[]; onPick: (item: CatalogProvider) => void }) {
  if (!items.length) return null;
  return (
    <VStack gap={2} className="pb-3">
      <Heading level={6}>{label}</Heading>
      <List aria-label={label} density="compact">
        {items.map((item) => (
          <ListItem key={item.catalogId} label={displayName(item)} description={hostOf(item.baseUrl)}
            endContent={<Text color="secondary">{t('{0} 个模型', item.modelCount)}</Text>} onClick={() => onPick(item)} />
        ))}
      </List>
    </VStack>
  );
}

type Choice = { capabilities: string[]; dimension: number; tokenizer: string };

// 拉取供应方账号里可用的模型，勾选后批量添加；向量模型需要填维度。
export function AddModelsDialog({ provider, models, onClose, onSaved, onChanged, onManual }: {
  provider: ExistingProvider; models: ExistingModel[]; onClose: () => void; onSaved: () => void; onChanged: () => void; onManual: () => void;
}) {
  const { providerId } = provider;
  const discovery = useLoad((signal) => api<Discovery>(`/v1/admin/providers/${encodeURIComponent(providerId)}/available-models`, { signal }), [providerId]);
  const [query, setQuery] = useState('');
  const [showUnlisted, setShowUnlisted] = useState(false);
  const [chosen, setChosen] = useState(() => new Map<string, Choice>());
  const { busy, run } = useAction();

  const added = new Set(models.filter((model) => model.providerId === providerId).map((model) => model.providerModelVersion));
  const all = discovery.data?.models ?? [];
  const unlistedCount = discovery.data?.listed ? all.filter((model) => !model.listedByProvider).length : 0;
  const keyword = query.trim().toLowerCase();
  const visible = all.filter((model) => (showUnlisted || !discovery.data?.listed || model.listedByProvider) && (!keyword || `${model.name} ${model.providerModelId}`.toLowerCase().includes(keyword)));
  const picked = [...chosen.keys()].filter((id) => !added.has(id));
  // 上下文长度跟随供应方/目录给出的最大值：已添加的模型对不上时提示一键更新（向量模型的输出上限不动）。
  const outdated = models.filter((model) => model.providerId === providerId).flatMap((model) => {
    const found = all.find((item) => item.providerModelId === model.providerModelVersion);
    if (!found?.contextWindow) return [];
    const output = model.capabilities.includes('embedding') ? model.maxOutputTokens : found.maxOutputTokens ?? model.maxOutputTokens;
    return found.contextWindow !== model.maxInputTokens || output !== model.maxOutputTokens ? [{ model, input: found.contextWindow, output }] : [];
  });
  const syncLimits = () => run(async () => {
    for (const item of outdated) {
      const key = newKey();
      await api(`/v1/admin/models/${encodeURIComponent(item.model.modelId)}`, { method: 'PUT', idempotencyKey: key, body: { expectedVersion: item.model.version, idempotencyKey: key, model: { ...item.model, version: item.model.version + 1, maxInputTokens: item.input, maxOutputTokens: item.output } } });
    }
    onChanged();
  }, t('已更新 {0} 个模型的上下文长度', outdated.length));

  const toggle = (model: AvailableModel, on: boolean) => setChosen((current) => {
    const next = new Map(current);
    if (on) next.set(model.providerModelId, { capabilities: model.capabilities, dimension: 1024, tokenizer: tokenizers[0].value });
    else next.delete(model.providerModelId);
    return next;
  });

  const submit = async () => {
    if (!picked.length) return;
    const done = await run(async () => {
      const taken = new Set(models.map((model) => model.modelId));
      let firstChatModelId = '';
      // 上次中途失败时已加上的模型跳过，不再重复提交。
      for (const id of picked) {
        const model = all.find((item) => item.providerModelId === id)!;
        const choice = chosen.get(id)!;
        const embedding = choice.capabilities.includes('embedding');
        const modelId = makeModelId(providerId, id, taken);
        taken.add(modelId);
        if (!firstChatModelId && choice.capabilities.includes('chat')) firstChatModelId = modelId;
        const key = newKey();
        await api(`/v1/admin/models/${encodeURIComponent(modelId)}`, {
          method: 'PUT', idempotencyKey: key, body: {
            expectedVersion: 0, idempotencyKey: key, model: {
              modelId, version: 1, providerId, providerModelVersion: id, capabilities: choice.capabilities, dimension: embedding ? choice.dimension : 0,
              preprocessorVersion: embedding ? choice.tokenizer : 'none', maxInputTokens: model.contextWindow ?? (embedding ? 8192 : 32768), maxOutputTokens: embedding ? 0 : model.maxOutputTokens ?? 8192,
              catalogOrigin: 'manual', manualOverride: true, enabled: true,
            },
          },
        });
      }
      if (firstChatModelId) await ensureDefaultTextModel(firstChatModelId);
      return true;
    }, t('已添加 {0} 个模型', picked.length));
    if (done) onSaved();
    else onChanged();
  };

  return (
    <Shell
      footer={<><Button label={t('手动添加')} variant="ghost" isDisabled={busy} onClick={onManual} /><Button label={picked.length ? t('添加 {0} 个模型', picked.length) : t('添加')} isDisabled={!picked.length} type="submit" variant="primary" isLoading={busy} /></>}
      title={t('同步模型')}
      onClose={() => { if (!busy) onClose(); }}
      onSubmit={() => void submit()}
    >
      <Text color="secondary">{provider.displayName}</Text>
      {outdated.length > 0 && (
        <Notice status="accent" title={t('{0} 个已添加模型的上下文长度和最新数据不一致', outdated.length)}>
          <HStack gap={2} align="center" wrap="wrap">
            <Text>{outdated.map((item) => t('{0}：{1} → {2}', item.model.providerModelVersion, fmtTokens(item.model.maxInputTokens), fmtTokens(item.input))).join(t('；'))}</Text>
            <Button label={t('全部更新')} size="sm" variant="secondary" onClick={() => void syncLimits()} isLoading={busy} />
          </HStack>
        </Notice>
      )}
      <SearchField placeholder={t('搜索模型')} value={query} onChange={setQuery} />
      {discovery.error ? <ErrorBlock error={discovery.error} onRetry={discovery.reload} /> : !discovery.data ? <LoadingBlock lines={5} /> : (
        <>
          {discovery.data.listed ? (
            <HStack gap={2} align="center" wrap="wrap">
              <Text color="secondary">{t('以下是这个账号当前能用的模型{0}。', discovery.data.catalogId ? t('，名称、上下文和能力来自 models.dev 目录') : '')}</Text>
              {unlistedCount > 0 && <Button variant="ghost" size="sm" label={showUnlisted ? t('只看账号可用的') : t('还有 {0} 个目录里有、账号列表里没有的', unlistedCount)} onClick={() => setShowUnlisted(!showUnlisted)} />}
            </HStack>
          ) : (
            <Notice status="warning" title={t('没拿到供应方的模型列表')}>{t('{0}。下面是目录里这家供应方的模型，账号不一定都能用；也可以手动添加。', discovery.data.listProblem ?? t('供应方没有返回列表'))}</Notice>
          )}
          <div className="-mx-1 max-h-[45dvh] overflow-y-auto px-1">
            {!visible.length ? <Text as="p" color="secondary" justify="center">{t('没有匹配的模型。')}</Text> : (
              <List aria-label={t('模型')} hasDividers>
                {visible.map((model) => {
                  const exists = added.has(model.providerModelId);
                  const choice = chosen.get(model.providerModelId);
                  return (
                    <ListItem key={model.providerModelId}
                      label={<CheckboxInput label={model.name} description={model.name === model.providerModelId ? undefined : model.providerModelId}
                        isDisabled={exists || busy} value={exists || !!choice} onChange={(checked) => toggle(model, checked)} />}
                      description={<VStack gap={2} className="ps-7">
                        <HStack gap={1} align="center" wrap="wrap">
                          {model.capabilities.map((cap) => <Token label={capabilityLabels[cap] ?? cap} key={cap} size="sm" />)}
                          {model.contextWindow ? <Text type="supporting">{t('上下文 {0}', fmtTokens(model.contextWindow))}</Text> : null}
                          {exists && <Token label={t('已添加')} color="green" size="sm" />}
                          {discovery.data!.listed && !model.listedByProvider && <Token label={t('账号列表里没有')} color="orange" size="sm" />}
                        </HStack>
                        {choice?.capabilities.includes('embedding') && !exists && (
                          <FormGrid>
                            <NumberInput description={t('向量维度，见供应方文档。')} label={t('维度')} minValue={1} value={choice.dimension} isDisabled={busy}
                              onChange={(dimension) => setChosen((previous) => new Map(previous).set(model.providerModelId, { ...choice, dimension }))} />
                            <SelectInput label={t('分词器')} options={tokenizers} value={choice.tokenizer} isDisabled={busy}
                              onChange={(tokenizer) => setChosen((previous) => new Map(previous).set(model.providerModelId, { ...choice, tokenizer }))} />
                          </FormGrid>
                        )}
                      </VStack>} />
                  );
                })}
              </List>
            )}
          </div>
        </>
      )}
    </Shell>
  );
}
