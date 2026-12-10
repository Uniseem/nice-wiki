import { Button } from '@astryxdesign/core/Button';
import { HStack, VStack } from '@astryxdesign/core/Layout';
import { List, ListItem } from '@astryxdesign/core/List';
import { Switch } from '@astryxdesign/core/Switch';
import { Heading, Text } from '@astryxdesign/core/Text';
import { Divider } from '@astryxdesign/core/Divider';
import { Token } from '@astryxdesign/core/Token';
import { ArrowRotateRight, Key as KeyIcon, PlugConnection, Plus } from '@gravity-ui/icons';
import { useEffect, useState, type ReactNode } from 'react';
import { api, fmtDateTime, newKey, Notice, PageDialog, SelectInput, TextInput, useAction, t } from '@ui';
import { protocolLabels } from './connect';
import { providerKeyName, type ProviderKey } from './credentials';
import type { components } from './gen/api.gen';

export type Provider = components['schemas']['ProviderSummary'];
type Probe = components['schemas']['ConnectionProbeSummary'];

export async function saveProvider(provider: Provider, fields: Partial<Provider>) {
  const { credentialConfigured: _configured, lastProbe: _probe, ...current } = provider;
  const idempotencyKey = newKey();
  await api(`/v1/admin/providers/${encodeURIComponent(provider.providerId)}`, {
    method: 'PUT', idempotencyKey, body: { expectedVersion: provider.version, idempotencyKey, provider: {
      ...current, ...fields, version: provider.version + 1, extraHeaderNames: [], extraHeaderSecretRefs: [],
    } },
  });
}

type ConnectedModel = { modelId: string; providerModelVersion: string; version: number; enabled: boolean; capabilities: string[] };

export function ProviderSidebar({
  providers, selected, section, onSelect, onSection, onAdd, onQuick,
}: {
  providers: Provider[]; selected?: string; section: string;
  onSelect: (id: string) => void; onSection: (id: 'text' | 'profiles') => void; onAdd: () => void; onQuick: () => void;
}) {
  const [query, setQuery] = useState('');
  const keyword = query.trim().toLowerCase();
  const filtered = [...providers]
    .filter((item) => `${item.displayName} ${item.providerId} ${item.baseUrl}`.toLowerCase().includes(keyword))
    .sort((a, b) => Number(b.enabled) - Number(a.enabled) || a.displayName.localeCompare(b.displayName));
  return <VStack as="nav" aria-label={t('模型接入')} className="h-full min-h-0">
    <VStack gap={3} padding={4} className="shrink-0">
      <HStack align="center" hAlign="between" gap={2}>
        <Heading level={5}>{t('供应方')}</Heading>
        <Button label={t('接入供应方')} isIconOnly size="sm" variant="secondary" icon={<Plus />} onClick={onAdd} />
      </HStack>
      <TextInput aria-label={t('搜索已接入的供应方')} placeholder={t('搜索已接入的供应方')} type="search" value={query} onChange={setQuery} />
    </VStack>
    <VStack isScrollable paddingInline={3} className="min-h-0 flex-1 max-sm:max-h-40">
      {filtered.length ? (
        <List aria-label={t('供应方')} density="compact">
          {filtered.map((item) => (
            <ListItem key={item.providerId} label={item.displayName}
              startContent={<PlugConnection className="size-4" />} isSelected={section === 'providers' && item.providerId === selected}
              onClick={() => onSelect(item.providerId)}
              endContent={!item.enabled && <Token label={t('已停用')} size="sm" />} />
          ))}
        </List>
      ) : query && <Text color="secondary">{t('没有匹配的供应方')}</Text>}
    </VStack>
    <Divider />
    <VStack padding={3} className="shrink-0">
      <List density="compact" aria-label={t('模型配置')}>
        <ListItem label={t('默认模型')} isSelected={section === 'text'} onClick={() => onSection('text')} />
        <ListItem label={t('高级设置')} isSelected={section === 'advanced'} onClick={() => onSection('profiles')} />
        <ListItem label={t('OpenRouter 一键配置')} onClick={onQuick} />
      </List>
    </VStack>
  </VStack>;
}

export function ProviderDetail({
  provider, models, busy, onSync, onManual, onKey, onEdit, onToggle, onAddress, onTest, renderModels,
}: {
  provider: Provider; models: ConnectedModel[]; busy: boolean;
  onSync: () => void; onManual: () => void; onKey?: () => void; onEdit: () => void; onToggle: () => void;
  onAddress: (baseUrl: string) => Promise<boolean | undefined>; onTest?: () => void;
  renderModels: (query: string) => ReactNode;
}) {
  const [base, setBase] = useState(provider.baseUrl);
  const [query, setQuery] = useState('');
  useEffect(() => setBase(provider.baseUrl), [provider.baseUrl]);
  const address = base.trim().replace(/\/+$/, '');
  return <VStack className="h-full min-h-0">
    <HStack gap={3} align="center" hAlign="between" paddingInline={6} paddingBlock={4} className="shrink-0">
      <VStack gap={1} className="min-w-0">
        <Heading level={3}>{provider.displayName}</Heading>
        <Text type="supporting">{protocolLabels[provider.adapter]}</Text>
      </VStack>
      <Switch label={t('启用供应方')} value={provider.enabled} isDisabled={busy} onChange={onToggle} />
    </HStack>
    <Divider />
    <VStack isScrollable gap={5} padding={6} className="min-h-0 flex-1">
      <VStack gap={4} className="w-full max-w-4xl">
        <HStack align="center" hAlign="between" gap={3} wrap="wrap">
          <HStack align="center" gap={2}>
            <KeyIcon className="size-4" />
            <Text>{t('API 密钥')}</Text>
            <Text color="secondary">{provider.credentialConfigured ? t('已配置') : t('未配置')}</Text>
          </HStack>
          <HStack gap={2} wrap="wrap">
            {onKey && <Button label={t('管理密钥')} variant="secondary" onClick={onKey} isDisabled={busy} />}
            {onTest && <Button label={t('测试连接')} variant="secondary" onClick={onTest}
              isDisabled={busy || !provider.enabled || !provider.credentialConfigured || !models.some(canProbe)} />}
          </HStack>
        </HStack>
        {provider.lastProbe && <LatestProbe provider={provider} models={models} probe={provider.lastProbe} />}
        <HStack as="form" align="end" gap={2} wrap="wrap" onSubmit={(event: React.FormEvent) => {
          event.preventDefault();
          if (!busy && address && address !== provider.baseUrl) {
            void onAddress(address).then((saved) => { if (saved) setBase(address); });
          }
        }}>
          <VStack className="min-w-48 flex-1">
            <TextInput label={t('API 地址')} type="url" isRequired maxLength={2048} value={base} onChange={setBase} isDisabled={busy} />
          </VStack>
          {address !== provider.baseUrl && <Button label={t('保存')} type="submit" variant="primary" isDisabled={busy || !address} />}
          <Button label={t('连接设置')} type="button" variant="secondary" onClick={onEdit} isDisabled={busy} />
        </HStack>
      </VStack>
      <Divider />
      <VStack gap={3} as="section">
        <HStack align="center" hAlign="between" gap={2} wrap="wrap">
          <Heading level={5}>{t('已添加的模型')}</Heading>
          <HStack gap={2}>
            <Button label={t('手动添加')} variant="secondary" size="sm" icon={<Plus />} onClick={onManual} isDisabled={busy} />
            <Button label={t('同步模型')} variant="secondary" size="sm" icon={<ArrowRotateRight />} onClick={onSync} isDisabled={busy || !provider.credentialConfigured} />
          </HStack>
        </HStack>
        {models.length > 0 && <TextInput aria-label={t('搜索模型')} placeholder={t('搜索模型')} type="search" value={query} onChange={setQuery} />}
        {renderModels(query)}
      </VStack>
    </VStack>
  </VStack>;
}

export const canProbe = (model: ConnectedModel) => model.enabled && model.capabilities.some((capability) => ['chat', 'embedding', 'rerank', 'decision', 'translation'].includes(capability));

function probeDetail(probe: Probe): string {
  if (probe.invocation.state === 'succeeded') return probe.latencyMs === undefined
    ? t('连接正常') : t('正常，{0} 毫秒', probe.latencyMs);
  if (probe.httpStatus) return [`HTTP ${probe.httpStatus}`, probe.providerMessage || probe.failureCode].filter(Boolean).join(' · ');
  return probe.providerMessage || probe.failureCode || t('连接测试未通过');
}

const terminal = ['succeeded', 'failed', 'cancelled', 'charge_unknown', 'reconciled'];

function LatestProbe({ provider, models, probe }: { provider: Provider; models: ConnectedModel[]; probe: Probe }) {
  if (!terminal.includes(probe.invocation.state)) return <Text color="secondary">{t('正在测试连接…')}</Text>;
  const model = models.find((entry) => entry.modelId === probe.modelId);
  const current = probe.providerVersion === provider.version && probe.modelVersion === model?.version;
  if (!current) return null;
  return <HStack gap={2} align="center" wrap="wrap">
    <Text color="secondary">{t('最近测试')}</Text>
    <Text color="secondary">{probeDetail(probe)}</Text>
    <Text color="secondary">{model.providerModelVersion} · {fmtDateTime(probe.createdAt)}</Text>
  </HStack>;
}

export function ConnectionProbeDialog({ provider, models, initialModel, credential, onClose, onChanged }: {
  provider: Provider; models: ConnectedModel[]; initialModel?: string; credential?: ProviderKey; onClose: () => void; onChanged: () => void;
}) {
  const candidates = models.filter(canProbe);
  const preferred = candidates.find((model) => model.capabilities.includes('chat')) ?? candidates[0];
  const [modelId, setModelId] = useState(initialModel ?? preferred?.modelId ?? '');
  const [result, setResult] = useState<Probe | 'waiting' | null>(null);
  const { busy, run } = useAction();
  const test = () => void run(async () => {
    setResult(null);
    const { providerId } = provider;
    const idempotencyKey = newKey();
    const { invocation } = await api<{ invocation: Probe['invocation'] }>(`/v1/providers/${encodeURIComponent(providerId)}:probe`, {
      method: 'POST', idempotencyKey, body: { providerId, modelId, idempotencyKey, credentialVersion: credential?.credentialVersion },
    });
    try {
      const deadline = Date.now() + 40_000;
      while (Date.now() < deadline) {
        const latest = await api<Probe>(`/v1/providers/${encodeURIComponent(providerId)}/probes/${encodeURIComponent(invocation.invocationId)}`);
        if (terminal.includes(latest.invocation.state)) {
          setResult(latest);
          return;
        }
        await new Promise((resolve) => setTimeout(resolve, 1500));
      }
      setResult('waiting');
    } finally {
      onChanged();
    }
  });
  return <PageDialog title={t('测试连接')} onClose={() => { if (!busy) onClose(); }}>
    <VStack gap={4}>
      {credential && <Text color="secondary">{provider.displayName} · {providerKeyName(credential)}</Text>}
      <SelectInput label={t('模型')} value={modelId} options={candidates.map((model) => ({ value: model.modelId, label: model.providerModelVersion }))}
        searchable isDisabled={busy} onChange={(id) => { setModelId(id); setResult(null); }} />
      {result && <Notice status={result === 'waiting' ? 'warning' : result.invocation.state === 'succeeded' ? 'success' : 'danger'}>
        {result === 'waiting' ? t('等了 40 秒还没有结果') : probeDetail(result)}
      </Notice>}
      <HStack hAlign="end" gap={2}>
        <Button label={t('关闭')} isDisabled={busy} onClick={onClose} />
        <Button label={t('测试连接')} variant="primary" isLoading={busy} isDisabled={!modelId} onClick={test} />
      </HStack>
    </VStack>
  </PageDialog>;
}
