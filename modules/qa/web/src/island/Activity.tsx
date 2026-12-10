import { ChatToolCalls, type ChatToolCallItem } from '@astryxdesign/core/Chat';
import { HStack, VStack } from '@astryxdesign/core/Layout';
import { Spinner } from '@astryxdesign/core/Spinner';
import { Text } from '@astryxdesign/core/Text';
import { memo } from 'react';
import type { Step } from './client';
import type { Translate } from './QaChat';

// 数字时间和ms保留对本标签页旧记录的兼容；新活动以服务端id配对、服务端耗时计时。
export type StepView = Omit<Step, 'startedAt'> & { startedAt?: string | number; ms?: number };

export function mergeStep(steps: StepView[], step: Step): StepView[] {
  let index = -1;
  for (let position = steps.length - 1; position >= 0; position--) {
    if (step.id ? steps[position].id === step.id : steps[position].key === step.key && steps[position].status === 'running') { index = position; break; }
  }
  const previous = steps[index];
  const next: StepView = { ...previous, ...step, startedAt: step.startedAt ?? previous?.startedAt ?? Date.now() };
  if (step.durationMs == null && step.status !== 'running' && previous?.status === 'running') next.ms = elapsed(previous, Date.now());
  if (index < 0) return [...steps, next];
  return steps.map((item, position) => position === index ? next : item);
}

export function finishSteps(steps: StepView[] | undefined, status: 'done' | 'error' | 'cancelled'): StepView[] | undefined {
  return steps?.map((step) => step.status === 'running' ? { ...step, status: status === 'error' ? 'failed' : status } : step);
}

function startOf(step: StepView): number | undefined {
  const start = typeof step.startedAt === 'number' ? step.startedAt : Date.parse(step.startedAt ?? '');
  return Number.isFinite(start) ? start : undefined;
}

function elapsed(step: StepView, now: number): number | undefined {
  if (step.durationMs != null) return step.durationMs;
  if (step.ms != null) return step.ms;
  const start = startOf(step);
  return step.status === 'running' && start != null ? Math.max(0, now - start) : undefined;
}


export const Activity = memo(function Activity({ steps, status, reconnecting, answerText, t }: {
  steps: StepView[];
  status: 'streaming' | 'done' | 'error' | 'cancelled';
  reconnecting?: boolean;
  answerText?: string;
  t: Translate;
}) {
  const active = status === 'streaming';
  const current = active ? steps.findLast((step) => step.status === 'running') : undefined;
  const label = reconnecting ? t('正在重新连接…')
    : current ? t(current.title)
      : answerText ? t('整理回答') : t('思考中…');
  const calls: ChatToolCallItem[] = steps.filter((step) => step.status !== 'skipped').map((step, index) => {
    const duration = step.status === 'running' ? undefined : elapsed(step, Date.now());
    const range = step.offset != null && step.nextOffset != null && step.totalCharacters
      ? `${t('阅读进度')} ${Math.min(step.offset + 1, step.nextOffset)}–${step.nextOffset} / ${step.totalCharacters}` : '';
    return {
      key: step.id ?? `${step.key}.${index}`,
      name: t(step.title),
      target: step.query || step.items?.join(' · ') || range || undefined,
      status: step.status === 'running' ? 'running' : step.status === 'failed' || step.status === 'cancelled' ? 'error' : 'complete',
      duration: duration == null ? undefined : `${Math.max(0.1, duration / 1000).toFixed(1)}s`,
      errorMessage: step.status === 'failed' ? step.detail || t('失败') : step.status === 'cancelled' ? t('已停止') : undefined,
    };
  });
  if (!active && !calls.length) return null;
  return (
    <VStack gap={1} aria-label={t('思考与工具')}>
      {active && <HStack align="center" gap={2} role="status" aria-live="polite">
        <Spinner size="sm" aria-hidden />
        <Text color="secondary" type="supporting">{label}</Text>
      </HStack>}
      {!!calls.length && <ChatToolCalls calls={calls} label={t('思考过程')} />}
    </VStack>
  );
});
