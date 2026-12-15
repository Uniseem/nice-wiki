import { api } from './api';
import { useHasGrant, useLoad } from './hooks';

// 站点的 AI 是否可用：有启用且配了密钥的供应方、它下面有启用的对话模型，并且问答与后台翻译的任务和档位都指向可用的对话模型。
// 只有能管理模型的账号读得到模型目录；读不到时是 unknown，界面按“可能未接入”措辞，不下结论。
export type Readiness = 'unknown' | 'ready' | 'missing';

type Catalog = {
  providers: { providerId: string; enabled: boolean; credentialConfigured: boolean }[];
  models: { modelId: string; providerId: string; enabled: boolean; capabilities: string[] }[];
  profiles?: { costClass: string; tier: string; orderedModelIds: string[] }[];
  taskAssignments?: { taskId: string; tier: string; overrideModelId?: string }[];
};

export function modelReadiness(catalog: Catalog): Readiness {
  const usableProviders = new Set(catalog.providers.filter((provider) => provider.enabled && provider.credentialConfigured).map((provider) => provider.providerId));
  const usableChat = new Set(catalog.models.filter((model) => model.enabled && usableProviders.has(model.providerId) && model.capabilities.includes('chat')).map((model) => model.modelId));
  if (!usableChat.size) return 'missing';
  const profiles = catalog.profiles ?? [];
  const assignments = catalog.taskAssignments ?? [];
  const taskReady = (taskId: string, costClass: string) => {
    const assignment = assignments.find((item) => item.taskId === taskId);
    if (!assignment) return false;
    const profile = profiles.find((item) => item.costClass === costClass && item.tier === assignment.tier);
    if (!profile) return false;
    const candidates = assignment.overrideModelId ? [assignment.overrideModelId, ...profile.orderedModelIds.slice(1)] : profile.orderedModelIds;
    return candidates.some((id) => usableChat.has(id));
  };
  return taskReady('qa.answer', 'qa') && taskReady('localization.document', 'background') ? 'ready' : 'missing';
}

export function useModelReadiness(): Readiness {
  const canRead = useHasGrant('model.manage');
  const catalog = useLoad((signal) => canRead ? api<Catalog>('/v1/admin/catalog', { signal }) : Promise.resolve(null), [canRead]);
  return catalog.data ? modelReadiness(catalog.data) : 'unknown';
}
