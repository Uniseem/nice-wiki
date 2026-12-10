import { Button } from '@astryxdesign/core/Button';
import { Center } from '@astryxdesign/core/Center';
import { ClickableCard } from '@astryxdesign/core/ClickableCard';
import { Dialog, DialogHeader } from '@astryxdesign/core/Dialog';
import { Grid } from '@astryxdesign/core/Grid';
import { Icon } from '@astryxdesign/core/Icon';
import { HStack, VStack } from '@astryxdesign/core/Layout';
import { Link } from '@astryxdesign/core/Link';
import { MoreMenu } from '@astryxdesign/core/MoreMenu';
import { MetadataList, MetadataListItem } from '@astryxdesign/core/MetadataList';
import { SegmentedControl, SegmentedControlItem } from '@astryxdesign/core/SegmentedControl';
import { Table, type TableColumn } from '@astryxdesign/core/Table';
import { Text } from '@astryxdesign/core/Text';
import { useToast } from '@astryxdesign/core/Toast';
import { Thumbnail } from '@astryxdesign/core/Thumbnail';
import { File as FileIcon, ListUl, Picture, Square, TrashBin } from '@gravity-ui/icons';
import { api, askText, assetURL, confirmAction, EmptyBlock, ErrorBlock, FileButton, fmtBytes, fmtDateTime, LoadingBlock, SelectInput, uploadAsset, useAction, useCursorPagination, useHasGrant, useLoad, type AssetRef, t } from '@ui';
import { useState } from 'react';

export type Asset = { ref: AssetRef; kind: string; originalName: string; fileName?: string; groupId?: string; createdAt: string; state: string };
type Group = { groupId: string; name: string; assetCount: number };
type Page = { assets: Asset[]; pageInfo: { hasMore: boolean; nextCursor?: string } };

export const assetId = (asset: Asset) => asset.ref.assetId;
const isImage = (asset: Asset) => asset.ref.mediaType.startsWith('image/');

export function AssetThumbnail({ asset }: { asset: Asset }) {
  return <Thumbnail src={isImage(asset) ? assetURL(asset.ref) : undefined} alt="" aria-hidden />;
}

// 资源分组、布局切换和图片选择交互参考 Halo，使用本站组件和 API 独立实现。
// https://github.com/halo-dev/halo/tree/main/console/src/modules/contents/attachments
export function LibraryBrowser({ onSelect, imagesOnly = false }: { onSelect?: (ref: AssetRef) => void; imagesOnly?: boolean }) {
  const canManage = useHasGrant('media.manage');
  const canUpload = useHasGrant('media.upload');
  const [groupId, setGroupId] = useState('all');
  const [kind, setKind] = useState(imagesOnly ? 'image' : 'all');
  const [layout, setLayout] = useState(() => {
    try { return localStorage.getItem('nw.media.layout') === 'list' ? 'list' : 'grid'; }
    catch { return 'grid'; }
  });
  const { cursor, hasPrevious, previous, next, reset } = useCursorPagination();
  const [preview, setPreview] = useState<Asset | null>(null);
  const showToast = useToast();
  const { busy, run } = useAction();
  const groups = useLoad((signal) => api<{ groups: Group[] }>('/v1/asset-groups', { signal }).then((result) => result.groups), []);
  const query = new URLSearchParams({ limit: '40' });
  if (kind !== 'all') query.set('kind', kind);
  if (groupId !== 'all') query.set('groupId', groupId === 'ungrouped' ? '' : groupId);
  if (cursor) query.set('cursor', cursor);
  const assets = useLoad((signal) => api<Page>(`/v1/assets?${query}`, { signal }), [kind, groupId, cursor]);

  const selectGroup = (value: string) => { setGroupId(value); reset(); };
  const selectKind = (value: string) => { setKind(value); reset(); };
  const refresh = () => { reset(); assets.reload(); groups.reload(); };
  const chooseLayout = (value: string) => {
    setLayout(value);
    try { localStorage.setItem('nw.media.layout', value); } catch { /* 当前布局仍可使用 */ }
  };
  const move = (asset: Asset, target: string) => run(async () => {
    await api(`/v1/assets/${assetId(asset)}/group`, { method: 'PUT', body: { assetId: assetId(asset), groupId: target } });
    setPreview(null);
    refresh();
  }, t('已移动'));
  const createGroup = async () => {
    const name = await askText({ title: t('新建分组'), label: t('名称'), confirmLabel: t('创建') });
    if (!name?.trim()) return;
    await run(async () => {
      const result = await api<{ group: Group }>('/v1/asset-groups', { method: 'POST', body: { name: name.trim() } });
      groups.reload();
      selectGroup(result.group.groupId);
    }, t('分组已创建'));
  };
  const hasGroup = groupId !== 'all' && groupId !== 'ungrouped';
  const removeGroup = async () => {
    if (!await confirmAction({ title: t('删除分组？'), body: t('分组内的文件会移到未分组，文件和已有链接保持有效。'), confirmLabel: t('删除'), tone: 'danger' })) return;
    await run(async () => {
      await api(`/v1/asset-groups/${groupId}`, { method: 'DELETE' });
      selectGroup('all');
      groups.reload();
    }, t('分组已删除'));
  };
  const upload = (file: File) => run(async () => {
    const uploadKind = file.type.startsWith('image/') ? 'image' : file.type.startsWith('video/') ? 'video' : 'attachment';
    const ref = await uploadAsset(file, uploadKind);
    if (canManage && hasGroup) await api(`/v1/assets/${ref.assetId}/group`, { method: 'PUT', body: { assetId: ref.assetId, groupId } });
    if (kind !== 'all' && kind !== uploadKind) setKind(uploadKind);
    if (!canManage && hasGroup) setGroupId('all');
    refresh();
  }, t('上传完成'));
  const copy = (asset: Asset) => run(async () => {
    await navigator.clipboard.writeText(new URL(assetURL(asset.ref), location.origin).href);
  }, t('链接已复制'));
  const remove = async (asset: Asset) => {
    if (!await confirmAction({ title: t('删除“{0}”？', asset.originalName), body: t('资源会先检查引用；仍在使用的文件不能删除。删除在保护窗口后执行。'), confirmLabel: t('删除'), tone: 'danger' })) return;
    await run(async () => {
      const { plan } = await api<{ plan: { planId: string; confirmationHash: string; revision: number; historyAffectedDocumentIds: string[] } }>(
        '/v1/cleanup-plans', { method: 'POST', body: { assets: [asset.ref] } },
      );
      if (plan.historyAffectedDocumentIds.length) {
        showToast({ body: t('资源仍被历史版本引用，请在清理计划中确认风险。') });
        return;
      }
      await api(`/v1/cleanup-plans/${plan.planId}:confirm`, { method: 'POST', body: {
        confirmationHash: plan.confirmationHash, acknowledgeHistoryLoss: false, expectedRevision: plan.revision,
      } });
      setPreview(null);
      refresh();
      showToast({ body: t('已加入删除计划') });
    });
  };
  const pick = (asset: Asset) => {
    if (onSelect) onSelect(asset.ref);
    else setPreview(asset);
  };
  const assetLabel = (asset: Asset) => onSelect ? t('选择“{0}”', asset.originalName) : t('预览“{0}”', asset.originalName);
  const groupOptions = (groups.data ?? []).map((group) => ({ value: group.groupId, label: group.name }));
  const groupFilters = [
    { value: 'all', label: t('全部资源') },
    { value: 'ungrouped', label: t('未分组') },
    ...(groups.data ?? []).map((group) => ({ value: group.groupId, label: `${group.name} (${group.assetCount})` })),
  ];
  const columns: TableColumn<Asset>[] = [
    { key: 'originalName', header: t('文件'), renderCell: (asset) => (
      <HStack align="center" gap={3} className="min-w-0">
        <AssetThumbnail asset={asset} />
        <Button label={assetLabel(asset)} children={asset.originalName} variant="ghost" onClick={() => pick(asset)} />
      </HStack>
    ) },
    { key: 'size', header: t('大小'), renderCell: (asset) => fmtBytes(asset.ref.byteSize) },
    { key: 'createdAt', header: t('上传时间'), renderCell: (asset) => fmtDateTime(asset.createdAt) },
    ...(onSelect ? [{ key: 'actions', header: t('操作'), align: 'end' as const, renderCell: (asset: Asset) => (
      <Button label={t('详情')} size="sm" variant="secondary" onClick={() => setPreview(asset)} />
    ) }] : []),
  ];

  return (
    <VStack gap={5} className="min-h-0">
      <HStack align="end" hAlign="between" wrap="wrap" gap={3}>
        <HStack align="end" wrap="wrap" gap={2}>
          <SelectInput label={t('分组')} options={groupFilters} value={groupId} onChange={selectGroup} className="w-44" />
          {!imagesOnly && <SelectInput label={t('类别')} value={kind} onChange={selectKind} className="w-36"
            options={[{ value: 'all', label: t('全部类别') }, { value: 'image', label: t('图片') }, { value: 'video', label: t('视频') }, { value: 'attachment', label: t('附件') }]} />}
          {canManage && !onSelect && <MoreMenu label={t('管理分组')} isDisabled={busy} items={[
            { label: t('新建分组'), onClick: () => void createGroup() },
            ...(hasGroup ? [{ label: t('删除分组'), icon: <Icon icon={TrashBin} />, variant: 'destructive' as const, onClick: () => void removeGroup() }] : []),
          ]} />}
        </HStack>
        <HStack gap={2} align="center" wrap="wrap">
          <SegmentedControl label={t('资源列表')} value={layout} onChange={chooseLayout} size="md">
            <SegmentedControlItem value="grid" label={t('网格')} isLabelHidden icon={<Icon icon={Square} />} />
            <SegmentedControlItem value="list" label={t('列表')} isLabelHidden icon={<Icon icon={ListUl} />} />
          </SegmentedControl>
          <Button label={t('刷新')} variant="secondary" isDisabled={assets.loading || busy} onClick={refresh} />
          {canUpload && <FileButton isPending={busy} variant="primary" accept={imagesOnly ? 'image/png,image/jpeg,image/webp,image/gif,image/avif' : undefined}
            onFile={(file) => void upload(file)}>{t('上传')}</FileButton>}
        </HStack>
      </HStack>
      {!!groups.error && <ErrorBlock error={groups.error} onRetry={groups.reload} />}
      {assets.error ? <ErrorBlock error={assets.error} onRetry={assets.reload} />
        : assets.loading || !assets.data ? <LoadingBlock lines={5} />
        : !assets.data.assets.length ? <EmptyBlock icon={<Icon icon={Picture} />} title={t('这个分组还没有资源')} />
        : layout === 'grid' ? (
          <Grid columns={{ minWidth: 172, max: 5 }} gap={3}>
            {assets.data.assets.map((asset) => (
              <ClickableCard key={assetId(asset)} label={assetLabel(asset)} padding={0} onClick={() => pick(asset)}>
                <Center className="aspect-[4/3] overflow-hidden rounded-t-[inherit] bg-[var(--color-background-muted)]">
                  {isImage(asset) ? <img alt="" className="size-full object-contain" loading="lazy" src={assetURL(asset.ref)} />
                    : <Icon icon={FileIcon} size="lg" />}
                </Center>
                <VStack padding={3} gap={1} className="min-w-0">
                  <Text type="label" className="truncate">{asset.originalName}</Text>
                  <HStack hAlign="between" align="center" gap={1}>
                    <Text type="supporting" color="secondary">{fmtBytes(asset.ref.byteSize)}</Text>
                    {onSelect && <Button label={t('详情')} variant="ghost" size="sm" onClick={() => setPreview(asset)} />}
                  </HStack>
                </VStack>
              </ClickableCard>
            ))}
          </Grid>
        ) : <Table aria-label={t('资源列表')} data={assets.data.assets} columns={columns} idKey={assetId} hasHover />}
      <HStack hAlign="end" gap={2}>
        {hasPrevious && <Button label={t('上一页')} variant="secondary" isDisabled={assets.loading} onClick={previous} />}
        {assets.data?.pageInfo.nextCursor && assets.data.pageInfo.hasMore && (
          <Button label={t('下一页')} variant="secondary" isDisabled={assets.loading} onClick={() => next(assets.data?.pageInfo.nextCursor)} />
        )}
      </HStack>
      {preview && (
        <Dialog isOpen onOpenChange={(open) => { if (!open) setPreview(null); }} width="min(42rem, 94vw)" padding={5}>
          <VStack gap={4}>
            <DialogHeader title={preview.originalName} className="p-0 break-all" hasDivider={false}
              onOpenChange={(open) => { if (!open) setPreview(null); }} />
            {isImage(preview) ? <img alt={preview.originalName} src={assetURL(preview.ref)} className="max-h-[45vh] w-full rounded-lg bg-[var(--color-background-muted)] object-contain" />
              : preview.kind === 'video' ? <video controls preload="metadata" src={assetURL(preview.ref)} className="max-h-[45vh] w-full rounded-lg" />
              : <Center className="h-24 rounded-lg bg-[var(--color-background-muted)]"><Icon icon={FileIcon} size="lg" /></Center>}
            <MetadataList>
              <MetadataListItem label={t('存储名称')}><Text type="code" className="break-all">{preview.fileName ?? preview.ref.sha256}</Text></MetadataListItem>
              <MetadataListItem label={t('大小')}>{fmtBytes(preview.ref.byteSize)}</MetadataListItem>
              <MetadataListItem label={t('上传时间')}>{fmtDateTime(preview.createdAt)}</MetadataListItem>
            </MetadataList>
            {canManage && <SelectInput label={t('分组')} value={preview.groupId ?? ''} isDisabled={busy}
              options={[{ value: '', label: t('未分组') }, ...groupOptions]} onChange={(target) => void move(preview, target)} />}
            <HStack align="center" hAlign="end" wrap="wrap" gap={2}>
              {canManage && <Button label={t('删除')} variant="destructive" isDisabled={busy || preview.state !== 'ready'} onClick={() => void remove(preview)} />}
              <Button label={t('复制链接')} variant="secondary" onClick={() => void copy(preview)} />
              <Link href={assetURL(preview.ref)} download={preview.originalName}>{t('下载')}</Link>
              {onSelect && <Button label={t('选择')} variant="primary" onClick={() => onSelect(preview.ref)} />}
            </HStack>
          </VStack>
        </Dialog>
      )}
    </VStack>
  );
}

export function AssetPicker({ onSelect, onClose }: { onSelect: (ref: AssetRef) => void; onClose: () => void }) {
  return (
    <Dialog isOpen onOpenChange={(open) => { if (!open) onClose(); }} width="min(64rem, 94vw)" maxHeight="90dvh" padding={5}>
      <VStack gap={5}>
        <DialogHeader title={t('从图片库选择')} className="p-0" hasDivider={false} onOpenChange={(open) => { if (!open) onClose(); }} />
        <LibraryBrowser imagesOnly onSelect={onSelect} />
        <HStack hAlign="end"><Button label={t('取消')} variant="secondary" onClick={onClose} /></HStack>
      </VStack>
    </Dialog>
  );
}
