import { Button, Modal } from '@heroui/react';
import { api, ErrorBlock, fmtDateTime, LoadingBlock, t, useLoad } from '@ui';
import { useState } from 'react';
import { fromBody, newId, type JSONNode } from './convert';
import { VersionBody } from './VersionDialog';

type Checkpoint = { revisionId: string; draftVersion: number; blockIds: string[]; authorAccountName: string; createdAt: string };
type Snapshot = { body: { content: JSONNode[] }; order: string[] };
type CheckpointDetail = { checkpoint: Checkpoint; before: Snapshot; after: Snapshot };
type CheckpointPage = { checkpoints: Checkpoint[]; hasMore: boolean };

export function BlockHistory({ documentId, blockId, writable, onClose, onRestore }: {
  documentId: string;
  blockId: string | null;
  writable: boolean;
  onClose: () => void;
  onRestore: (detail: CheckpointDetail, side: 'before' | 'after') => Promise<boolean>;
}) {
  const [filter, setFilter] = useState(blockId);
  const [beforeVersion, setBeforeVersion] = useState<number>();
  const [selected, setSelected] = useState<Checkpoint | null>(null);
  const endpoint = `/v1/documents/${documentId}/draft/checkpoints`;
  const list = useLoad((signal) => {
    const query = new URLSearchParams({ limit: '20' });
    if (filter) query.set('blockId', filter);
    if (beforeVersion) query.set('beforeVersion', String(beforeVersion));
    return api<CheckpointPage>(`${endpoint}?${query}`, { signal });
  }, [endpoint, filter, beforeVersion]);
  const changeFilter = (id: string | null) => {
    setFilter(id);
    setBeforeVersion(undefined);
  };
  return (
    <Modal.Backdrop isOpen onOpenChange={(open) => { if (!open) onClose(); }}>
      <Modal.Container scroll="inside" size="lg">
        <Modal.Dialog className="max-h-[90dvh]">
          <Modal.CloseTrigger aria-label={t('关闭')} />
          <Modal.Header><Modal.Heading>{t('区块草稿历史')}</Modal.Heading></Modal.Header>
          {selected ? <BlockHistoryDetail key={selected.revisionId} endpoint={endpoint} entry={selected} writable={writable} onBack={() => setSelected(null)} onRestore={onRestore} /> : (
            <>
              <Modal.Body>
                {blockId && (
                  <div className="flex gap-2">
                    <Button size="sm" variant={filter ? 'primary' : 'secondary'} onPress={() => changeFilter(blockId)}>{t('当前区块')}</Button>
                    <Button size="sm" variant={filter ? 'secondary' : 'primary'} onPress={() => changeFilter(null)}>{t('全部区块')}</Button>
                  </div>
                )}
                {list.error ? <ErrorBlock error={list.error} onRetry={list.reload} /> : !list.data ? <LoadingBlock lines={4} /> :
                  list.data.checkpoints.length === 0 ? <p className="py-4 text-muted">{t('暂无区块修改记录')}</p> : (
                    <ul className="divide-y divide-border">
                      {list.data.checkpoints.map((entry) => (
                        <li key={entry.revisionId} className="flex items-center justify-between gap-3 py-3">
                          <div>
                            <p>{fmtDateTime(entry.createdAt)}</p>
                            <p className="text-sm text-muted">{entry.authorAccountName} · {t('变更 {0} 个区块', entry.blockIds.length)}</p>
                          </div>
                          <Button size="sm" variant="secondary" onPress={() => setSelected(entry)}>{t('查看变更')}</Button>
                        </li>
                      ))}
                    </ul>
                  )}
              </Modal.Body>
              <Modal.Footer>
                {beforeVersion && <Button variant="secondary" onPress={() => setBeforeVersion(undefined)}>{t('返回最新')}</Button>}
                {list.data?.hasMore && <Button variant="secondary" onPress={() => setBeforeVersion(list.data?.checkpoints.at(-1)?.draftVersion)}>{t('更早记录')}</Button>}
                <Button variant="tertiary" onPress={onClose}>{t('关闭')}</Button>
              </Modal.Footer>
            </>
          )}
        </Modal.Dialog>
      </Modal.Container>
    </Modal.Backdrop>
  );
}

function BlockHistoryDetail({ endpoint, entry, writable, onBack, onRestore }: {
  endpoint: string;
  entry: Checkpoint;
  writable: boolean;
  onBack: () => void;
  onRestore: (detail: CheckpointDetail, side: 'before' | 'after') => Promise<boolean>;
}) {
  const [restoring, setRestoring] = useState(false);
  const emptySnapshot = t('此版本没有这些区块');
  const data = useLoad((signal) => api<CheckpointDetail>(`${endpoint}/${entry.revisionId}`, { signal }), [endpoint, entry.revisionId]);
  const detail = data.data;
  const restore = async (side: 'before' | 'after') => {
    if (!detail) return;
    setRestoring(true);
    try { await onRestore(detail, side); } finally { setRestoring(false); }
  };
  return (
    <>
      <Modal.Body>
        {data.error ? <ErrorBlock error={data.error} onRetry={data.reload} /> : !detail ? <LoadingBlock lines={6} /> : (
          <div className="grid gap-4 sm:grid-cols-2">
            {(['before', 'after'] as const).map((side) => (
              <section key={side} className="min-w-0 rounded-lg border border-border p-3">
                <h3 className="mb-2 font-medium">{side === 'before' ? t('修改前') : t('修改后')}</h3>
                {detail[side].body.content.length ? <VersionBody doc={fromBody(detail[side].body)} diff={null} /> : <p className="text-sm text-muted">{emptySnapshot}</p>}
              </section>
            ))}
          </div>
        )}
      </Modal.Body>
      <Modal.Footer>
        <Button variant="tertiary" onPress={onBack}>{t('返回列表')}</Button>
        {writable && <Button variant="secondary" isDisabled={!data.data || restoring} onPress={() => void restore('before')}>{t('恢复修改前到草稿')}</Button>}
        {writable && <Button isDisabled={!data.data || restoring} onPress={() => void restore('after')}>{t('恢复修改后到草稿')}</Button>}
      </Modal.Footer>
    </>
  );
}

const nodeId = (node: JSONNode): string => node.attrs?.blockId ?? '';
const idKeys = ['blockId', 'itemId', 'rowId', 'cellId', 'columnId'];
const collectIds = (node: JSONNode, set: Set<string>) => {
  for (const key of idKeys) {
    if (typeof node.attrs?.[key] === 'string') set.add(node.attrs[key]);
  }
  node.content?.forEach((child) => collectIds(child, set));
};

// 已退出当前草稿的稳定 ID 在恢复时换新，当前块及有效后代保留原标识。
export function restoreCheckpointBlocks(doc: JSONNode, detail: CheckpointDetail, side: 'before' | 'after', documentId: string): JSONNode {
  const selected = new Set(detail.checkpoint.blockIds);
  const target = detail[side];
  const current = doc.content ?? [];
  const liveIds = new Set<string>();
  current.filter((node) => selected.has(nodeId(node))).forEach((node) => collectIds(node, liveIds));
  const replacements = new Map<string, string>();
  const refreshIds = (node: JSONNode) => {
    for (const key of idKeys) {
      const id = node.attrs?.[key];
      if (typeof id === 'string' && !liveIds.has(id)) {
        const next = newId();
        replacements.set(id, next);
        node.attrs![key] = next;
      }
    }
    node.content?.forEach(refreshIds);
  };
  const setLinks = (node: JSONNode) => {
    for (const mark of node.marks ?? []) {
      const link = mark.attrs?.linkTarget;
      const next = link?.documentId === documentId && replacements.get(link.blockId);
      if (next && mark.attrs) mark.attrs = { ...mark.attrs, linkTarget: { ...link, blockId: next } };
    }
    node.content?.forEach(setLinks);
  };
  const restored = new Map<string, JSONNode>();
  for (const block of fromBody(target.body).content ?? []) {
    const id = nodeId(block);
    refreshIds(block);
    restored.set(id, block);
  }
  restored.forEach(setLinks);
  const sameOrder = detail.before.order.length === detail.after.order.length &&
    detail.before.order.every((id, index) => detail.after.order[index] === id);
  const placed = new Set<string>();
  const retained = current.flatMap((node) => {
    const id = nodeId(node);
    if (!selected.has(id)) return [node];
    const replacement = restored.get(id);
    if (!sameOrder || !replacement) return [];
    placed.add(id);
    return [replacement];
  });
  const positions = new Map(retained.map((node, index) => [nodeId(node), index]));
  const nextAnchor = new Map<string, number>();
  let following: number | undefined;
  for (let index = target.order.length - 1; index >= 0; index--) {
    const id = target.order[index];
    if (following !== undefined) nextAnchor.set(id, following);
    following = positions.get(id) ?? following;
  }
  const insertions = new Map<number, JSONNode[]>();
  let preceding: number | undefined;
  for (const [index, id] of target.order.entries()) {
    preceding = positions.get(id) ?? preceding;
    const block = restored.get(id);
    if (!block || placed.has(id)) continue;
    const position = nextAnchor.get(id) ?? (preceding === undefined ? Math.min(index, retained.length) : preceding + 1);
    const group = insertions.get(position);
    if (group) group.push(block);
    else insertions.set(position, [block]);
  }
  const content = retained.flatMap((node, index) => [...(insertions.get(index) ?? []), node]);
  content.push(...(insertions.get(retained.length) ?? []));
  if (content.length === 0) content.push({ type: 'paragraph', attrs: { blockId: newId() } });
  return { ...doc, content };
}
