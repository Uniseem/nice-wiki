import { Button } from '@astryxdesign/core/Button';
import { DialogHeader } from '@astryxdesign/core/Dialog';
import { Drawer } from '@astryxdesign/core/Drawer';
import { HStack, VStack } from '@astryxdesign/core/Layout';
import { ProgressBar } from '@astryxdesign/core/ProgressBar';
import { Table, TableBody, TableCell, TableHeader, TableHeaderCell, TableRow } from '@astryxdesign/core/Table';
import { ArrowsRotateRight, ClockArrowRotateLeft, ListCheck } from '@gravity-ui/icons';
import { api, apiClient, confirmAction, Details, EmptyBlock, ErrorBlock, findSiteLanguage, fmtDateTime, fmtRelative, LoadingBlock, Mono, newKey, notify, Notice, PageDialog, PageHeader, PageTabs, SelectInput, StatusChip, SwitchInput, TextInput, useAction, useCursorPagination, useLoad, usePageTab, t } from '@ui';
import { useEffect, useRef, useState, type ReactNode } from 'react';
import type { components } from './gen/api.gen';
import { ConfigureProgressAPI, ReconnectProgress, type ProgressEvent } from './progress';

type Job = components['schemas']['JobSummary'];
type JobDetail = components['schemas']['ReadJobResult'];
type Delivery = components['schemas']['DeliverySummary'];
type Schedule = components['schemas']['Schedule'];

ConfigureProgressAPI(apiClient);

const states: Record<string, { label: string; tone: 'default' | 'accent' | 'success' | 'warning' | 'danger' }> = {
  queued: { label: t('排队中'), tone: 'default' }, leased: { label: t('已领取'), tone: 'accent' }, running: { label: t('运行中'), tone: 'accent' }, 'retry-wait': { label: t('等待重试'), tone: 'warning' },
  'dead-letter': { label: t('死信'), tone: 'danger' }, 'cancel-requested': { label: t('取消中'), tone: 'warning' }, cancelled: { label: t('已取消'), tone: 'default' }, succeeded: { label: t('成功'), tone: 'success' }, orphan: { label: t('无主'), tone: 'warning' },
};
const categories = [{ value: 'all', label: t('全部') }, { value: 'localization', label: t('翻译') }, { value: 'knowledge', label: t('知识索引') }, { value: 'media', label: t('资源') }, { value: 'memory', label: t('长期记忆') }, { value: 'analytics', label: t('统计') }, { value: 'content', label: t('文档') }, { value: 'public-site', label: t('公开站') }, { value: 'qa', label: t('问答记录') }];
const jobNames: Record<string, string> = {
  'analytics.aggregate-daily': t('按天统计'), 'analytics.aggregate-hourly': t('按小时统计'), 'analytics.aggregate-usage': t('用量统计'), 'analytics.reconcile-usage': t('用量对账'),
  'knowledge.build': t('建立知识索引'), 'knowledge.extract': t('附件提取'),
  'localization.document': t('文档翻译'), 'localization.ui': t('界面翻译'), 'media.cleanup': t('资源清理'), 'memory.assistant': t('记忆助手'), 'memory.overview': t('全站概括'),
  'public-site.render-publication': t('发布页面'), 'qa.compact': t('长对话压缩'), 'qa.turn': t('访客问答'),
};
function JobContext({ job }: { job: Job }) { return <span className="block text-xs text-muted">{job.trigger === 'language-added' ? t('新增语言：{0}', findSiteLanguage(job.targetLanguage ?? '')?.native ?? job.targetLanguage ?? '') : job.trigger === 'schedule' ? t('定时调度') : job.trigger || '—'}{job.createdAt && <time className="ms-2">{fmtDateTime(job.createdAt)}</time>}</span>; }

const terminal = new Set(['succeeded', 'cancelled', 'dead-letter']);
const stateChip = (state: string) => <StatusChip tone={states[state]?.tone ?? 'default'}>{states[state]?.label ?? state}</StatusChip>;

export default function JobsPage() {
  const [tab, setTab] = usePageTab('jobs', ['jobs', 'deliveries', 'schedules']);
  return (
    <VStack gap={6}>
      <PageHeader title={t('任务队列')} />
      <PageTabs label={t('任务')} value={tab} onChange={setTab} tabs={[
        { id: 'jobs', label: t('任务'), content: <JobsTab /> },
        { id: 'deliveries', label: t('死信投递'), content: <DeliveriesTab /> },
        { id: 'schedules', label: t('定时调度'), content: <SchedulesTab /> },
      ]} />
    </VStack>
  );
}

function JobsTab() {
  const [state, setState] = useState('active');
  const [owner, setOwner] = useState('all');
  const { cursor, hasPrevious, next, previous, reset } = useCursorPagination();
  const [selected, setSelected] = useState<Job | null>(null);
  const { busy, run } = useAction();
  const list = useLoad((signal) => {
    const query = new URLSearchParams({ state, limit: '50' });
    if (owner !== 'all') query.set('owner', owner);
    if (cursor) query.set('cursor', cursor);
    return api<components['schemas']['ListJobsResult']>(`/v1/jobs?${query}`, { signal });
  }, [state, owner, cursor]);
  const jobs = list.data?.items;

  const retry = (job: Job) => run(async () => {
    await api(`/v1/jobs/${encodeURIComponent(job.jobId)}:retry`, { method: 'POST', body: { jobId: job.jobId }, idempotencyKey: newKey() });
    list.reload();
  }, t('任务已重新排队'));

  return (
    <VStack gap={4}>
      <HStack align="end" wrap="wrap" gap={3}>
        <SelectInput className="w-40" label={t('状态')} options={[{ value: 'active', label: t('活动') }, { value: 'failed', label: t('失败') }, { value: 'dead-letter', label: t('死信') }, { value: 'all', label: t('全部') }]} value={state} onChange={(value) => { setState(value); reset(); }} variant="primary" />
        <SelectInput className="w-48" label={t('分类')} options={categories} value={owner} onChange={(value) => { setOwner(value); reset(); }} variant="primary" />
        <Button icon={<ArrowsRotateRight />} isLoading={list.loading} label={t('刷新')} variant="secondary" onClick={list.reload} />
      </HStack>
      {list.error ? <ErrorBlock error={list.error} onRetry={list.reload} /> : !jobs || list.loading ? <LoadingBlock lines={5} /> : !jobs.length ? (
        <EmptyBlock icon={<ListCheck />} title={t('当前筛选下没有任务')} />
      ) : (
        <div className="overflow-x-auto">
          <Table hasHover>
            <TableHeader>
              <TableRow>
                <TableHeaderCell>{t('任务')}</TableHeaderCell>
                <TableHeaderCell>{t('状态')}</TableHeaderCell>
                <TableHeaderCell>{t('进度')}</TableHeaderCell>
                <TableHeaderCell>{t('尝试')}</TableHeaderCell>
                <TableHeaderCell className="text-end">{t('操作')}</TableHeaderCell>
              </TableRow>
            </TableHeader>
            <TableBody>
              {jobs.map((job) => {
                const progress = job.progress;
                const percent = progress && progress.totalUnits > 0 ? Math.round((progress.completedUnits / progress.totalUnits) * 100) : null;
                return (
                  <TableRow key={job.jobId}>
                    <TableCell>
                      <span className="block font-medium">{jobNames[job.type] ?? job.type}</span><JobContext job={job} />
                      <Mono className="text-[11px]">{job.jobId}</Mono>
                    </TableCell>
                    <TableCell>{stateChip(job.state)}{job.lastErrorCode && <span className="ms-2 text-xs text-danger">{job.lastErrorCode}</span>}</TableCell>
                    <TableCell>
                      {progress ? (
                        <div className="flex min-w-36 flex-col gap-1">
                          <span className="text-xs text-muted">{progress.phase}</span>
                          {percent !== null && <ProgressBar isLabelHidden label={t('进度')} value={percent} />}
                        </div>
                      ) : <span className="text-xs text-muted">—</span>}
                    </TableCell>
                    <TableCell><span className="tabular-nums">{job.attempt}</span></TableCell>
                    <TableCell className="text-end">
                      <span className="inline-flex gap-2">
                        {job.state === 'dead-letter' && <Button isDisabled={busy} label={t('重试')} size="sm" variant="secondary" onClick={() => void retry(job)} />}
                        <Button label={t('详情')} size="sm" variant="ghost" onClick={() => setSelected(job)} />
                      </span>
                    </TableCell>
                  </TableRow>
                );
              })}
            </TableBody>
          </Table>
        </div>
      )}
      {(hasPrevious || list.data?.pageInfo.hasMore) && <HStack hAlign="end" gap={2}>
        {hasPrevious && <Button isDisabled={list.loading} label={t('上一页')} size="sm" variant="secondary" onClick={previous} />}
        {list.data?.pageInfo.hasMore && <Button isDisabled={list.loading} label={t('下一页')} size="sm" variant="secondary" onClick={() => next(list.data?.pageInfo.nextCursor)} />}
      </HStack>}
      {selected && <JobDrawer job={selected} onClose={() => setSelected(null)} onChanged={list.reload} />}
    </VStack>
  );
}

function JobDrawer({ job, onClose, onChanged }: { job: Job; onClose: () => void; onChanged: () => void }) {
  const detail = useLoad((signal) => api<JobDetail>(`/v1/jobs/${encodeURIComponent(job.jobId)}`, { signal }), [job.jobId]);
  const [events, setEvents] = useState<ProgressEvent[]>([]);
  const [stream, setStream] = useState(t('正在连接进度…'));
  const { busy, run } = useAction();
  const list = useRef<HTMLOListElement>(null);

  useEffect(() => {
    const controller = new AbortController();
    void ReconnectProgress({ jobId: job.jobId, lastEventId: job.progress?.seq ?? 0 }, controller.signal, (event) => {
      setEvents((current) => [...current.slice(-199), event]);
      setStream(t('进度已连接'));
    }).then(() => setStream(t('任务已结束'))).catch((problem: unknown) => {
      if ((problem as { name?: string })?.name !== 'AbortError') setStream(t('进度已停止：{0}', (problem as { code?: string })?.code ?? t('未知原因')));
    });
    return () => controller.abort();
  }, [job.jobId, job.progress?.seq]);

  useEffect(() => { list.current?.lastElementChild?.scrollIntoView({ block: 'nearest' }); }, [events]);

  const cancel = async () => {
    if (!(await confirmAction({ title: t('请求取消这个任务？'), body: t('取消请求会交给任务所属服务，在安全的检查点停止；已经发出的模型调用无法撤回。'), confirmLabel: t('请求取消'), tone: 'warning' }))) return;
    const result = await run(() => api<{ state: string }>(`/v1/jobs/${encodeURIComponent(job.jobId)}:cancel`, { method: 'POST', body: {}, idempotencyKey: newKey() }));
    if (result) { notify.success(t('已记录取消请求'), t('当前状态：{0}', states[result.state]?.label ?? result.state)); detail.reload(); onChanged(); }
  };

  const state = detail.data?.state ?? job.state;
  return (
    <Drawer isOpen label={`${job.owner} · ${job.type}`} padding={5} width={520} onOpenChange={(open) => { if (!open) onClose(); }}>
      <VStack gap={5}>
        <DialogHeader className="p-0" hasDivider={false} title={`${job.owner} · ${job.type}`} onOpenChange={(open) => { if (!open) onClose(); }} />
        <Details items={[
          [t('任务 ID'), <Mono>{job.jobId}</Mono>],
          [t('触发事件'), <JobContext job={job} />],
          [t('状态'), stateChip(state)],
          [t('修订'), `#${detail.data?.revision ?? job.revision}`],
          [t('尝试次数'), String(job.attempt)],
          ...(job.lastErrorCode ? [[t('最近错误'), <span className="text-danger">{job.lastErrorCode}</span>] as [string, ReactNode]] : []),
          ...(detail.data?.resultRefs.length ? [[t('结果引用'), <span className="flex flex-col gap-1">{detail.data.resultRefs.map((ref) => <Mono key={ref}>{ref}</Mono>)}</span>] as [string, ReactNode]] : []),
        ]} />
        {!terminal.has(state) && <div><Button isLoading={busy} label={t('请求取消')} variant="destructive" onClick={() => void cancel()} /></div>}
        <div className="flex flex-col gap-2">
          <div className="flex items-center justify-between"><span className="text-sm font-medium">{t('进度')}</span><span className="text-xs text-muted">{stream}</span></div>
          {!events.length ? <p className="text-sm text-muted">{t('尚无保留的进度检查点。')}</p> : (
            <ol ref={list} className="flex max-h-80 flex-col divide-y divide-separator overflow-y-auto rounded-xl border border-border">
              {events.map((event) => (
                <li key={event.seq} className="flex items-center justify-between gap-3 px-3 py-2 text-sm">
                  <span className="truncate">{event.phase}</span>
                  <span className="tabular-nums text-muted">{event.totalUnits > 0 ? `${event.completedUnits}/${event.totalUnits}` : event.completedUnits}</span>
                </li>
              ))}
            </ol>
          )}
        </div>
      </VStack>
    </Drawer>
  );
}

function DeliveriesTab() {
  const deliveries = useLoad((signal) => api<components['schemas']['ListDeliveriesResult']>('/v1/deliveries?limit=50', { signal }).then((page) => page.items), []);
  const { busy, run } = useAction();
  const replay = (delivery: Delivery) => run(async () => {
    await api(`/v1/deliveries/${encodeURIComponent(delivery.deliveryId)}:replay`, { method: 'POST', body: {}, idempotencyKey: newKey() });
    deliveries.reload();
  }, t('已重新排队'));
  if (deliveries.error && !deliveries.data) return <ErrorBlock error={deliveries.error} onRetry={deliveries.reload} />;
  if (!deliveries.data) return <LoadingBlock lines={4} />;
  if (!deliveries.data.length) return <EmptyBlock icon={<ListCheck />} title={t('没有死信投递')} description={t('事件多次投递失败后会停在这里，修好原因后可以重放。')} />;
  return (
    <div className="overflow-x-auto">
      <Table hasHover>
        <TableHeader>
          <TableRow>
            <TableHeaderCell>{t('事件')}</TableHeaderCell>
            <TableHeaderCell>{t('来源 → 接收方')}</TableHeaderCell>
            <TableHeaderCell>{t('尝试')}</TableHeaderCell>
            <TableHeaderCell>{t('最近错误')}</TableHeaderCell>
            <TableHeaderCell className="text-end">{t('操作')}</TableHeaderCell>
          </TableRow>
        </TableHeader>
        <TableBody>
          {deliveries.data.map((delivery) => (
            <TableRow key={delivery.deliveryId}>
              <TableCell><span className="font-medium">{delivery.eventType}</span><span className="text-xs text-muted"> v{delivery.eventVersion}</span></TableCell>
              <TableCell>{delivery.producer} → {delivery.consumer}</TableCell>
              <TableCell><span className="tabular-nums">{delivery.attempts}</span></TableCell>
              <TableCell><span className="text-xs text-danger">{delivery.lastErrorCode}</span></TableCell>
              <TableCell className="text-end"><Button isDisabled={busy} label={t('重放')} size="sm" variant="secondary" onClick={() => void replay(delivery)} /></TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </div>
  );
}

function SchedulesTab() {
  const schedules = useLoad((signal) => api<{ schedules: Schedule[] }>('/v1/schedules', { signal }).then((result) => result.schedules), []);
  const [editing, setEditing] = useState<Schedule | null>(null);
  if (schedules.error && !schedules.data) return <ErrorBlock error={schedules.error} onRetry={schedules.reload} />;
  if (!schedules.data) return <LoadingBlock lines={4} />;
  if (!schedules.data.length) return <EmptyBlock icon={<ClockArrowRotateLeft />} title={t('当前没有定时任务')} />;
  return (
    <>
      <div className="overflow-x-auto">
        <Table hasHover>
          <TableHeader>
            <TableRow>
              <TableHeaderCell>{t('任务')}</TableHeaderCell>
              <TableHeaderCell>{t('周期')}</TableHeaderCell>
              <TableHeaderCell>{t('状态')}</TableHeaderCell>
              <TableHeaderCell>{t('下次运行')}</TableHeaderCell>
              <TableHeaderCell className="text-end">{t('操作')}</TableHeaderCell>
            </TableRow>
          </TableHeader>
          <TableBody>
            {schedules.data.map((schedule) => (
              <TableRow key={schedule.scheduleId}>
                <TableCell><span className="font-medium">{schedule.owner} · {schedule.type}</span></TableCell>
                <TableCell><Mono>{schedule.cron}</Mono> <span className="text-xs text-muted">{schedule.timezone}</span></TableCell>
                <TableCell><StatusChip tone={schedule.enabled ? 'success' : 'default'}>{schedule.enabled ? t('启用') : t('停用')}</StatusChip></TableCell>
                <TableCell><span title={fmtDateTime(schedule.nextAt)}>{fmtRelative(schedule.nextAt)}</span></TableCell>
                <TableCell className="text-end"><Button label={t('编辑')} size="sm" variant="ghost" onClick={() => setEditing(schedule)} /></TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      </div>
      {editing && <ScheduleDialog schedule={editing} onClose={() => setEditing(null)} onSaved={() => { setEditing(null); schedules.reload(); }} />}
    </>
  );
}

function ScheduleDialog({ schedule, onClose, onSaved }: { schedule: Schedule; onClose: () => void; onSaved: () => void }) {
  const [form, setForm] = useState({ cron: schedule.cron, timezone: schedule.timezone, enabled: schedule.enabled });
  const { busy, run } = useAction();
  const submit = async () => {
    const done = await run(async () => {
      await api(`/v1/schedules/${encodeURIComponent(schedule.scheduleId)}`, { method: 'PUT', body: { expectedRevision: schedule.revision, ...form }, idempotencyKey: newKey() });
      return true;
    }, t('定时已保存'));
    if (done) onSaved();
  };
  return (
    <PageDialog isForm title={t('编辑定时：{0} · {1}', schedule.owner, schedule.type)} width="min(26rem, 94vw)" onClose={onClose}>
      <form onSubmit={(event) => { event.preventDefault(); void submit(); }}>
        <VStack gap={4}>
          <TextInput isRequired description={t('5 字段 cron，例如 0 3 * * * 表示每天 03:00。')} label={t('周期')} maxLength={200} value={form.cron} onChange={(cron) => setForm({ ...form, cron })} />
          <TextInput isRequired description={t('IANA 时区，例如 Asia/Shanghai。')} label={t('时区')} maxLength={64} value={form.timezone} onChange={(timezone) => setForm({ ...form, timezone })} />
          <SwitchInput isSelected={form.enabled} label={t('启用')} onChange={(enabled) => setForm({ ...form, enabled })} />
          <Notice status="default">{t('错过的运行时刻会合并为最近一次。')}</Notice>
          <HStack gap={2} hAlign="end">
            <Button label={t('取消')} variant="ghost" onClick={onClose} />
            <Button isLoading={busy} label={t('保存')} type="submit" variant="primary" />
          </HStack>
        </VStack>
      </form>
    </PageDialog>
  );
}
