import { Button, Heading, HStack, Spinner, Table, type TableColumn, Text, Token, VStack } from '@ui/kit';
import { CommentMultipleRegular as Comments, SendRegular as PaperPlane } from '@fluentui/react-icons';
import {
  adminLanguage, api, ApiError, EmptyBlock, ErrorBlock, errorText, fmtDateTime, fmtRelative, FormGrid, FormSaveBar, LoadingBlock, newKey, Notice, NumberInput, PageDialog, PageHeader, PageTabs, Panel, SelectInput, SwitchInput, TextAreaInput, TextInput,
  navigate, useAction, useCursorPagination, useHasGrant, useLoad, useModelReadiness, usePageTab, useUnsavedChanges, t,
} from '@ui';
import { useEffect, useState } from 'react';
import { Markdown } from './island/markdown';
import { guardDefaults } from '@modules/traffic-guard/web/src';

type Policy = Record<string, unknown>;
type Turn = { turnId: string; createdAt: string; questionPreview: string; answerKind?: string; feedback?: string };
type Citation = { citationId?: string; title?: string; href?: string };

const switches: Record<string, [string, string]> = {
  enabled: [t('公开问答'), t('打开后访客可以在文档页右下角和独立问答页提问。')],
  compactionEnabled: [t('长对话压缩'), t('对话快占满回答模型的上下文窗口时，把早期内容压缩成摘要；关闭则只带得下的最近消息。')],
};
// 表单按这里的先后排列：回答额度、对话压缩与保留期。
const numbers: Record<string, string> = {
  maximumContextTokens: t('上下文最大词元'), maximumOutputTokens: t('回答最大输出词元'), maximumQuestionCharacters: t('问题最大字符数'),
  contextReservePercent: t('上下文预留比例（%）'), retainedRecentTokens: t('压缩时保留的近期词元'), maximumHistoryTokens: t('历史最大词元'),
  maximumRetrievalRounds: t('最大模型轮数'), maximumToolCalls: t('最大工具调用数'), recordRetentionDays: t('问答记录保留天数'),
};
const numberHints: Record<string, string> = {
  maximumContextTokens: t('交给回答模型的文章原文上限；实际还不超过回答模型窗口的三分之一。'),
};
const hidden = new Set(['version', 'retrievalSpace', 'maximumHistoryTokens', 'profileId', 'maximumContextTokens', 'contextReservePercent', 'retainedRecentTokens', 'compactionEnabled', 'maximumRetrievalRounds', 'maximumToolCalls']);
const answerKinds: Record<string, string> = { answered: t('已回答'), refused: t('拒答'), no_evidence: t('无依据'), out_of_scope: t('离题/闲聊'), clarification: t('需澄清'), failed: t('失败'), cancelled: t('已取消') };

export default function QaPage() {
  const canManage = useHasGrant('qa.manage');
  const canDebug = useHasGrant('qa.debug');
  const available = [...(canManage ? ['turns', 'policy'] : []), ...(canDebug ? ['debug'] : [])];
  const [tab, setTab] = usePageTab(available[0], available);
  return (
    <VStack gap={6}>
      <PageHeader title={t('AI 问答')} />
      <PageTabs label={t('问答管理')} value={tab} onChange={setTab} tabs={[
        ...(canManage ? [{ id: 'turns', label: t('问答记录'), content: <TurnsTab /> }] : []),
        ...(canDebug ? [{ id: 'debug', label: t('试问'), content: <DebugTab />, keepMounted: true }] : []),
        ...(canManage ? [{ id: 'policy', label: t('公开设置'), content: <PolicyTab /> }] : []),
      ]} />
    </VStack>
  );
}

function PolicyTab() {
  const current = useLoad((signal) => api<{ policy: Policy; version: number }>('/v1/admin/policy', { signal }), []);
  const canManageGuard = useHasGrant('guard.manage');
  const guardMissing = useLoad((signal) => canManageGuard
    ? api('/v1/policies', { signal }).then(() => false).catch((problem) => problem instanceof ApiError && problem.status === 404)
    : Promise.resolve(false), [canManageGuard]);
  const [policy, setPolicy] = useState<Policy | null>(null);
  const { busy, run } = useAction();
  const noModel = useModelReadiness() === 'missing';
  useEffect(() => { if (current.data) setPolicy(current.data.policy); }, [current.data]);
  const dirty = !!policy && !!current.data && Object.keys(policy).some((key) => policy[key] !== current.data?.policy[key]);
  useUnsavedChanges(dirty, busy);
  if (current.error && !current.data) return <ErrorBlock error={current.error} onRetry={current.reload} />;
  if (!policy || !current.data) return <LoadingBlock lines={6} />;
  const set = (key: string, value: unknown) => setPolicy({ ...policy, [key]: value });
  const order = [...Object.keys(switches), ...Object.keys(numbers)];
  const rank = (key: string) => (order.includes(key) ? order.indexOf(key) : order.length);
  const keys = Object.keys(policy).filter((key) => !hidden.has(key)).sort((a, b) => rank(a) - rank(b));
  const save = () => run(async () => {
    // 公开问答要有防滥用策略才能放行访客：还没保存过时按默认限制一并保存，不让站长再跑一趟防滥用页。
    if (guardMissing.data && policy.enabled) {
      const self = await api<{ account: { siteId: string } }>('/v1/self');
      await api('/v1/policies', { method: 'PUT', body: { siteId: self.account.siteId, expectedRevision: 0, policyJSON: guardDefaults } });
      guardMissing.setData(false);
    }
    const idempotencyKey = newKey();
    const { policy: saved } = await api<{ policy: Policy & { version: number } }>('/v1/admin/policy', {
      method: 'PUT', idempotencyKey, body: { policy, expectedVersion: current.data!.version, idempotencyKey },
    });
    setPolicy(saved);
    current.setData({ policy: saved, version: saved.version });
  }, t('策略已保存'));
  return (
    <form onSubmit={(event) => { event.preventDefault(); if (dirty && !busy) void save(); }}>
      <fieldset disabled={busy} className="flex min-w-0 flex-col gap-6">
        {noModel && (
          <Notice status="warning" title={t('还没有接入模型')}>
            <VStack gap={2} hAlign="start">
              <Text color="secondary">{t('开启后访客暂时也看不到 AI 问答，接入模型后才会出现在公开站。')}</Text>
              <Button label={t('去接入模型')} size="sm" variant="secondary" onClick={() => navigate('/admin/models')} />
            </VStack>
          </Notice>
        )}
        {guardMissing.data && (
          <Notice status="warning" title={t('防滥用策略还没有保存')}>
            <VStack gap={2} hAlign="start">
              <Text color="secondary">{t('开启公开问答并保存时，会按默认提问限制一并保存；想先调整限制可以去防滥用页。')}</Text>
              <Button label={t('配置提问限制')} size="sm" variant="secondary" onClick={() => navigate('/admin/guard')} />
            </VStack>
          </Notice>
        )}
        <Panel title={t('访客入口')}>
          <VStack gap={3}>
            {keys.filter((key) => typeof policy[key] === 'boolean').map((key) => (
              <SwitchInput key={key} description={switches[key]?.[1]} isSelected={policy[key] as boolean} label={switches[key]?.[0] ?? key} onChange={(value) => set(key, value)} />
            ))}
          </VStack>
        </Panel>
        <Panel title={t('回答与记录')}>
          <FormGrid columns={3}>
            {keys.filter((key) => typeof policy[key] === 'number').map((key) => (
              <NumberInput key={key} description={numberHints[key]} label={numbers[key] ?? key} minValue={0} step={1} value={policy[key] as number} onChange={(value) => set(key, value)} />
            ))}
          </FormGrid>
        </Panel>
        <FormSaveBar busy={busy} dirty={dirty} />
      </fieldset>
    </form>
  );
}

function TurnsTab() {
  const { cursor, hasPrevious, previous, next, reset } = useCursorPagination();
  const [filter, setFilter] = useState('all');
  const turns = useLoad((signal) => api<{ items: Turn[]; pageInfo: { hasMore: boolean; nextCursor?: string } }>(`/v1/admin/turns?limit=30&filter=${filter}${cursor ? `&cursor=${encodeURIComponent(cursor)}` : ''}`, { signal }), [cursor, filter]);
  const [selected, setSelected] = useState<{ question: string; answer: string; sources?: Citation[]; citationStatuses?: { valid: boolean }[] } | null>(null);
  const { busy, run } = useAction();
  const open = (turn: Turn) => run(async () => setSelected(await api(`/v1/admin/turns/${turn.turnId}`)));
  if (turns.error && !turns.data) return <ErrorBlock error={turns.error} onRetry={turns.reload} />;
  if (!turns.data) return <LoadingBlock lines={5} />;
  const columns: TableColumn<Turn>[] = [
    { key: 'questionPreview', header: t('问题'), renderCell: (turn) => <Text maxLines={2}>{turn.questionPreview}</Text> },
    { key: 'result', header: t('结果'), renderCell: (turn) => (
      <HStack align="center" wrap="wrap" gap={1}>
        <Token label={(turn.answerKind && answerKinds[turn.answerKind]) || turn.answerKind || t('未完成')}
          color={turn.answerKind === 'answered' ? 'green' : turn.answerKind === 'failed' ? 'red' : 'default'} />
        {turn.feedback && <Token label={turn.feedback === 'helpful' ? t('有帮助') : t('没帮助')} />}
      </HStack>
    ) },
    { key: 'createdAt', header: t('时间'), renderCell: (turn) => <time dateTime={turn.createdAt} title={fmtDateTime(turn.createdAt)}>{fmtRelative(turn.createdAt)}</time> },
    { key: 'action', header: t('操作'), align: 'end', renderCell: (turn) => (
      <Button label={t('查看')} isDisabled={busy} size="sm" variant="secondary" onClick={() => void open(turn)} />
    ) },
  ];
  return <div className="flex flex-col gap-4">
    <div className="flex flex-wrap items-end justify-between gap-3">
      <SelectInput className="w-48" label={t('结果')} value={filter} onChange={(value) => { setFilter(value); reset(); }} options={[
        { value: 'all', label: t('全部') }, { value: 'no_evidence', label: t('无依据') }, { value: 'failed', label: t('失败') }, { value: 'unhelpful', label: t('没帮助') },
      ]} />
      <Button label={t('刷新')} variant="secondary" isLoading={turns.loading} onClick={turns.reload} />
    </div>
    <Table aria-label={t('问答记录')} idKey="turnId" data={turns.data.items} columns={columns} hasHover
      emptyState={<EmptyBlock icon={<Comments />} title={t('还没有问答记录')} description={t('开启公开问答后，访客的提问会出现在这里。')} />} />
    {(hasPrevious || turns.data.pageInfo.hasMore) && <HStack hAlign="end" gap={2}>
      {hasPrevious && <Button label={t('上一页')} variant="secondary" isDisabled={turns.loading} onClick={previous} />}
      {turns.data.pageInfo.hasMore && <Button label={t('下一页')} variant="secondary" isDisabled={turns.loading} onClick={() => next(turns.data?.pageInfo.nextCursor)} />}
    </HStack>}
    {selected && <PageDialog title={t('问答记录')} width="min(44rem, 94vw)" onClose={() => setSelected(null)}>
      <VStack as="section" aria-label={t('问答记录')} tabIndex={0} gap={5}
        className="min-h-0 min-w-0 max-h-[65dvh] overflow-auto overscroll-contain pe-2 break-words">
        <VStack gap={2}>
          <Heading level={4}>{t('问题')}</Heading>
          <Text className="whitespace-pre-wrap break-words">{selected.question}</Text>
        </VStack>
        <VStack gap={2} className="min-w-0">
          <Heading level={4}>{t('回答')}</Heading>
          {selected.citationStatuses?.some((item) => !item.valid) && (
            <Notice status="warning">{t('部分引用对应的原文已更新或撤回。')}</Notice>
          )}
          {selected.answer ? <Markdown text={selected.answer} citations={selected.sources ?? []} referenceLabel={t('参考文献')} />
            : <Text color="secondary">{t('未完成')}</Text>}
        </VStack>
      </VStack>
      <HStack hAlign="end"><Button label={t('关闭')} onClick={() => setSelected(null)} /></HStack>
    </PageDialog>}
  </div>;
}

// 调试台：管理员直接试问，结果只存在隔离的诊断记录里（7 天），不影响访客对话；使用“后台任务”用途的档位。
function DebugTab() {
  const models = useModelReadiness();
  const canModels = useHasGrant('model.manage');
  const [question, setQuestion] = useState('');
  // 接口要求带档位，服务端以任务路线为准，这里只是占位。
  const profileId = 'background-accurate';
  const [state, setState] = useState<{ running: boolean; answer: string; citations: Citation[]; status: '' | 'running' | 'done' | 'failed'; error: string }>({ running: false, answer: '', citations: [], status: '', error: '' });

  async function ask() {
    if (!question.trim() || state.running) return;
    setState({ running: true, answer: '', citations: [], status: 'running', error: '' });
    try {
      const idempotencyKey = newKey();
      const created = await api<{ debug: { debugId: string } }>('/v1/admin/debug-turns', { method: 'POST', idempotencyKey, body: { question, profileId, language: adminLanguage(), idempotencyKey } });
      for (let i = 0; i < 90; i++) {
        await new Promise((resolve) => setTimeout(resolve, 2000));
        const read = await api<{ events: { event: string; delta?: string; citation?: Citation; code?: string }[] }>(`/v1/admin/debug-turns/${created.debug.debugId}?afterSequence=0`);
        const answer = read.events.filter((e) => e.event === 'delta').map((e) => e.delta ?? '').join('');
        const citations = read.events.filter((e) => e.event === 'citation' && e.citation).map((e) => e.citation!);
        const last = read.events[read.events.length - 1];
        if (last?.event === 'completed') { setState({ running: false, answer, citations, status: 'done', error: '' }); return; }
        if (last?.event === 'failed') {
          setState({ running: false, answer, citations, status: 'failed', error: t('失败原因：{0}', last.code ?? t('未知')) });
          return;
        }
        setState((current) => ({ ...current, answer, citations }));
      }
      setState((current) => ({ ...current, running: false, status: 'failed', error: t('等待回答超时，请重新试问。') }));
    } catch (problem) {
      setState((current) => ({ ...current, running: false, status: 'failed', error: errorText(problem) }));
    }
  }

  return (
    <div className="grid gap-6 xl:grid-cols-5">
      <Panel className="xl:col-span-2" title={t('试问')} description={t('用已发布的文档试问，查看模型回答和引用。')}>
        <form className="flex flex-col gap-4" onSubmit={(event) => { event.preventDefault(); void ask(); }}>
          {models === 'missing' && <Notice status="warning" title={t('还没有接入模型，试问无法回答')}>
            {canModels && <Button label={t('去接入模型')} size="sm" onClick={() => navigate('/admin/models')} />}
          </Notice>}
          <TextAreaInput isRequired label={t('问题')} maxLength={500} placeholder={t('例如：如何安装？')} rows={4} value={question} onChange={setQuestion} />
          <p className="text-xs text-muted">{t('使用“模型接入”里分配给问答回答的模型。')}</p>
          <div className="flex justify-end"><Button label={state.running ? t('诊断中…') : t('试问')} type="submit" variant="primary" isDisabled={!question.trim() || models === 'missing'} isLoading={state.running} icon={<PaperPlane />} /></div>
        </form>
      </Panel>
      <Panel className="xl:col-span-3" title={t('结果')}>
        {!state.status && <p className="text-sm text-muted">{t('回答、引用和失败原因会显示在这里。')}</p>}
        {state.status === 'running' && !state.answer && <div className="flex items-center gap-2 text-sm text-muted"><Spinner size="sm" />{t('正在检索并生成回答…')}</div>}
        {/* 与访客看到的一样渲染：Markdown 与上标引用编号。 */}
        {state.answer && <div className="rounded-xl bg-surface-secondary p-4 text-foreground"><Markdown citations={state.citations} text={state.answer} referenceLabel={t('参考文献')} /></div>}
        {state.citations.length > 0 && (
          <div className="flex flex-col gap-1.5">
            <span className="text-xs font-medium text-muted">{t('引用来源')}</span>
            {/* 同一篇文档的多段引用只列一次 */}
            {state.citations.filter((citation, index, all) => all.findIndex((other) => (other.title || other.href) === (citation.title || citation.href)) === index).map((citation, index) => (
              <a key={index} className="truncate text-sm text-accent hover:underline" href={citation.href} rel="noopener" target="_blank">{citation.title || citation.href}</a>
            ))}
          </div>
        )}
        {state.status === 'done' && <Token label={t('完成')} color="green" />}
        {state.error && <Notice status="danger">{state.error}</Notice>}
      </Panel>
    </div>
  );
}
