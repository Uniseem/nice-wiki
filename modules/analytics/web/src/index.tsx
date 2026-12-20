import { Button, DialogHeader, Drawer, Icon, SegmentedControl, SegmentedControlItem, Table, TableBody, TableCell, TableHeader, TableHeaderCell, TableRow, Token, VStack } from '@ui/kit';
import { ArrowDownloadRegular as ArrowDownToLine, DataBarVerticalRegular as ChartColumn, CheckmarkCircleRegular as CircleCheck, ErrorCircleRegular as CircleExclamation, ShieldCheckmarkRegular as ShieldCheck } from '@fluentui/react-icons';
import { api, apiClient, Details, EmptyBlock, ErrorBlock, fmtDateTime, fmtNumber, LoadingBlock, MiniStat, Mono, notify, PageHeader, PageTabs, Panel, SelectInput, TextInput, useHasGrant, usePageTab, t } from '@ui';
import { useEffect, useMemo, useState } from 'react';
import Visitors from './Visitors';
import { createAnalyticsClient, problemText, type AuditResult, type ExportKind, type LoadStatisticsResult } from './client';

const client = createAnalyticsClient(apiClient);

// 区间按 UTC 整点；“近 N 天”从当前整点往前推。
function range(hours: number): { from: string; to: string } {
  const end = new Date();
  end.setUTCMinutes(0, 0, 0);
  end.setUTCHours(end.getUTCHours() + 1);
  return { from: new Date(end.getTime() - hours * 3600_000).toISOString(), to: end.toISOString() };
}

// 审计里常见动作的可读名称；没列出的显示原始动作键。
const actionLabels: Record<string, string> = {
  'content.createDocument': t('新建文档'),
  'content.updateDocumentMetadata': t('修改文档信息'),
  'content.saveDraft': t('保存草稿'),
  'content.publishDocument': t('发布文档'),
  'content.withdrawDocument': t('撤回发布'),
  'content.trashDocument': t('移入回收站'),
  'content.restoreDocument': t('从回收站恢复'),
  'content.purgeDocuments': t('彻底删除文档'),
  'content.moveDocument': t('移动文档'),
  'content.reorderChildren': t('调整文档顺序'),
  'content.rollbackPublishedRevision': t('回滚到历史版本'),
  'content.acquireEditLock': t('打开文档编辑'),
  'content.releaseEditLock': t('结束文档编辑'),
  'content.forceReleaseEditLock': t('强制解除编辑锁'),
  'content.createPreviewGrant': t('预览草稿'),
  'media.beginUpload': t('开始上传文件'),
  'media.completeUpload': t('完成上传'),
  'media.proposeManualCleanup': t('生成资源清理计划'),
  'media.confirmManualCleanup': t('确认资源清理'),
  'media.cancelManualCleanup': t('撤销资源清理'),
  'identity.registerFirstSuperadmin': t('注册超级管理员'),
  'identity.createSession': t('登录'),
  'identity.revokeSession': t('撤销登录会话'),
  'identity.changePassword': t('修改密码'),
  'identity.createAccount': t('新建子账号'),
  'identity.setAccountPermissions': t('修改账号权限'),
  'identity.setAccountStatus': t('修改账号状态'),
  'identity.resetAccountPassword': t('重置账号密码'),
  'identity.createMCPToken': t('签发 MCP 令牌'),
  'identity.revokeMCPToken': t('撤销 MCP 令牌'),
  'site-config.initializeSite': t('初始化站点'),
  'site-config.updateSiteConfig': t('修改站点基本信息'),
  'site-config.updateBranding': t('修改品牌'),
  'site-config.updateHome': t('修改首页'),
  'site-config.updateBanner': t('修改公告横幅'),
  'site-config.updateFooter': t('修改页脚'),
  'site-config.updateAppearance': t('修改站点外观'),
  'site-config.installTheme': t('安装主题包'),
  'site-config.installMarketTheme': t('从市场安装主题'),
  'site-config.deleteTheme': t('删除主题包'),
  'localization.putLanguage': t('修改语言设置'),
  'localization.setLanguageEnabled': t('切换语言启用状态'),
  'localization.putGlossaryTerm': t('修改术语'),
  'localization.deleteGlossaryTerm': t('删除术语'),
  'localization.putInterfaceString': t('修改界面词条'),
  'localization.requestInterfaceTranslation': t('翻译界面词条'),
  'knowledge.putIndexConfig': t('修改知识索引配置'),
  'knowledge.createBuild': t('触发知识索引构建'),
  'knowledge.refreshSiteOverview': t('刷新全站概括'),
  'memory.createEntry': t('新建长期记忆'),
  'memory.updateEntry': t('修改长期记忆'),
  'memory.archiveEntry': t('归档长期记忆'),
  'qa.putQaPolicy': t('修改问答策略'),
  'traffic-guard.updatePolicy': t('修改防滥用策略'),
  'traffic-guard.createBan': t('新建禁令'),
  'traffic-guard.revokeBan': t('撤销禁令'),
  'model-gateway.putProvider': t('修改模型供应方'),
  'model-gateway.putModel': t('修改模型'),
  'model-gateway.putCredential': t('配置模型密钥'),
  'model-gateway.rotateCredential': t('轮换模型密钥'),
  'model-gateway.setProviderCredentialEnabled': t('切换模型密钥状态'),
  'portal.sendHermesMessage': t('发送 Hermes 指令'),
  'portal.restartHermes': t('重启 Hermes'),
};

function ActionName({ action }: { action: string }) {
  const label = actionLabels[action];
  return label ? <span className="flex flex-col"><span>{label}</span><span className="font-mono text-xs text-muted">{action}</span></span> : <Mono>{action}</Mono>;
}

const presets: Record<string, [string, number]> = { day: [t('近 24 小时'), 24], week: [t('近 7 天'), 24 * 7], month: [t('近 30 天'), 24 * 30] };

export default function AnalyticsPage() {
  const canStats = useHasGrant('stats.read');
  const canAudit = useHasGrant('audit.read');
  const available = [...(canStats ? ['visitors', 'stats'] : []), ...(canAudit ? ['audit'] : [])];
  const [tab, setTab] = usePageTab(available[0], available);
  return (
    <VStack gap={6}>
      <PageHeader title={t('访问统计')} />
      {!available.length ? <EmptyBlock icon={<ChartColumn />} title={t('当前账号没有统计或审计的读取权限')} /> : (
        <PageTabs label={t('统计')} value={tab} onChange={setTab} tabs={[
          ...(canStats ? [
            { id: 'visitors', label: t('访客'), content: <Visitors /> },
            { id: 'stats', label: t('访问'), content: <StatsTab /> },
          ] : []),
          ...(canAudit ? [{ id: 'audit', label: t('管理审计'), content: <AuditTab /> }] : []),
        ]} />
      )}
    </VStack>
  );
}

async function download(kind: ExportKind, from: string, to: string) {
  try {
    const exported = await client.RequestExport({ kind, from, to, operationId: crypto.randomUUID() }, new AbortController().signal);
    await client.DownloadAuthorizedExport({ exportId: exported.exportId, kind: exported.kind }, new AbortController().signal);
    notify.success(t('已导出'), t('链接到期：{0}', fmtDateTime(exported.expiresAt)));
  } catch (problem) {
    notify.error(t('导出失败'), problemText(problem));
  }
}

function StatsTab() {
  const [preset, setPreset] = useState('week');
  const [result, setResult] = useState<LoadStatisticsResult | null>(null);
  const [error, setError] = useState<unknown>(null);
  const [loading, setLoading] = useState(false);
  const [view, setView] = useState<'docs' | 'hours'>('docs');
  const [titles, setTitles] = useState<Map<string, string>>(new Map());
  const [page, setPage] = useState(0);
  const window_ = useMemo(() => range(presets[preset][1]), [preset]);

  useEffect(() => {
    const controller = new AbortController();
    setLoading(true);
    setError(null);
    client.LoadStatistics(window_, controller.signal).then((data) => { setResult(data); setPage(0); }).catch((problem) => { if (!controller.signal.aborted) setError(problem); }).finally(() => setLoading(false));
    return () => controller.abort();
  }, [window_]);

  useEffect(() => {
    api<{ documents: { documentId: string; title: string }[] }>('/v1/tree').then((tree) => setTitles(new Map(tree.documents.map((doc) => [doc.documentId, doc.title])))).catch(() => {});
  }, []);

  const byDoc = useMemo(() => {
    const map = new Map<string, { documentId: string; views: number; visits: number; locales: Set<string> }>();
    for (const row of result?.rows ?? []) {
      const entry = map.get(row.documentId) ?? { documentId: row.documentId, views: 0, visits: 0, locales: new Set<string>() };
      entry.views += row.views;
      entry.visits += row.visits;
      entry.locales.add(row.locale);
      map.set(row.documentId, entry);
    }
    return [...map.values()].sort((a, b) => b.views - a.views);
  }, [result]);
  const totals = byDoc.reduce((sum, row) => ({ views: sum.views + row.views, visits: sum.visits + row.visits }), { views: 0, visits: 0 });
  const hours = result?.rows.slice(page * 100, (page + 1) * 100) ?? [];

  return (
    <div className="flex flex-col gap-5">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <SegmentedControl label={t('区间')} size="sm" value={preset} onChange={setPreset}>
          {Object.entries(presets).map(([key, [label]]) => <SegmentedControlItem key={key} label={label} value={key} />)}
        </SegmentedControl>
        <Button icon={<Icon icon={ArrowDownToLine} />} isDisabled={!result} label={t('访问 CSV')} size="sm" variant="secondary" onClick={() => void download('pages', result!.fromUTC, result!.toUTC)} />
      </div>
      {error ? <ErrorBlock error={error} /> : !result || loading ? <LoadingBlock lines={5} /> : (
        <>
          <div className="grid gap-3 sm:grid-cols-3">
            <MiniStat label={t('浏览量（PV）')} value={fmtNumber(totals.views)} />
            <MiniStat label={t('访次')} value={fmtNumber(totals.visits)} />
            <MiniStat label={t('有访问的文档')} value={fmtNumber(byDoc.length)} />
          </div>
          <p className="text-xs text-muted">
            {t('访次在每个小时内去重，跨小时相加不代表独立访客。访问水位 {0} · 漏数 {1}', result.watermark, result.dropCount)}
          </p>
          <Panel
            title={view === 'docs' ? t('热门文档') : t('按小时明细')}
            actions={<SelectInput aria-label={t('视图')} className="w-36" options={[{ value: 'docs', label: t('按文档') }, { value: 'hours', label: t('按小时') }]} value={view} onChange={(value) => setView(value as 'docs' | 'hours')} variant="primary" />}
          >
            {!result.rows.length ? <EmptyBlock icon={<ChartColumn />} title={t('这个区间还没有访问数据')} description={t('统计按小时聚合，新访问稍后才会出现。')} /> : view === 'docs' ? (
              <div className="overflow-x-auto">
                <Table hasHover>
                  <TableHeader>
                    <TableRow>
                      <TableHeaderCell>{t('文档')}</TableHeaderCell>
                      <TableHeaderCell>{t('语言')}</TableHeaderCell>
                      <TableHeaderCell className="text-end">{t('浏览量')}</TableHeaderCell>
                      <TableHeaderCell className="text-end">{t('访次')}</TableHeaderCell>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {byDoc.slice(0, 50).map((row) => (
                      <TableRow key={row.documentId}>
                        <TableCell>{titles.get(row.documentId) ?? (titles.size ? t('已撤回或删除的文档') : <Mono>{row.documentId}</Mono>)}</TableCell>
                        <TableCell><span className="flex flex-wrap gap-1">{[...row.locales].map((locale) => <Token key={locale} label={locale} size="sm" />)}</span></TableCell>
                        <TableCell className="text-end"><span className="tabular-nums">{fmtNumber(row.views)}</span></TableCell>
                        <TableCell className="text-end"><span className="tabular-nums">{fmtNumber(row.visits)}</span></TableCell>
                      </TableRow>
                    ))}
                  </TableBody>
                </Table>
              </div>
            ) : (
              <>
                <div className="overflow-x-auto">
                  <Table hasHover>
                    <TableHeader>
                      <TableRow>
                        <TableHeaderCell>{t('小时')}</TableHeaderCell>
                        <TableHeaderCell>{t('文档')}</TableHeaderCell>
                        <TableHeaderCell>{t('语言')}</TableHeaderCell>
                        <TableHeaderCell className="text-end">PV</TableHeaderCell>
                        <TableHeaderCell className="text-end">{t('访次')}</TableHeaderCell>
                      </TableRow>
                    </TableHeader>
                    <TableBody>
                      {hours.map((row) => (
                        <TableRow key={row.periodStart + row.documentId + row.locale}>
                          <TableCell>{fmtDateTime(row.periodStart)}</TableCell>
                          <TableCell>{titles.get(row.documentId) ?? (titles.size ? t('已撤回或删除的文档') : <Mono>{row.documentId}</Mono>)}</TableCell>
                          <TableCell>{row.locale}</TableCell>
                          <TableCell className="text-end"><span className="tabular-nums">{row.views}</span></TableCell>
                          <TableCell className="text-end"><span className="tabular-nums">{row.visits}</span></TableCell>
                        </TableRow>
                      ))}
                    </TableBody>
                  </Table>
                </div>
                {result.rows.length > 100 && (
                  <div className="flex items-center justify-center gap-3 text-sm text-muted">
                    <Button isDisabled={page === 0} label={t('上一页')} size="sm" variant="ghost" onClick={() => setPage(page - 1)} />
                    {t('第 {0} / {1} 页', page + 1, Math.ceil(result.rows.length / 100))}
                    <Button isDisabled={(page + 1) * 100 >= result.rows.length} label={t('下一页')} size="sm" variant="ghost" onClick={() => setPage(page + 1)} />
                  </div>
                )}
              </>
            )}
          </Panel>
        </>
      )}
    </div>
  );
}

function AuditTab() {
  const [preset, setPreset] = useState('week');
  const [action, setAction] = useState('');
  const [cursors, setCursors] = useState<string[]>(['']);
  const [items, setItems] = useState<AuditResult[] | null>(null);
  const [next, setNext] = useState('');
  const [error, setError] = useState<unknown>(null);
  const [loading, setLoading] = useState(false);
  const [detail, setDetail] = useState<AuditResult | null>(null);
  const window_ = useMemo(() => range(presets[preset][1]), [preset]);
  const [names, setNames] = useState<Map<string, string>>(new Map());
  useEffect(() => {
    type Named = { accountId: string; accountName: string };
    void Promise.all([
      api<{ account: Named }>('/v1/self').then((result) => [result.account]).catch(() => [] as Named[]),
      api<{ accounts: Named[] }>('/v1/accounts?limit=100').then((result) => result.accounts).catch(() => [] as Named[]),
    ]).then(([self, others]) => setNames(new Map([...self, ...others].map((account) => [account.accountId, account.accountName]))));
  }, []);
  const actorOf = (id: string) => names.get(id) ?? <Mono>{id}</Mono>;

  const load = async (cursor: string) => {
    setLoading(true);
    setError(null);
    try {
      const signal = new AbortController().signal;
      const page = await client.LoadAuditPage({ cursor, limit: 20, action: action.trim() || undefined, from: window_.from, to: window_.to }, signal);
      setItems(await Promise.all(page.auditIds.map((id) => client.ReadAudit(id, signal))));
      setNext(page.nextCursor);
    } catch (problem) { setError(problem); } finally { setLoading(false); }
  };
  useEffect(() => { setCursors(['']); void load(''); }, [window_]);

  return (
    <div className="flex flex-col gap-5">
      <form className="flex flex-wrap items-end gap-3" onSubmit={(event) => { event.preventDefault(); setCursors(['']); void load(''); }}>
        <SelectInput className="w-36" label={t('区间')} options={Object.entries(presets).map(([value, [label]]) => ({ value, label }))} value={preset} onChange={setPreset} variant="primary" />
        <TextInput className="w-56" label={t('动作')} placeholder={t('留空查看全部')} value={action} onChange={setAction} variant="primary" />
        <Button isLoading={loading} label={t('查询')} type="submit" variant="secondary" />
        <span className="flex-1" />
        <Button icon={<Icon icon={ArrowDownToLine} />} label={t('导出审计 CSV')} variant="secondary" onClick={() => void download('audits', window_.from, window_.to)} />
      </form>
      {error ? <ErrorBlock error={error} /> : !items ? <LoadingBlock lines={5} /> : !items.length ? (
        <EmptyBlock icon={<ShieldCheck />} title={t('当前条件没有审计记录')} description={t('默认保留 180 天。')} />
      ) : (
        <div className="overflow-x-auto">
          <Table hasHover>
            <TableHeader>
              <TableRow>
                <TableHeaderCell>{t('时间')}</TableHeaderCell>
                <TableHeaderCell>{t('动作')}</TableHeaderCell>
                <TableHeaderCell>{t('主体')}</TableHeaderCell>
                <TableHeaderCell>{t('结果')}</TableHeaderCell>
                <TableHeaderCell>{t('链校验')}</TableHeaderCell>
                <TableHeaderCell className="text-end">{t('操作')}</TableHeaderCell>
              </TableRow>
            </TableHeader>
            <TableBody>
              {items.map((item) => (
                <TableRow key={item.auditJSON.auditId}>
                  <TableCell>{fmtDateTime(item.auditJSON.occurredAt)}</TableCell>
                  <TableCell><ActionName action={item.auditJSON.action} /></TableCell>
                  <TableCell>{actorOf(item.auditJSON.actorId)}</TableCell>
                  <TableCell>{item.auditJSON.resultCode}</TableCell>
                  <TableCell>{item.chainValid ? <Token color="green" icon={<Icon icon={CircleCheck} />} label={t('通过')} size="sm" /> : <Token color="red" icon={<Icon icon={CircleExclamation} />} label={t('未通过')} size="sm" />}</TableCell>
                  <TableCell className="text-end"><Button label={t('详情')} size="sm" variant="ghost" onClick={() => setDetail(item)} /></TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      )}
      {(cursors.length > 1 || next) && (
        <div className="flex justify-center gap-3">
          <Button isDisabled={cursors.length <= 1 || loading} label={t('上一页')} size="sm" variant="ghost" onClick={() => { const previous = cursors.slice(0, -1); setCursors(previous); void load(previous[previous.length - 1]); }} />
          <Button isDisabled={!next || loading} label={t('下一页')} size="sm" variant="ghost" onClick={() => { setCursors([...cursors, next]); void load(next); }} />
        </div>
      )}
      {detail && (
        <Drawer isOpen label={t('审计详情')} padding={5} width={520} onOpenChange={(open) => { if (!open) setDetail(null); }}>
          <VStack gap={4}>
            <DialogHeader className="p-0" hasDivider={false} title={t('审计详情')} onOpenChange={(open) => { if (!open) setDetail(null); }} />
            {detail.chainValid ? <Token color="green" icon={<Icon icon={CircleCheck} />} label={t('本条内容与前驱链校验通过')} /> : <Token color="red" icon={<Icon icon={CircleExclamation} />} label={t('链完整性校验未通过，请核查')} />}
            <Details items={[
              [t('动作'), <ActionName action={detail.auditJSON.action} />], [t('主体'), actorOf(detail.auditJSON.actorId)], [t('资源'), <Mono>{detail.auditJSON.resourceId}</Mono>],
              [t('结果'), detail.auditJSON.resultCode], [t('发生时间'), fmtDateTime(detail.auditJSON.occurredAt)],
            ]} />
            <pre className="max-h-96 overflow-auto rounded-xl bg-surface-secondary p-3 font-mono text-xs leading-5">{JSON.stringify(detail.auditJSON, null, 2)}</pre>
          </VStack>
        </Drawer>
      )}
    </div>
  );
}
