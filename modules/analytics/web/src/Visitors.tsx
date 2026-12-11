import { Button } from '@astryxdesign/core/Button';
import { DialogHeader } from '@astryxdesign/core/Dialog';
import { Drawer } from '@astryxdesign/core/Drawer';
import { VStack } from '@astryxdesign/core/Layout';
import { Table, TableBody, TableCell, TableHeader, TableHeaderCell, TableRow } from '@astryxdesign/core/Table';
import { api, EmptyBlock, ErrorBlock, fmtDateTime, fmtNumber, LoadingBlock, MiniStat, Panel, SelectInput, useLoad, t } from '@ui';
import { useMemo, useState } from 'react';

type Visitor = { visitorId: string; ip: string; userAgent: string; device: string; browser: string; os: string; country: string; firstSeen: string; lastSeen: string; pageViews: number; activities: number };
type Activity = { id: string; documentId: string; locale: string; eventType: string; ip: string; userAgent: string; occurredAt: string; referrerDomain: string };
type Result = { visitors: Visitor[]; activities: Activity[]; totalVisitors: number; pageViews: number; pageInfo: { hasMore: boolean; nextCursor?: string } };
const eventLabels: Record<string, string> = { 'page-view': t('浏览页面'), 'navigation-click': t('点击导航'), 'qa-ask': t('提问'), search: t('搜索') };
const deviceLabels: Record<string, string> = { desktop: t('电脑'), mobile: t('手机'), tablet: t('平板') };

export default function Visitors() {
  const [days, setDays] = useState('7');
  const [cursor, setCursor] = useState('');
  const [selected, setSelected] = useState<Visitor | null>(null);
  const interval = useMemo(() => { const to = new Date(); return new URLSearchParams({ from: new Date(to.getTime() - Number(days) * 86400_000).toISOString(), to: to.toISOString() }).toString(); }, [days]);
  const visitors = useLoad((signal) => api<Result>(`/v1/statistics/visitors?${interval}&limit=30${cursor ? `&cursor=${encodeURIComponent(cursor)}` : ''}`, { signal }), [interval, cursor]);
  return <div className="flex flex-col gap-5">
    <div className="flex flex-wrap items-end justify-between gap-3">
      <SelectInput label={t('时间范围')} value={days} onChange={(value) => { setDays(value); setCursor(''); }} options={[{ value: '1', label: t('近 24 小时') }, { value: '7', label: t('近 7 天') }, { value: '30', label: t('近 30 天') }]} />
      <Button label={t('刷新')} variant="secondary" onClick={visitors.reload} />
    </div>
    <p className="text-sm text-muted">{t('按站内访客标识去重，同一访客跨页面和跨天只计一次。活动、IP 和设备信息保留 30 天。')}</p>
    {visitors.error ? <ErrorBlock error={visitors.error} onRetry={visitors.reload} /> : !visitors.data ? <LoadingBlock lines={5} /> : <>
      <div className="grid gap-4 sm:grid-cols-2"><MiniStat label={t('独立访客')} value={fmtNumber(visitors.data.totalVisitors)} /><MiniStat label={t('浏览量')} value={fmtNumber(visitors.data.pageViews)} /></div>
      {!visitors.data.visitors.length ? <EmptyBlock title={t('暂无访客记录')} /> : (
        <div className="overflow-x-auto">
          <Table hasHover>
            <TableHeader>
              <TableRow>
                <TableHeaderCell>{t('访客')}</TableHeaderCell>
                <TableHeaderCell>IP</TableHeaderCell>
                <TableHeaderCell>{t('设备')}</TableHeaderCell>
                <TableHeaderCell>{t('浏览量')}</TableHeaderCell>
                <TableHeaderCell>{t('最近活动')}</TableHeaderCell>
                <TableHeaderCell>{t('操作')}</TableHeaderCell>
              </TableRow>
            </TableHeader>
            <TableBody>
              {visitors.data.visitors.map((visitor) => (
                <TableRow key={visitor.visitorId}>
                  <TableCell><span className="font-mono text-xs" title={visitor.visitorId}>{visitor.visitorId.slice(0, 12)}</span></TableCell>
                  <TableCell><span className="select-all font-mono text-xs">{visitor.ip}</span>{visitor.country && <span className="ms-2 text-xs text-muted">{visitor.country}</span>}</TableCell>
                  <TableCell><span title={visitor.userAgent}>{deviceLabels[visitor.device] ?? visitor.device} · {visitor.os} · {visitor.browser}</span></TableCell>
                  <TableCell>{fmtNumber(visitor.pageViews)}</TableCell>
                  <TableCell>{fmtDateTime(visitor.lastSeen)}</TableCell>
                  <TableCell><Button label={t('查看活动')} size="sm" variant="secondary" onClick={() => setSelected(visitor)} /></TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      )}
      <div className="flex justify-end gap-2">
        {cursor && <Button label={t('第一页')} variant="ghost" onClick={() => setCursor('')} />}
        {visitors.data.pageInfo.hasMore && <Button label={t('下一页')} variant="secondary" onClick={() => setCursor(visitors.data!.pageInfo.nextCursor ?? '')} />}
      </div>
    </>}
    {selected && <VisitorDetails visitor={selected} interval={interval} onClose={() => setSelected(null)} />}
  </div>;
}

function VisitorDetails({ visitor, interval, onClose }: { visitor: Visitor; interval: string; onClose: () => void }) {
  const [cursor, setCursor] = useState('');
  const activities = useLoad((signal) => api<Result>(`/v1/statistics/visitors?${interval}&visitorId=${encodeURIComponent(visitor.visitorId)}&limit=50${cursor ? `&cursor=${encodeURIComponent(cursor)}` : ''}`, { signal }), [visitor.visitorId, interval, cursor]);
  return (
    <Drawer isOpen label={t('访客活动')} padding={5} width={640} onOpenChange={(open) => { if (!open) onClose(); }}>
      <VStack gap={5}>
        <DialogHeader className="p-0" hasDivider={false} title={t('访客活动')} onOpenChange={(open) => { if (!open) onClose(); }} />
        <Panel title={t('设备')}>
          <dl className="space-y-2 text-sm">
            <div className="break-all font-mono">{visitor.visitorId}</div>
            <div>IP: <span className="select-all">{visitor.ip}</span></div>
            <div>{visitor.os} · {visitor.browser}</div>
            <div className="break-all text-xs text-muted">{visitor.userAgent}</div>
            <div>{t('首次活动')}: {fmtDateTime(visitor.firstSeen)}</div>
          </dl>
        </Panel>
        {activities.error ? <ErrorBlock error={activities.error} onRetry={activities.reload} /> : !activities.data ? <LoadingBlock lines={5} /> : <>
          <ol className="flex flex-col gap-3">
            {activities.data.activities.map((activity) => (
              <li key={activity.id} className="rounded-xl border border-border p-3 text-sm">
                <div className="flex justify-between gap-2"><strong>{eventLabels[activity.eventType] ?? activity.eventType}</strong><time className="text-xs text-muted">{fmtDateTime(activity.occurredAt)}</time></div>
                <p className="mt-2 break-all font-mono text-xs">{activity.documentId === 'home' ? t('首页') : activity.documentId} · {activity.locale}</p>
                <p className="mt-1 text-xs text-muted">{activity.ip}{activity.referrerDomain ? ` · ${activity.referrerDomain}` : ''}</p>
              </li>
            ))}
          </ol>
          {activities.data.pageInfo.hasMore && <Button label={t('下一页')} variant="secondary" onClick={() => setCursor(activities.data!.pageInfo.nextCursor ?? '')} />}
        </>}
      </VStack>
    </Drawer>
  );
}
