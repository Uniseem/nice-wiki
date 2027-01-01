import { Button, Heading, HStack, Spinner, Table, type TableColumn, Text, Token, VStack } from '@ui/kit';
import { AddRegular as Plus, ArrowDownRegular as ArrowDown, ArrowSyncRegular as ArrowSync, ArrowUpRegular as ArrowUp, CommentMultipleRegular as Comments, DeleteRegular as Delete, SendRegular as PaperPlane, StarFilled as StarFill, StarRegular as Star } from '@fluentui/react-icons';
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
  enabled: [t('公开问答'), t('关闭后，访客直接进入首篇已发布文档，问答入口隐藏，推荐问题暂停更新。')],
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
  const available = [...(canManage ? ['turns', 'suggestions', 'policy'] : []), ...(canDebug ? ['debug'] : [])];
  const [tab, setTab] = usePageTab(available[0], available);
  return (
    <VStack gap={6}>
      <PageHeader title={t('AI 问答')} />
      <PageTabs label={t('问答管理')} value={tab} onChange={setTab} tabs={[
        ...(canManage ? [{ id: 'turns', label: t('问答记录'), content: <TurnsTab /> }] : []),
        ...(canDebug ? [{ id: 'debug', label: t('试问'), content: <DebugTab />, keepMounted: true }] : []),
        ...(canManage ? [{ id: 'suggestions', label: t('推荐问题'), content: <SuggestionsTab /> }] : []),
        ...(canManage ? [{ id: 'policy', label: t('公开设置'), content: <PolicyTab /> }] : []),
      ]} />
    </VStack>
  );
}

type Suggestion = { suggestionId: string; question: string; sourceTitle: string; sourceHref: string; answer: string; citations: Citation[]; state: 'ready' | 'pending' | 'failed'; pinned: boolean; position: number; clicks: number; generatedAt: string };
type Schedule = { enabled: boolean; hour: number; count: number; lastRunAt: string | null; lastRunState: 'never' | 'running' | 'succeeded' | 'failed'; lastRunNote: string; nextRunAt: string | null };

// 推荐问题：问答服务每天定点按文档出题并预先缓存回答；访客点开时页面只演示思考过程，直接显示缓存的回答。
function SuggestionsTab() {
  const data = useLoad((signal) => api<{ items: Suggestion[]; schedule: Schedule }>('/v1/admin/suggestions', { signal }), []);
  const { busy, run } = useAction();
  const [plan, setPlan] = useState<Pick<Schedule, 'enabled' | 'hour' | 'count'> | null>(null);
  const [adding, setAdding] = useState('');
  const [viewing, setViewing] = useState<Suggestion | null>(null);
  const loaded = data.data;
  const schedule = loaded?.schedule;
  const draft = plan ?? (schedule ? { enabled: schedule.enabled, hour: schedule.hour, count: schedule.count } : null);
  const dirty = !!plan && !!schedule && JSON.stringify(plan) !== JSON.stringify({ enabled: schedule.enabled, hour: schedule.hour, count: schedule.count });
  useUnsavedChanges(dirty, busy);
  const update = (body: Record<string, unknown>, done: string) => run(async () => {
    const idempotencyKey = newKey();
    const result = await api<{ items: Suggestion[]; schedule: Schedule }>('/v1/admin/suggestions', { method: 'PUT', idempotencyKey, body: { ...body, idempotencyKey } });
    data.setData(result);
    setPlan(null);
  }, done);
  useEffect(() => {
    if (!loaded?.items.some((item) => item.state === 'pending')) return;
    const timer = window.setTimeout(data.reload, 5000);
    return () => window.clearTimeout(timer);
  }, [loaded]);
  if (data.error && !loaded) return <ErrorBlock error={data.error} onRetry={data.reload} />;
  if (!loaded || !draft || !schedule) return <LoadingBlock lines={6} />;
  const generated = /^生成了 (\d+) 个问题$/.exec(schedule.lastRunNote);
  const runNote = generated ? t('生成了 {0} 个问题', generated[1]) : schedule.lastRunNote;
  const runText = { never: t('还没运行过'), running: t('运行中'), succeeded: t('成功'), failed: t('失败') }[schedule.lastRunState];
  const move = (index: number, step: number) => {
    const order = loaded.items.map((item) => item.suggestionId);
    const [moved] = order.splice(index, 1);
    order.splice(index + step, 0, moved);
    void update({ order }, t('顺序已更新'));
  };
  const columns: TableColumn<Suggestion>[] = [
    { key: 'question', header: t('问题'), renderCell: (item) => <HStack gap={2} align="center" className="min-w-0"><Text maxLines={1}>{item.question}</Text>{item.pinned && <Token label={t('置顶')} color="blue" />}</HStack> },
    { key: 'source', header: t('来源文档'), width: '10rem', renderCell: (item) => item.sourceHref ? <a className="truncate text-sm text-accent hover:underline" href={item.sourceHref} target="_blank" rel="noopener">{item.sourceTitle}</a> : <Text color="secondary">{item.sourceTitle || '—'}</Text> },
    { key: 'state', header: t('回答'), width: '8rem', renderCell: (item) => <Token label={item.state === 'ready' ? t('已缓存') : item.state === 'pending' ? t('生成中') : t('生成失败')} color={item.state === 'ready' ? 'green' : item.state === 'pending' ? 'blue' : 'red'} /> },
    { key: 'clicks', header: t('点击'), width: '4rem', align: 'end', renderCell: (item) => <Text hasTabularNumbers>{item.clicks}</Text> },
    { key: 'actions', header: '', width: '12rem', align: 'end', renderCell: (item) => {
      const index = loaded.items.indexOf(item);
      return <HStack gap={0.5} hAlign="end">
        <Button label={t('查看回答')} size="sm" variant="ghost" isIconOnly icon={<Comments />} isDisabled={item.state !== 'ready'} onClick={() => setViewing(item)} />
        <Button label={t('上移')} size="sm" variant="ghost" isIconOnly icon={<ArrowUp />} isDisabled={busy || index === 0} onClick={() => move(index, -1)} />
        <Button label={t('下移')} size="sm" variant="ghost" isIconOnly icon={<ArrowDown />} isDisabled={busy || index === loaded.items.length - 1} onClick={() => move(index, 1)} />
        <Button label={item.pinned ? t('取消置顶') : t('置顶')} size="sm" variant="ghost" isIconOnly icon={item.pinned ? <StarFill /> : <Star />} isDisabled={busy}
          onClick={() => void update(item.pinned ? { unpin: [item.suggestionId] } : { pin: [item.suggestionId] }, item.pinned ? t('已取消置顶') : t('已置顶'))} />
        <Button label={t('删除')} size="sm" variant="ghost" isIconOnly icon={<Delete />} isDisabled={busy} onClick={() => void update({ remove: [item.suggestionId] }, t('已删除'))} />
      </HStack>;
    } },
  ];
  return (
    <div className="grid gap-6 xl:grid-cols-[22rem_1fr]">
      <Panel title={t('生成计划')}>
        <SwitchInput label={t('每天自动更新推荐问题')} isSelected={draft.enabled} onChange={(enabled) => setPlan({ ...draft, enabled })} />
        <SelectInput<string> label={t('更新时间')} value={String(draft.hour)} isDisabled={!draft.enabled}
          options={Array.from({ length: 24 }, (_, hour) => ({ value: String(hour), label: `${String(hour).padStart(2, '0')}:00` }))}
          onChange={(hour) => setPlan({ ...draft, hour: Number(hour) })} />
        <SelectInput<string> label={t('问题数量')} value={String(draft.count)}
          options={[3, 4, 6, 8, 10, 12].map((count) => ({ value: String(count), label: String(count) }))}
          onChange={(count) => setPlan({ ...draft, count: Number(count) })} />
        <Text type="supporting" color="secondary">{t('AI 按全站概括和已发布文档的标题出题，挑访客最可能问的问题。')}</Text>
        {dirty && <HStack hAlign="end"><Button label={t('保存计划')} variant="primary" isLoading={busy} onClick={() => void update({ schedule: draft }, t('计划已保存'))} /></HStack>}
        <dl className="grid grid-cols-[6rem_1fr] gap-x-3 gap-y-2 border-t border-separator pt-4 text-sm">
          <dt className="text-muted">{t('上次更新')}</dt><dd>{schedule.lastRunAt ? `${fmtDateTime(schedule.lastRunAt)} · ${runText}` : runText}</dd>
          {runNote && <><dt className="text-muted">{t('结果')}</dt><dd>{runNote}</dd></>}
          <dt className="text-muted">{t('下次更新')}</dt><dd>{schedule.nextRunAt ? fmtDateTime(schedule.nextRunAt) : t('已关闭自动更新')}</dd>
        </dl>
        <HStack gap={2}>
          <Button label={t('立即重新生成')} variant="primary" icon={<ArrowSync />} isLoading={busy} onClick={() => void update({ regenerate: true }, t('已开始重新生成，几分钟后刷新查看'))} />
        </HStack>
        <Text type="supporting" color="secondary">{t('只有出题和新问题的第一次回答会调用模型，费用按后台任务计；访客点开推荐问题不再调用模型。')}</Text>
      </Panel>
      <Panel title={t('今天的推荐问题')} description={t('访客点开这些问题时，页面先演示“思考中”，再直接显示下面缓存好的回答。')}>
        <form className="flex gap-2" onSubmit={(event) => { event.preventDefault(); if (adding.trim()) void update({ add: [adding.trim()] }, t('已添加，回答生成后出现在公开站')).then(() => setAdding('')); }}>
          <div className="min-w-0 flex-1"><TextInput maxLength={200} placeholder={t('手动添加一个问题（会自动置顶）')} value={adding} onChange={setAdding} /></div>
          <Button label={t('添加')} type="submit" icon={<Plus />} isDisabled={!adding.trim() || busy} />
        </form>
        <Table aria-label={t('推荐问题')} data={loaded.items} columns={columns} idKey="suggestionId"
          emptyState={<EmptyBlock title={t('还没有推荐问题')} description={t('开启 AI 问答并发布文档后，会在下次更新时间自动生成；也可以点“立即重新生成”。')} />} />
        <Text type="supporting" color="secondary">{t('置顶的问题不会被每日更新替换；删除的问题 30 天内不会再被选中。')}</Text>
      </Panel>
      {viewing && <PageDialog title={viewing.question} width="min(44rem, 94vw)" onClose={() => setViewing(null)}>
        <div className="rounded-[var(--nw-radius-card)] bg-surface-secondary p-4"><Markdown citations={viewing.citations} text={viewing.answer} referenceLabel={t('参考文献')} /></div>
      </PageDialog>}
    </div>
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
