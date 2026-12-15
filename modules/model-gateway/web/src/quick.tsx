import { Button, HStack, Text, VStack } from '@ui/kit';
import { PageDialog } from '@ui';
// OpenRouter 一键配置：只填一个密钥，供应方、模型、档位、任务分配和公开问答一次配好。
import { api, ApiError, modelReadiness, newKey, TextInput, useAction, t } from '@ui';
import { guardDefaults } from '@modules/traffic-guard/web/src';
import { useState } from 'react';

// 任务目录与 contracts/ai-tasks.json 一致；新增任务时这里要同步。
export const tasks: [string, string, string][] = [
  ['qa.inspect', 'fast', t('检索核查')], ['qa.translate-question', 'accurate', t('提问翻译')], ['qa.answer', 'accurate', t('最终回答')],
  ['qa.compact', 'fast', t('对话增量压缩')],
  ['knowledge.summary', 'fast', t('索引模型')],
  ['knowledge.describe', 'fast', t('文字附件/视频公开元信息描述')],
  ['knowledge.describe-visual', 'vision', t('图片、画板、视频封面视觉描述')], ['knowledge.extract-attachment', 'vision', t('非文本附件内容提取')],
  ['localization.document', 'accurate', t('块级文档翻译')], ['localization.ui', 'accurate', t('站点/界面文字翻译')], ['localization.terms', 'accurate', t('首次文档术语抽取')],
  ['localization.review', 'accurate', t('可选反思润色')], ['localization.suggest', 'fast', t('语言切换建议')],
  ['content.slug', 'fast', t('首次发布路径名')], ['content.seo', 'fast', t('首次发布 SEO 描述')],
];

export const sharedTextProfiles = [
  ['qa', 'accurate'], ['qa', 'fast'], ['admin-probe', 'accurate'], ['background', 'accurate'], ['background', 'fast'],
] as const;
export const tierCapability: Record<string, string> = { fast: 'chat', accurate: 'chat', vision: 'vision', embedding: 'embedding', rerank: 'rerank' };

type Money = { currency: string; micros: number };
type Provider = { providerId: string; version: number; enabled: boolean; credentialConfigured: boolean; credentialVersion: number } & Record<string, unknown>;
type Model = { modelId: string; version: number; providerId: string; providerModelVersion: string; capabilities: string[]; dimension: number; preprocessorVersion: string; enabled: boolean; maxInputTokens: number; maxOutputTokens: number };
type Profile = { profileId: string; version: number; costClass: string; tier: string; orderedModelIds: string[]; maximumCost: Money; dailyLimitCost: Money; concurrency: number };
type Assignment = { taskId: string; tier: string; version: number; overrideModelId?: string };
type Catalog = { providers: Provider[]; models: Model[]; profiles: Profile[]; taskAssignments: Assignment[] };

export async function assignTask(catalog: { taskAssignments: Assignment[] }, [taskId, tier]: [string, string, string], modelId?: string) {
  const current = catalog.taskAssignments.find((item) => item.taskId === taskId);
  if (current && current.overrideModelId === modelId) return;
  const idempotencyKey = newKey();
  await api(`/v1/task-assignments/${taskId}`, { method: 'PUT', idempotencyKey, body: {
    expectedVersion: current?.version ?? 0, idempotencyKey,
    assignment: { taskId, tier: current?.tier ?? tier, version: (current?.version ?? 0) + 1, ...(modelId && { overrideModelId: modelId }) },
  } });
}

// 把选中的对话模型写进站点共用的五个文本档位，并为尚未分配的文字类任务建立默认路由。
export async function applyDefaultTextModel(catalog: Catalog, modelId: string): Promise<void> {
  for (const [costClass, tier] of sharedTextProfiles) {
    const matching = catalog.profiles.filter((profile) => profile.costClass === costClass && profile.tier === tier);
    for (const previous of matching.length ? matching : [undefined]) {
      if (previous?.orderedModelIds[0] === modelId) continue;
      const profileId = previous?.profileId ?? `${costClass}-${tier}`;
      const expectedVersion = previous?.version ?? 0;
      const idempotencyKey = newKey();
      await api(`/v1/admin/profiles/${encodeURIComponent(profileId)}`, { method: 'PUT', idempotencyKey, body: {
        expectedVersion, idempotencyKey, profile: {
          profileId, costClass, tier, version: expectedVersion + 1, concurrency: previous?.concurrency ?? (costClass === 'qa' ? guardDefaults.qaSiteConcurrency : 16),
          orderedModelIds: [modelId, ...(previous?.orderedModelIds.slice(1) ?? []).filter((id) => id !== modelId)],
          maximumCost: previous?.maximumCost ?? { currency: 'USD', micros: 0 },
          dailyLimitCost: previous?.dailyLimitCost ?? { currency: 'USD', micros: 0 },
        },
      } });
    }
  }
  for (const task of tasks) {
    if (tierCapability[task[1]] === 'chat' && !catalog.taskAssignments.some((item) => item.taskId === task[0])) {
      await assignTask(catalog, task);
    }
  }
}

// 手动接入供应方并添加首个对话模型后，若站点还没有可用的文本档位，直接设为默认文本模型，免得还需再进“默认模型”点一次。
export async function ensureDefaultTextModel(modelId: string): Promise<void> {
  const latest = await api<Catalog>('/v1/admin/catalog');
  if (modelReadiness(latest) === 'missing') await applyDefaultTextModel(latest, modelId);
}

const providerId = 'openrouter';
const baseUrl = 'https://openrouter.ai/api/v1';
const presetModels = [
  { modelId: 'deepseek-flash', providerModelVersion: '~deepseek/deepseek-flash-latest', capabilities: ['chat', 'vision'], dimension: 0, preprocessorVersion: 'none', maxInputTokens: 1048576, maxOutputTokens: 65536 },
];
const tierModel: Record<string, string> = { fast: 'deepseek-flash', accurate: 'deepseek-flash', vision: 'deepseek-flash' };
const costClasses = ['qa', 'background', 'admin-probe'];
const concurrency = 32;
const requestTimeout = 180000;

const put = (path: string, body: Record<string, unknown>, method: 'PUT' | 'POST' = 'PUT') => {
  const idempotencyKey = newKey();
  return api(path, { method, idempotencyKey, body: { ...body, idempotencyKey } });
};
const missing = (problem: unknown) => problem instanceof ApiError && problem.status === 404;

async function configure(secret: string, step: (label: string) => void): Promise<void> {
  const c = await api<Catalog>('/v1/admin/catalog');
  step(t('保存密钥'));
  const existing = c.providers.find((provider) => provider.providerId === providerId);
  // 翻译、索引、问答和发布时的 AI 会同时调用，并发给足，避免被网关自己限流。
  // 请求超时按整次流式回复计，长文档翻译一批要写几千词元，给到上限 180 秒；卡住由片段间隔超时兜住。
  if (!existing || !existing.enabled || existing.baseUrl !== baseUrl) {
    const { credentialConfigured: _configured, ...fields } = existing ?? {} as Provider;
    await put(`/v1/admin/providers/${providerId}`, {
      expectedVersion: existing?.version ?? 0, provider: {
        connectTimeoutMs: 5000, streamIdleTimeoutMs: 30000, ...fields, credentialVersion: existing?.credentialVersion ?? 0,
        providerId, displayName: 'OpenRouter', adapter: 'openai_chat', baseUrl, enabled: true, concurrencyLimit: existing?.concurrencyLimit ?? concurrency, requestTimeoutMs: existing?.requestTimeoutMs ?? requestTimeout, lastProbe: undefined, extraHeaderNames: [], extraHeaderSecretRefs: [], version: (existing?.version ?? 0) + 1,
      },
    });
  }
  await put(`/v1/admin/providers/${providerId}/credentials`, {
    providerId, secret, expectedVersion: existing?.credentialVersion ?? 0, append: true,
  }, 'POST');

  step(t('添加模型'));
  // 之前接入过 OpenRouter 时：同一供应方、同一模型版本的直接复用（不管叫什么 ID）；
  // 预设 ID 已被别的模型占用（网关不允许改模型身份）时换一个新 ID。
  const ids: Record<string, string> = {};
  for (const preset of presetModels) {
    const current = c.models.find((model) => model.providerId === providerId && model.providerModelVersion === preset.providerModelVersion && model.dimension === preset.dimension && model.preprocessorVersion === preset.preprocessorVersion);
    let modelId = current?.modelId ?? preset.modelId;
    for (let n = 2; !current && c.models.some((model) => model.modelId === modelId); n++) modelId = `${providerId}.${preset.modelId}${n > 2 ? `-${n - 1}` : ''}`;
    ids[preset.modelId] = modelId;
    if (!current?.enabled) await put(`/v1/admin/models/${encodeURIComponent(modelId)}`, { expectedVersion: current?.version ?? 0, model: {
      ...preset, modelId, providerId, version: (current?.version ?? 0) + 1, catalogOrigin: 'manual', manualOverride: true, enabled: true,
      maxInputTokens: current?.maxInputTokens ?? preset.maxInputTokens, maxOutputTokens: current?.maxOutputTokens ?? preset.maxOutputTokens,
    } });
  }

  step(t('生成档位和任务分配'));
  for (const costClass of costClasses) {
    for (const [tier, modelId] of Object.entries(tierModel)) {
      const matches = c.profiles.filter((profile) => profile.costClass === costClass && profile.tier === tier);
      for (const profile of matches.length ? matches : [null]) {
        if (profile?.orderedModelIds.length) continue;
        const profileId = profile?.profileId ?? `${costClass}-${tier}`;
        await put(`/v1/admin/profiles/${profileId}`, {
          expectedVersion: profile?.version ?? 0, profile: {
            profileId, version: (profile?.version ?? 0) + 1, costClass, tier, orderedModelIds: [ids[modelId]], concurrency: profile?.concurrency ?? (costClass === 'qa' ? guardDefaults.qaSiteConcurrency : 16),
            maximumCost: profile?.maximumCost ?? { currency: 'USD', micros: 0 }, dailyLimitCost: profile?.dailyLimitCost ?? { currency: 'USD', micros: 0 },
          },
        });
      }
    }
  }
  // 新任务继承默认档位，已配置任务保留站长的选择。
  for (const [taskId, tier] of tasks) {
    const current = c.taskAssignments.find((assignment) => assignment.taskId === taskId);
    if (!current) await put(`/v1/task-assignments/${taskId}`, { expectedVersion: 0, assignment: { taskId, tier, version: 1 } });
  }

  step(t('打开公开问答'));
  const guard = await api('/v1/policies').then(() => true).catch((problem) => { if (missing(problem)) return false; throw problem; });
  if (!guard) {
    const self = await api<{ account: { siteId: string } }>('/v1/self');
    await api('/v1/policies', { method: 'PUT', body: { siteId: self.account.siteId, expectedRevision: 0, policyJSON: guardDefaults } });
  }
  const qa = await api<{ policy: Record<string, unknown>; version: number }>('/v1/admin/policy');
  await put('/v1/admin/policy', { expectedVersion: qa.version, policy: { ...qa.policy, enabled: true } });

}

export function OpenRouterSetupDialog({ onClose, onDone }: { onClose: () => void; onDone: () => void }) {
  const [secret, setSecret] = useState('');
  const [current, setCurrent] = useState('');
  const { busy, run } = useAction();
  const submit = async () => {
    const configured = await run(async () => {
      await configure(secret.trim(), setCurrent);
      return true;
    }, t('模型设置已保存'));
    setCurrent('');
    if (configured) onDone();
  };
  return (
    <PageDialog title={t('OpenRouter 一键配置')} onClose={() => { if (!busy) onClose(); }} isForm>
      <form onSubmit={(event) => { event.preventDefault(); if (!busy && secret.trim()) void submit(); }}>
        <VStack gap={4}>
          <Text color="secondary">{t('填入 OpenRouter API 密钥，配置翻译和公开问答。')}</Text>
          <TextInput isRequired autoComplete="off" label={t('OpenRouter API 密钥')} type="password" value={secret} onChange={setSecret} isDisabled={busy} />
          {current && <Text color="secondary">{t('正在{0}…', current)}</Text>}
          <HStack hAlign="end" gap={2}>
            <Button label={t('取消')} isDisabled={busy} onClick={onClose} />
            <Button label={t('接入')} variant="primary" type="submit" isLoading={busy} />
          </HStack>
        </VStack>
      </form>
    </PageDialog>
  );
}
