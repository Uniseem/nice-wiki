import { api } from './api';
import { useHasGrant, useLoad } from './hooks';

// 站点的 AI 是否可用：有启用且配了密钥的供应方，并且它下面至少有一个启用的对话模型。
// 只有能管理模型的账号读得到模型目录；读不到时是 unknown，界面按“可能未接入”措辞，不下结论。
export type Readiness = 'unknown' | 'ready' | 'missing';

type Catalog = {
  providers: { providerId: string; enabled: boolean; credentialConfigured: boolean }[];
  models: { providerId: string; enabled: boolean; capabilities: string[] }[];
};

export function modelReadiness(catalog: Catalog): Readiness {
  const usable = new Set(catalog.providers.filter((provider) => provider.enabled && provider.credentialConfigured).map((provider) => provider.providerId));
  return catalog.models.some((model) => model.enabled && usable.has(model.providerId) && model.capabilities.includes('chat')) ? 'ready' : 'missing';
}

export function useModelReadiness(): Readiness {
  const canRead = useHasGrant('model.manage');
  const catalog = useLoad((signal) => canRead ? api<Catalog>('/v1/admin/catalog', { signal }) : Promise.resolve(null), [canRead]);
  return catalog.data ? modelReadiness(catalog.data) : 'unknown';
}
