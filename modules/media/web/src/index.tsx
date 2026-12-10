import { Button } from '@astryxdesign/core/Button';
import { Dialog, DialogHeader } from '@astryxdesign/core/Dialog';
import { Icon } from '@astryxdesign/core/Icon';
import { HStack, VStack } from '@astryxdesign/core/Layout';
import { Link } from '@astryxdesign/core/Link';
import { SegmentedControl, SegmentedControlItem } from '@astryxdesign/core/SegmentedControl';
import { StatusDot } from '@astryxdesign/core/StatusDot';
import { Table, useTableSelection, useTableSelectionState, type TableColumn } from '@astryxdesign/core/Table';
import { Heading, Text } from '@astryxdesign/core/Text';
import { Picture } from '@gravity-ui/icons';
import { api, confirmAction, EmptyBlock, ErrorBlock, fmtBytes, fmtDateTime, LoadingBlock, Mono, navigate, Notice, PageHeader, PageTabs, Panel, SelectInput, useAction, useHasGrant, useLoad, usePageTab, type AssetRef, t } from '@ui';
import { useEffect, useState, type MouseEvent } from 'react';
import { assetId, AssetThumbnail, LibraryBrowser, type Asset } from './LibraryBrowser';

type Plan = { planId: string; confirmationHash: string; revision: number; assets: AssetRef[]; historyAffectedDocumentIds: string[]; state: string; notBefore: string };
type Reference = { sourceObjectId: string; sourceService: string; sourceRevisionId: string };
type Snapshot = { currentReferences: Reference[]; historyReferences: Reference[] };
type AssetPage = { assets: Asset[]; pageInfo?: { nextCursor?: string | null } };

const kinds: Record<string, string> = { image: t('图片'), attachment: t('附件'), video: t('视频'), drawing_scene: t('画板场景'), drawing_svg: t('画板图像'), platform_cover: t('平台封面') };
const states = {
  uploading: { label: t('上传中'), variant: 'neutral' },
  validating: { label: t('校验中'), variant: 'neutral' },
  blocked: { label: t('已拦截'), variant: 'error' },
  delete_pending: { label: t('待删除'), variant: 'warning' },
  deleted: { label: t('已删除'), variant: 'error' },
} as const;
const planStates: Record<string, string> = { proposed: t('待确认'), confirmed: t('等待删除'), waiting: t('等待删除') };

export default function LibraryPage() {
  const [tab, setTab] = usePageTab('library', ['library', 'cleanup']);
  const canManage = useHasGrant('media.manage');
  return (
    <>
      <PageHeader title={t('资源库')} />
      {canManage ? <PageTabs label={t('资源库')} value={tab} onChange={setTab} tabs={[
        { id: 'library', label: t('全部资源'), content: <LibraryBrowser /> },
        { id: 'cleanup', label: t('引用与清理'), content: <CleanupPage /> },
      ]} /> : <LibraryBrowser />}
    </>
  );
}

function CleanupPage() {
  const [scope, setScope] = useState('unused');
  const [kind, setKind] = useState('all');
  const [revision, setRevision] = useState(0);
  const plans = useLoad((signal) => api<{ plans: Plan[] }>('/v1/cleanup-plans', { signal }).then((result) => result.plans), []);
  const { busy, run } = useAction();

  const propose = async (assets: Asset[]) => {
    const done = await run(async () => {
      await api('/v1/cleanup-plans', { method: 'POST', body: { assets: assets.map((asset) => asset.ref) } });
      plans.reload();
      return true;
    }, t('清理计划已生成，请检查后确认。'));
    return Boolean(done);
  };

  const confirmPlan = async (plan: Plan) => {
    const risky = plan.historyAffectedDocumentIds.length > 0;
    const ok = await confirmAction({
      title: t('删除这 {0} 个资源？', plan.assets.length),
      body: risky ? t('其中有资源仍被 {0} 篇文档的历史版本引用，删除后回滚到那些版本会缺少文件。删除会在 24 小时的迟到引用保护窗口之后执行。', plan.historyAffectedDocumentIds.length)
        : t('删除会在 24 小时的迟到引用保护窗口之后执行，在此之前重新被引用的资源会被保留。'),
      confirmLabel: risky ? t('接受风险并删除') : t('确认删除'), tone: 'danger',
    });
    if (!ok) return;
    await run(async () => {
      await api(`/v1/cleanup-plans/${plan.planId}:confirm`, { method: 'POST', body: {
        confirmationHash: plan.confirmationHash, acknowledgeHistoryLoss: risky, expectedRevision: plan.revision,
      } });
      plans.reload();
      setRevision((value) => value + 1);
    }, t('已确认，保护窗口结束后删除'));
  };

  const cancelPlan = (plan: Plan) => run(async () => {
    await api(`/v1/cleanup-plans/${plan.planId}`, { method: 'DELETE', body: {} });
    plans.reload();
    setRevision((value) => value + 1);
  }, plan.state === 'proposed' ? t('已放弃清理计划') : t('已撤销，这些资源不会被删除'));

  return (
    <VStack gap={5}>
      <HStack wrap="wrap" align="center" hAlign="between" gap={3}>
        <SegmentedControl label={t('资源范围')} value={scope} onChange={setScope}>
          <SegmentedControlItem value="all" label={t('全部资源')} />
          <SegmentedControlItem value="unused" label={t('未被引用')} />
        </SegmentedControl>
        <SelectInput aria-label={t('类别')} className="w-44" value={kind} onChange={setKind}
          options={[{ value: 'all', label: t('全部类别') }, ...Object.entries(kinds).map(([value, label]) => ({ value, label }))]} />
      </HStack>
      {scope === 'unused' && <Notice status="accent">{t('这里只列当前没有任何文档或站点设置引用的资源。勾选后生成清理计划；仍被历史版本引用的会单独提示风险。')}</Notice>}
      {!!plans.error && <ErrorBlock error={plans.error} onRetry={plans.reload} />}
      {!!plans.data?.length && (
        <Panel title={t('清理计划')} description={t('确认后要等 24 小时保护窗口结束才真正删除，在此之前可以撤销。')}>
          <VStack gap={3} className="divide-y divide-[var(--color-border)]">
            {plans.data.map((plan) => (
              <HStack key={plan.planId} align="center" hAlign="between" wrap="wrap" gap={3} className="pb-3 last:pb-0">
                <VStack gap={1}>
                  <HStack wrap="wrap" align="center" gap={2}>
                    <AssetStatus label={planStates[plan.state] ?? plan.state} variant={plan.state === 'proposed' ? 'neutral' : 'warning'} />
                    <Text>{t('共 {0} 个资源{1}。', plan.assets.length, plan.historyAffectedDocumentIds.length ? t('，历史版本涉及 {0} 篇文档', plan.historyAffectedDocumentIds.length) : '')}</Text>
                    <Text color="secondary">{fmtBytes(plan.assets.reduce((sum, asset) => sum + asset.byteSize, 0))}</Text>
                  </HStack>
                  {plan.state !== 'proposed' && <Text type="supporting" color="secondary">{t('将在 {0} 之后删除。', fmtDateTime(plan.notBefore))}</Text>}
                </VStack>
                <HStack gap={2}>
                  {plan.state === 'proposed' ? <>
                    <Button label={t('放弃计划')} isDisabled={busy} size="sm" variant="secondary" onClick={() => void cancelPlan(plan)} />
                    <Button label={t('确认清理')} isDisabled={busy} size="sm" variant="destructive" onClick={() => void confirmPlan(plan)} />
                  </> : <Button label={t('撤销删除')} isDisabled={busy} size="sm" variant="secondary" onClick={() => void cancelPlan(plan)} />}
                </HStack>
              </HStack>
            ))}
          </VStack>
        </Panel>
      )}
      <CleanupAssets key={`${scope}:${kind}:${revision}`} unused={scope === 'unused'} kind={kind} busy={busy} onPropose={propose} />
    </VStack>
  );
}

function CleanupAssets({ unused, kind, busy, onPropose }: { unused: boolean; kind: string; busy: boolean; onPropose: (assets: Asset[]) => Promise<boolean> }) {
  const [selected, setSelected] = useState(new Set<string>());
  const [cursor, setCursor] = useState('');
  const [assets, setAssets] = useState<Asset[]>([]);
  const [refs, setRefs] = useState<{ asset: Asset; snapshot: Snapshot; titles: Map<string, string> } | null>(null);
  const details = useAction();
  const page = useLoad(async (signal) => {
    const query = new URLSearchParams({ limit: '40' });
    if (kind !== 'all') query.set('kind', kind);
    if (cursor) query.set('cursor', cursor);
    return { cursor, result: await api<AssetPage>(`/v1/assets${unused ? '/unused' : ''}?${query}`, { signal }) };
  }, [cursor, unused, kind]);
  const currentPage = page.data?.result;
  const pageCursor = page.data?.cursor;
  useEffect(() => {
    if (currentPage) setAssets((current) => {
      if (!pageCursor) return currentPage.assets;
      const existing = new Set(current.map(assetId));
      return [...current, ...currentPage.assets.filter((asset) => !existing.has(assetId(asset)))];
    });
  }, [currentPage, pageCursor]);

  const chosen = assets.filter((asset) => selected.has(assetId(asset)));
  const { selectionConfig } = useTableSelectionState({ data: assets, idKey: assetId, selectedKeys: selected, setSelectedKeys: setSelected });
  const selection = useTableSelection({ ...selectionConfig, getRowLabel: (asset: Asset) => asset.originalName });

  const showReferences = (asset: Asset) => details.run(async () => {
    const [result, titles] = await Promise.all([
      api<{ snapshot: Snapshot }>(`/v1/assets/${assetId(asset)}/references`),
      api<{ documents: { documentId: string; title: string }[] }>('/v1/tree')
        .then((tree) => new Map(tree.documents.map((doc) => [doc.documentId, doc.title])))
        .catch(() => new Map<string, string>()),
    ]);
    setRefs({ asset, snapshot: result.snapshot, titles });
  });

  const columns: TableColumn<Asset>[] = [
    { key: 'originalName', header: t('资源'), renderCell: (asset) => (
      <HStack align="center" gap={3} className="min-w-0">
        <AssetThumbnail asset={asset} />
        <VStack gap={0} className="min-w-0">
          <Text type="label" className="break-all">{asset.originalName}</Text>
          <Text type="supporting" color="secondary">{asset.ref.mediaType}</Text>
        </VStack>
      </HStack>
    ) },
    { key: 'kind', header: t('类别'), renderCell: (asset) => {
      const status = states[asset.state as keyof typeof states];
      return <VStack gap={1}><Text>{kinds[asset.kind] ?? asset.kind}</Text>{status && <AssetStatus {...status} />}</VStack>;
    } },
    { key: 'size', header: t('大小'), renderCell: (asset) => fmtBytes(asset.ref.byteSize) },
    { key: 'createdAt', header: t('上传时间'), renderCell: (asset) => fmtDateTime(asset.createdAt) },
    { key: 'references', header: t('引用'), align: 'end', renderCell: (asset) => (
      <Button label={t('查看')} size="sm" variant="secondary" isDisabled={details.busy} onClick={() => void showReferences(asset)} />
    ) },
  ];
  const closeRefs = (open: boolean) => { if (!open) setRefs(null); };

  return (
    <VStack gap={3}>
      {!!page.error && <ErrorBlock error={page.error} onRetry={page.reload} />}
      {!assets.length ? (page.loading ? <LoadingBlock lines={5} /> : !page.error && !currentPage?.pageInfo?.nextCursor && (
        <EmptyBlock icon={<Icon icon={Picture} />} title={unused ? t('没有未被引用的资源') : t('还没有资源')}
          description={unused ? undefined : t('在文档编辑器里插入图片、视频或附件后，会出现在这里。')} />
      )) : (
        <>
          {unused && <HStack align="center" gap={3} wrap="wrap">
            <Text color="secondary">{t('已选 {0} 项', chosen.length)}</Text>
            <Button label={t('为选中的资源生成清理计划')} isDisabled={busy || !chosen.length} size="sm" variant="secondary"
              onClick={async () => { if (await onPropose(chosen)) setSelected(new Set()); }} />
          </HStack>}
          <Table aria-label={t('资源列表')} idKey={assetId} data={assets} columns={columns} plugins={unused ? { selection } : undefined} hasHover />
        </>
      )}
      {currentPage?.pageInfo?.nextCursor && <HStack hAlign="center">
        <Button label={t('加载更多')} isLoading={page.loading} variant="secondary"
          onClick={() => setCursor(currentPage.pageInfo?.nextCursor ?? '')} />
      </HStack>}
      {refs && (
        <Dialog isOpen onOpenChange={closeRefs} width="min(36rem, 94vw)" padding={5}>
          <VStack gap={5}>
            <DialogHeader title={t('“{0}”的引用', refs.asset.originalName)} className="p-0 break-all" hasDivider={false} onOpenChange={closeRefs} />
            <ReferenceList label={t('当前引用')} list={refs.snapshot.currentReferences} titles={refs.titles} />
            <ReferenceList label={t('历史版本引用')} list={refs.snapshot.historyReferences} titles={refs.titles} />
          </VStack>
        </Dialog>
      )}
    </VStack>
  );
}

function AssetStatus({ label, variant }: { label: string; variant: 'neutral' | 'warning' | 'error' }) {
  return <HStack gap={1} align="center"><StatusDot variant={variant} label={label} aria-hidden /><Text type="supporting">{label}</Text></HStack>;
}

function ReferenceList({ label, list, titles }: { label: string; list: Reference[]; titles: Map<string, string> }) {
  // 同一文档或站点设置对象的多处引用合并成一行。
  const groups = new Map<string, { ref: Reference; count: number }>();
  for (const ref of list) {
    const key = `${ref.sourceService}:${ref.sourceObjectId}`;
    const group = groups.get(key);
    if (group) group.count++;
    else groups.set(key, { ref, count: 1 });
  }
  return (
    <VStack gap={2}>
      <Heading level={4} accessibilityLevel={3}>{label}</Heading>
      {!list.length ? <Text color="secondary">{t('无')}</Text> : (
        <VStack as="ul" gap={1}>
          {[...groups].map(([key, { ref, count }]) => (
            <HStack as="li" key={key} align="center" hAlign="between" gap={2} padding={2} className="rounded-md bg-[var(--color-background-muted)]">
              <SourceLink reference={ref} titles={titles} />
              {count > 1 && <Text type="supporting" color="secondary" className="shrink-0">{t('{0} 处', count)}</Text>}
            </HStack>
          ))}
        </VStack>
      )}
    </VStack>
  );
}

function SourceLink({ reference, titles }: { reference: Reference; titles: Map<string, string> }) {
  const go = (path: string) => (event: MouseEvent) => {
    if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
    event.preventDefault();
    navigate(path);
  };
  if (reference.sourceService === 'content') {
    const path = `/admin/content?doc=${reference.sourceObjectId}`;
    const title = titles.get(reference.sourceObjectId);
    return title ? <Link href={path} onClick={go(path)}>{title}</Link>
      : <Text>{t('文档')} <Mono>{reference.sourceObjectId}</Mono></Text>;
  }
  const sitePath = '/admin/site';
  if (reference.sourceService === 'site-config') return <Link href={sitePath} onClick={go(sitePath)}>{t('站点设置（品牌图片、首页或页脚）')}</Link>;
  return <Text>{reference.sourceService} <Mono>{reference.sourceObjectId}</Mono></Text>;
}
