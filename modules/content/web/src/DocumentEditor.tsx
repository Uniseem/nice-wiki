import { BreadcrumbItem, Breadcrumbs, Button as ActionButton, HStack, Icon, MoreMenu, Spinner, Text, Token } from '@ui/kit';
import { ArrowCounterclockwiseRegular as ArrowRotateLeft, ArrowAutofitWidthRegular as ArrowsExpandHorizontal, KeyboardRegular as Keyboard, OpenRegular as ArrowUpRightFromSquare, CheckmarkCircleRegular as CircleCheck, ErrorCircleRegular as CircleExclamation, HistoryRegular as ClockArrowRotateLeft, EyeRegular as Eye, FolderArrowRightRegular as FolderArrowRight, SettingsRegular as Gear, LockClosedRegular as Lock, SendRegular as PaperPlane, DeleteRegular as TrashBin, ArrowUndoRegular as Withdraw } from '@fluentui/react-icons';
import type { Editor as TiptapEditor } from '@tiptap/react';
import { api, ApiError, confirmAction, errorText, useModelReadiness, fmtDateTime, fmtRelative, fmtTime, newKey, Notice, notify, setNavigationGuard, useHasGrant, useStoredState, InHeader, t } from '@ui';
import { useCallback, useEffect, useImperativeHandle, useLayoutEffect, useRef, useState, type ReactNode, type Ref } from 'react';
import { fromBody, toBody, type JSONNode } from './convert';
import { HistoryDrawer, MoveDialog, SettingsDialog, confirmTrashDocument, trashDocument } from './dialogs';
import { Editor, editingBlockId } from './editor/Editor';
import { BlockHistory, restoreCheckpointBlocks } from './BlockHistory';
import { WordCount } from './editor/WordCount';
import { PreviewDialog } from './PreviewDialog';
import { ShortcutsDialog } from './ShortcutsDialog';
import { ancestors, suggestPath, type Draft, type DraftRead, type HistoryEntry, type Lease, type Meta } from './types';

type SaveState = { kind: 'idle' } | { kind: 'dirty' } | { kind: 'saving' } | { kind: 'saved'; at: Date } | { kind: 'error'; message: string };
const tabId = newKey();

// 一篇文档的编辑会话：读草稿 → 取编辑锁（别人持有时只读）→ 自动保存草稿 → 发布等操作；卸载时保存并释放锁。
// 版式参照常见 wiki：顶栏是位置（面包屑）、保存状态和发布操作，标题作为正文的第一行，宽屏右侧显示大纲。
export function DocumentEditor({ documentId, docs, treeRevision, fresh, leading, publicPath, onTreeChanged, onDraftSaved, onSelect, onClosed, onReopen, ref }: {
  documentId: string;
  docs: Meta[];
  treeRevision: number;
  fresh: boolean;
  leading: ReactNode;
  publicPath: (doc: Meta) => string | null;
  onTreeChanged: () => Promise<void>;
  onDraftSaved: (id: string, bodyHash: string) => void;
  onSelect: (id: string | null) => void;
  onClosed: () => void;
  onReopen: () => void;
  ref?: Ref<{ remove: () => Promise<void> }>;
}) {
  const canPublish = useHasGrant('content.publish');
  const models = useModelReadiness();
  const isSuperadmin = useHasGrant('superadmin');
  const [meta, setMeta] = useState<Meta | null>(null);
  const [initial, setInitial] = useState<JSONNode | null>(null);
  // 取锁结果回来之前是 pending：不能编辑，但也不要提示“别人在编辑”。
  const [lock, setLock] = useState<'pending' | 'writable' | 'readonly'>('pending');
  const writable = lock === 'writable';
  const [holder, setHolder] = useState('');
  const [title, setTitle] = useState('');
  const [save, setSave] = useState<SaveState>({ kind: 'idle' });
  const [draftHash, setDraftHash] = useState('');
  const [loadError, setLoadError] = useState<unknown>(null);
  const [busy, setBusy] = useState(false);
  const [dialog, setDialog] = useState<'settings' | 'move' | 'history' | 'blocks' | 'shortcuts' | null>(null);
  const [historyBlock, setHistoryBlock] = useState<string | null>(null);
  const [titleFocus, setTitleFocus] = useState(false);
  // 草稿在别处（另一个标签页或窗口）存了更新的版本：这里的修改存不上，提示重新打开。
  const [conflict, setConflict] = useState(false);
  const [previewURL, setPreviewURL] = useState<string | null>(null);
  const [toolsHost, setToolsHost] = useState<HTMLSpanElement | null>(null);

  // 计时器和最新状态放在 ref 里，供自动保存与卸载时使用。
  const live = useRef({ draft: null as Draft | null, lease: null as Lease | null, writable: false, pending: null as JSONNode | null, saved: null as JSONNode | null, checkpointBase: '',
    lastCheckpoint: null as JSONNode | null, checkpoints: [] as JSONNode[], saveLatest: false, dirty: false, heartbeat: 0, inputs: 0, lastInput: new Date().toISOString(), meta: null as Meta | null });
  const timers = useRef<{ save?: number; heartbeat?: number }>({});
  const saving = useRef<Promise<boolean> | null>(null);
  const editorRef = useRef<TiptapEditor | null>(null);
  // 编辑区宽度是本机偏好（宽表格、多栏时更好用），不影响公开页。
  const [wide, setWide] = useStoredState('nw-editor-wide', false);
  const titleRef = useRef<HTMLTextAreaElement>(null);
  const editingTitle = useRef(false);
  const cancelTitle = useRef(false);
  const titleSaving = useRef<Promise<boolean> | null>(null);

  // 编辑锁在服务端失效（服务重启、电脑休眠超过租约时长）时重新取锁：拿回就接着编辑，被别人拿走就转为只读。
  const regainLock = useCallback(async (): Promise<boolean> => {
    const state = live.current;
    try {
      const acquired = await api<{ lease: Lease; writable: boolean }>(`/v1/documents/${documentId}/lock`, { method: 'POST', body: { tabId } });
      state.lease = acquired.lease;
      state.writable = acquired.writable;
      state.heartbeat = acquired.lease.heartbeatSequence;
      state.inputs = acquired.lease.inputSequence;
      setLock(acquired.writable ? 'writable' : 'readonly');
      setHolder(acquired.writable ? '' : acquired.lease.holderAccountName || t('其他人'));
      return acquired.writable;
    } catch {
      return false;
    }
  }, [documentId]);

  const flush = useCallback(async (checkpoint = false): Promise<boolean> => {
    window.clearTimeout(timers.current.save);
    const state = live.current;
    if (checkpoint) {
      if (state.pending && state.pending !== state.lastCheckpoint) {
        state.checkpoints.push(state.pending);
        state.lastCheckpoint = state.pending;
      }
    } else {
      state.saveLatest = state.dirty;
    }
    if (saving.current) return saving.current;
    if (!state.checkpoints.length && !state.saveLatest) return true;
    if (!state.lease || !state.writable || !state.draft) {
      setSave({ kind: 'error', message: t('编辑锁已失效，修改没能保存') });
      return false;
    }
    setSave({ kind: 'saving' });
    const fence = () => ({ leaseId: state.lease!.leaseId, fencingToken: state.lease!.fencingToken, serverBootId: state.lease!.serverBootId });
    const run = async <T,>(operation: () => Promise<T>): Promise<T> => operation().catch(async (problem) => {
      if (problem instanceof ApiError && problem.code === 'LOCKED' && await regainLock()) return operation();
      throw problem;
    });
    saving.current = (async () => {
      try {
        while (state.checkpoints.length || state.saveLatest) {
          const marked = state.checkpoints[0];
          const sent = marked ?? state.pending;
          if (!marked) state.saveLatest = false;
          if (!sent) continue;
          if (state.saved !== sent) {
            const body = toBody(sent);
            const result = await run(() => api<{ draft: Draft }>(`/v1/documents/${documentId}/draft`, {
              method: 'PUT', body: { body, ...fence(), expectedDraftVersion: state.draft!.draftVersion, expectedDraftRevisionId: state.draft!.revisionId },
            }));
            state.draft = result.draft;
            state.saved = sent;
            setDraftHash(result.draft.bodyHash);
            onDraftSaved(documentId, result.draft.bodyHash);
            state.dirty = state.pending !== sent;
          }
          if (marked) {
            const revision = state.draft!.revisionId;
            if (state.checkpointBase && state.checkpointBase !== revision) {
              await run(() => api(`/v1/documents/${documentId}/draft/checkpoints`, {
                method: 'POST', body: { ...fence(), baseRevisionId: state.checkpointBase, draftRevisionId: revision },
              }));
            }
            state.checkpointBase = revision;
            state.checkpoints.shift();
          }
        }
        setSave(state.dirty ? { kind: 'dirty' } : { kind: 'saved', at: new Date() });
        return true;
      } catch (problem) {
        setSave({ kind: 'error', message: errorText(problem) });
        if (problem instanceof ApiError && problem.code === 'VERSION_MISMATCH') {
          setConflict(true);
          notify.error(t('这篇文档在别处保存了更新的内容'), t('正文顶部有处理办法。'));
        } else notify.error(t('草稿保存失败'), errorText(problem));
        return false;
      }
    })();
    try { return await saving.current; } finally { saving.current = null; }
  }, [documentId, regainLock, onDraftSaved]);

  const leaveBlock = useCallback(() => { if (live.current.writable) void flush(true); }, [flush]);

  const releaseLock = useCallback(async () => {
    window.clearInterval(timers.current.heartbeat);
    window.clearTimeout(timers.current.save);
    const state = live.current;
    const held = state.lease;
    state.lease = null;
    if (held && state.writable) {
      try { await api(`/v1/documents/${documentId}/lock`, { method: 'DELETE', body: { leaseId: held.leaseId, serverBootId: held.serverBootId } }); } catch { /* 锁会自行过期 */ }
    }
  }, [documentId]);

  const applyMeta = useCallback((next: Meta, draft?: Draft) => {
    live.current.meta = next;
    if (draft) { live.current.draft = draft; setDraftHash(draft.bodyHash); }
    setMeta(next);
    if (!editingTitle.current) setTitle(next.title);
  }, []);

  // 在文档树里移动、改顺序后元数据版本会变：跟上树里的最新元数据，避免之后改标题/设置时版本冲突。
  useEffect(() => {
    const fromTree = docs.find((doc) => doc.documentId === documentId);
    const current = live.current.meta;
    if (fromTree && current && fromTree.revision > current.revision) applyMeta({ ...current, ...fromTree });
  }, [docs, documentId, applyMeta]);

  const refreshMeta = useCallback(async () => {
    const read = await api<DraftRead>(`/v1/documents/${documentId}/draft`);
    applyMeta(read.metadata, read.draft);
    await onTreeChanged();
    return read;
  }, [documentId, applyMeta, onTreeChanged]);

  useEffect(() => {
    let cancelled = false;
    const state = live.current;
    void (async () => {
      try {
        const read = await api<DraftRead>(`/v1/documents/${documentId}/draft`);
        if (cancelled) return;
        applyMeta(read.metadata, read.draft);
        state.checkpointBase = read.draft.revisionId;
        setInitial(fromBody(read.body as { content: JSONNode[] }));
        const acquired = await api<{ lease: Lease; writable: boolean }>(`/v1/documents/${documentId}/lock`, { method: 'POST', body: { tabId } });
        if (cancelled) {
          if (acquired.writable) void api(`/v1/documents/${documentId}/lock`, { method: 'DELETE', body: { leaseId: acquired.lease.leaseId, serverBootId: acquired.lease.serverBootId } }).catch(() => {});
          return;
        }
        state.lease = acquired.lease;
        state.writable = acquired.writable;
        state.heartbeat = acquired.lease.heartbeatSequence;
        state.inputs = acquired.lease.inputSequence;
        setLock(acquired.writable ? 'writable' : 'readonly');
        setHolder(acquired.writable ? '' : acquired.lease.holderAccountName || t('其他人'));
        timers.current.heartbeat = window.setInterval(async () => {
          if (!state.lease || !state.writable) return;
          state.heartbeat++;
          try {
            const result = await api<{ lease: Lease }>(`/v1/documents/${documentId}/lock`, {
              method: 'PUT', body: {
                leaseId: state.lease.leaseId, fencingToken: state.lease.fencingToken, serverBootId: state.lease.serverBootId,
                lastInputAt: state.lastInput, heartbeatSequence: state.heartbeat, inputSequence: state.inputs,
              },
            });
            state.lease = result.lease;
          } catch (problem) {
            if (problem instanceof ApiError && problem.code === 'LOCKED') { await regainLock(); return; }
            notify.warning(t('编辑锁续期失败'), t('{0}。请保存后刷新页面。', errorText(problem)));
          }
        }, 30000);
      } catch (problem) {
        if (!cancelled) setLoadError(problem);
      }
    })();
    const beforeUnload = (event: BeforeUnloadEvent) => { if (live.current.dirty || live.current.checkpoints.length) event.preventDefault(); };
    addEventListener('beforeunload', beforeUnload);
    // ⌘S / Ctrl+S：立即保存草稿，而不是弹出浏览器的“保存网页”。
    const saveKey = (event: KeyboardEvent) => {
      if ((event.metaKey || event.ctrlKey) && !event.altKey && event.key.toLowerCase() === 's') { event.preventDefault(); void flush(); }
      if ((event.metaKey || event.ctrlKey) && !event.altKey && event.key === '/') { event.preventDefault(); setDialog('shortcuts'); }
    };
    addEventListener('keydown', saveKey);
    // 切换文档或离开页面前先把标题和草稿存好；存不上就留在原文档，除非用户明确放弃这些修改。
    const unguard = setNavigationGuard(async () => {
      if ((await flushTitleRef.current()) && (await flush(true))) return true;
      const discard = await confirmAction({
        title: t('最近的修改没能保存'), body: t('离开会丢掉这些修改。可以留在这里复制内容，或稍后再试一次。'),
        confirmLabel: t('放弃修改并离开'), cancelLabel: t('留在这里'), tone: 'danger',
      });
      if (discard) { state.dirty = false; state.checkpoints = []; state.lastCheckpoint = state.pending; state.saveLatest = false; }
      return discard;
    });
    return () => {
      cancelled = true;
      unguard();
      removeEventListener('beforeunload', beforeUnload);
      removeEventListener('keydown', saveKey);
      // 守卫放行后才会卸载；万一仍没存上就不主动放锁，让锁自然过期。
      void flush(true).then((saved) => { if (saved) void releaseLock(); });
    };
  }, [documentId, applyMeta, flush, releaseLock, regainLock]);

  const onChange = useCallback((doc: JSONNode) => {
    const state = live.current;
    state.pending = doc;
    state.dirty = true;
    state.inputs++;
    state.lastInput = new Date().toISOString();
    setSave({ kind: 'dirty' });
    window.clearTimeout(timers.current.save);
    timers.current.save = window.setTimeout(() => void flush(), 1500);
  }, [flush]);

  // 标题框随内容自动增高（长标题换行显示，不截断）。
  useLayoutEffect(() => {
    const box = titleRef.current;
    if (!box) return;
    box.style.height = 'auto';
    box.style.height = `${box.scrollHeight}px`;
  }, [title, meta]);

  // 刚新建的文档：拿到编辑锁后聚焦并选中标题，直接输入就是改名。
  useEffect(() => {
    if (!fresh || lock !== 'writable') return;
    titleRef.current?.focus();
    titleRef.current?.select();
  }, [fresh, lock]);

  const act = async (action: () => Promise<void>) => {
    setBusy(true);
    try { await action(); } catch (problem) { notify.error(errorText(problem)); } finally { setBusy(false); }
  };

  // 失焦或立刻点发布/预览时直接读输入框的值，并复用同一个在途请求，避免和发布并发争抢元数据版本。
  const flushTitle = async (raw = titleRef.current?.value ?? title): Promise<boolean> => {
    editingTitle.current = false;
    if (cancelTitle.current) { cancelTitle.current = false; return true; }
    if (titleSaving.current) return titleSaving.current;
    const current = live.current.meta;
    const next = raw.replace(/\s+/g, ' ').trim();
    if (!current || !next || next === current.title) { if (current) setTitle(current.title); return true; }
    const task = (async () => {
      setBusy(true);
      try {
        await api(`/v1/documents/${documentId}/metadata`, { method: 'PUT', body: { title: next, pathSegment: current.pathSegment, seoDescription: current.seoDescription, shareImage: current.shareImage ?? null, expectedRevision: current.revision } });
        await refreshMeta();
        return true;
      } catch (problem) {
        notify.error(errorText(problem));
        return false;
      } finally {
        setBusy(false);
      }
    })();
    titleSaving.current = task;
    try { return await task; } finally { titleSaving.current = null; }
  };
  const flushTitleRef = useRef(flushTitle);
  flushTitleRef.current = flushTitle;

  const publish = async () => {
    if (!(await flushTitle()) || !(await flush(true))) return false;
    let ok = false;
    await act(async () => {
      const read = await refreshMeta();
      const result = await api<{ warnings?: string[] }>(`/v1/documents/${documentId}:publish`, {
        method: 'POST', body: {
          draftRevisionId: read.draft.revisionId, expectedDraftVersion: read.draft.draftVersion, expectedRevision: read.metadata.revision,
          manualPathSegment: null, manualSEO: null,
        },
      });
      await refreshMeta();
      // 没接入模型时摘要本来就不会生成，不说成“这次失败、下次再试”；这件事首次发布时说过一次，之后每次更新不再重复。
      const seoMissing = models === 'missing' ? t('未接入模型，没有生成搜索摘要，可以在“页面设置”里填写') : t('这次没能生成搜索摘要，下次发布会再试，也可以在“页面设置”里填写');
      const firstPublish = read.metadata.state !== 'published';
      const warnings = (result.warnings ?? []).flatMap((warning) => warning !== 'publication.seo_missing' ? [warning] : models === 'missing' && !firstPublish ? [] : [seoMissing]);
      if (warnings.length) notify.warning(t('已发布'), warnings.join(t('；')));
      else notify.success(t('已发布'), t('访客现在可以看到最新内容。'));
      ok = true;
    });
    return ok;
  };

  // 发布不再先问路径和摘要：没填的由服务端请 AI 生成。上级还没有路径时先请 AI 起好（没配 AI 时按标题生成），公开地址才拼得完整。
  const startPublish = async () => {
    if (!(await flushTitle()) || !live.current.meta) return;
    const missing = ancestors(docs, documentId).filter((doc) => !doc.pathSegment);
    if (missing.length) {
      let ok = false;
      await act(async () => {
        for (const doc of missing) {
          let path = '';
          try {
            path = (await api<{ pathSegment?: string | null }>(`/v1/documents/${encodeURIComponent(doc.documentId)}:suggest-publication`, { method: 'POST', body: { draftRevisionId: doc.draftRevisionId } })).pathSegment ?? '';
          } catch { /* 没配 AI 或模型暂不可用：按标题生成 */ }
          const base = path || suggestPath(doc.title);
          const taken = new Set(docs.filter((item) => item.parentId === doc.parentId && item.documentId !== doc.documentId).map((item) => item.pathSegment));
          let unique = base;
          for (let n = 2; taken.has(unique); n++) unique = `${base}-${n}`;
          await api(`/v1/documents/${doc.documentId}/metadata`, { method: 'PUT', body: { title: doc.title, pathSegment: unique, seoDescription: doc.seoDescription, shareImage: doc.shareImage ?? null, expectedRevision: doc.revision } });
        }
        ok = true;
      });
      if (!ok) return;
    }
    await publish();
  };

  // 预览：存好标题与草稿、拿到预览凭证后在后台里的全屏对话框中显示（不弹新窗口）。
  const preview = async () => {
    if (!(await flushTitle())) return;
    await act(async () => {
      if (!(await flush())) return;
      const draft = live.current.draft!;
      const grant = await api<{ previewId: string; token: string }>('/v1/preview/tokens', { method: 'POST', body: { documentId, draftRevisionId: draft.revisionId } });
      setPreviewURL(`/v1/preview/${encodeURIComponent(grant.token)}?previewId=${encodeURIComponent(grant.previewId)}`);
    });
  };

  const withdraw = async () => {
    const ok = await confirmAction({ title: t('撤回发布？'), body: t('撤回后公开页将不可访问，草稿保留，可以随时重新发布。'), confirmLabel: t('撤回'), tone: 'warning' });
    if (!ok || !meta) return;
    await act(async () => {
      await api(`/v1/documents/${documentId}:withdraw`, { method: 'POST', body: { expectedRevision: meta.revision } });
      await refreshMeta();
      notify.success(t('已撤回'));
    });
  };

  const remove = async () => {
    if (!meta || !canPublish || busy) return;
    const hasChildren = docs.some((doc) => doc.parentId === documentId && doc.state !== 'trash' && doc.state !== 'purged');
    if (!(await confirmTrashDocument(meta, hasChildren))) return;
    await act(async () => {
      if (!(await flush())) return;
      await releaseLock();
      try {
        await trashDocument(live.current.meta ?? meta, treeRevision, hasChildren);
      } catch (problem) {
        // 锁已经放了：重新打开文档，重新取锁后才能继续编辑和保存。正文刚存过，不会丢。
        onReopen();
        throw problem;
      }
      notify.success(t('已移入回收站'));
      await onTreeChanged();
      onClosed();
    });
  };

  // 回滚到某次发布：草稿换成那次的正文并重新发布。锁要先放掉，之后重新打开文档取新锁。
  const rollback = (historyId: string, done: string) => act(async () => {
    if (!(await flush())) return;
    await releaseLock();
    try {
      await api(`/v1/documents/${documentId}/history:rollback`, { method: 'POST', body: { historyId, expectedRevision: live.current.meta!.revision, acknowledgeMissingAssets: false } });
    } catch (problem) {
      onReopen();
      throw problem;
    }
    notify.success(done);
    await onTreeChanged();
    onReopen();
  });

  // 放弃未发布的修改：回滚到当前线上版本。正文与线上相同，下游按哈希复用，不会重新付费处理。
  const discard = async () => {
    const ok = await confirmAction({ title: t('放弃未发布的修改？'), body: t('草稿会恢复成线上版本的内容，之后的修改会丢失，发布历史里会多一条回滚记录。'), confirmLabel: t('放弃修改'), tone: 'danger' });
    if (!ok) return;
    const history = await api<{ history: HistoryEntry[] }>(`/v1/documents/${documentId}/history?limit=1`).catch((problem) => { notify.error(errorText(problem)); return null; });
    const current = history?.history[0];
    if (!current || current.operation === 'withdraw') { notify.error(t('没有找到线上版本')); return; }
    await rollback(current.historyId, t('已恢复成线上版本'));
  };

  const forceUnlock = async () => {
    const lease = live.current.lease;
    if (!lease) return;
    const ok = await confirmAction({ title: t('强制解除编辑锁？'), body: t('{0} 尚未保存的修改可能会丢失。只在对方确实已经离开时使用。', holder), confirmLabel: t('强制解锁'), tone: 'danger' });
    if (!ok) return;
    await act(async () => {
      await api(`/v1/documents/${documentId}/lock:force-release`, { method: 'POST', body: { expectedLeaseId: lease.leaseId } });
      notify.success(t('已解除编辑锁'));
      onReopen();
    });
  };

  useImperativeHandle(ref, () => ({ remove }));

  if (loadError) return <div className="p-6"><Notice status="danger" title={t('文档打开失败')}>{errorText(loadError)}</Notice></div>;
  if (!meta || !initial) return <div className="flex flex-1 items-center justify-center"><Spinner /></div>;

  const resolvedPath = publicPath(meta);
  const link = meta.state === 'published' ? resolvedPath : null;
  // 草稿正文与线上版本一致（且没有待保存的输入）时，无需再发布。
  const upToDate = meta.state === 'published' && (save.kind === 'idle' || save.kind === 'saved') && draftHash === meta.publishedReference?.contentHash;
  const trail = ancestors(docs, documentId);
  const header = (editor: TiptapEditor) => (
    <div className="mb-8">
      {conflict && (
        <Notice className="mb-6" status="danger" title={t('这篇文档在别处保存了更新的内容')}>
          <span className="flex flex-wrap items-center gap-2">{t('可能在另一个标签页或窗口里编辑过，这里的修改没能保存。需要的话先复制内容，再重新打开文档。')}
            <ActionButton label={t('重新打开')} size="sm" variant="secondary" onClick={() => { live.current.dirty = false; onReopen(); }} />
          </span>
        </Notice>
      )}
      {lock === 'readonly' && (
        <Notice className="mb-6" status="warning" title={t('只读：{0} 正在编辑这篇文档', holder)}>
          <span className="flex flex-wrap items-center gap-2">{t('对方离开或保存后锁会自动释放，届时重新打开即可编辑。')}
            <ActionButton icon={<Icon icon={Lock} />} label={t('重新尝试')} size="sm" variant="secondary" onClick={onReopen} />
            {isSuperadmin && <ActionButton label={t('强制解锁')} size="sm" variant="destructive" onClick={forceUnlock} />}
          </span>
        </Notice>
      )}
      <textarea
        ref={titleRef}
        aria-label={t('文档标题')}
        className="block w-full resize-none overflow-hidden bg-transparent text-[2rem] font-bold leading-tight tracking-tight text-foreground outline-none placeholder:text-muted/50 disabled:cursor-default"
        disabled={!writable}
        maxLength={200}
        placeholder={t('无标题')}
        rows={1}
        value={title}
        onBlur={(event) => { setTitleFocus(false); void flushTitle(event.currentTarget.value); }}
        onChange={(event) => setTitle(event.target.value.replace(/\n/g, ''))}
        onFocus={() => { editingTitle.current = true; setTitleFocus(true); }}
        onKeyDown={(event) => {
          // 回车或末尾按 ↓ 确认标题并跳到正文开头；Esc 放弃这次修改。
          if ((event.key === 'Enter' || (event.key === 'ArrowDown' && event.currentTarget.selectionEnd === event.currentTarget.value.length)) && !event.nativeEvent.isComposing) {
            event.preventDefault(); event.currentTarget.blur(); editorRef.current?.commands.focus('start');
          }
          if (event.key === 'Escape') { cancelTitle.current = true; setTitle(meta.title); event.currentTarget.blur(); }
        }}
      />
      <div className="mt-3 flex flex-wrap items-center gap-x-4 gap-y-1 text-xs text-muted">
        {link ? (
          <a className="inline-flex min-w-0 items-center gap-1 hover:text-accent" href={link} rel="noopener" target="_blank" title={t('查看公开页')}>
            <span className="truncate font-mono">{link}</span><ArrowUpRightFromSquare className="size-3 shrink-0" />
          </a>
        ) : <span>{meta.pathSegment ? t('页面路径 /{0}，发布后生效', (resolvedPath ?? meta.pathSegment).replace(/^\//, '')) : models === 'missing' ? t('未接入模型：首次发布时页面路径用随机短名，可在“页面设置”里修改') : t('首次发布时自动生成页面路径，可在“页面设置”里修改')}</span>}
        {meta.lastPublishedAt && <span title={fmtDateTime(meta.lastPublishedAt)}>{t('最后发布于 {0}', fmtRelative(meta.lastPublishedAt))}</span>}
        <WordCount editor={editor} />
        {/* 标题属于元数据，不走草稿：已发布文档改标题后公开页立即更新。 */}
        {titleFocus && meta.state === 'published' && <span className="text-warning">{t('已发布文档的标题修改后会立即更新公开页')}</span>}
      </div>
    </div>
  );
  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <InHeader className="flex h-12 shrink-0 items-center justify-between gap-2 border-b border-separator bg-background px-2 sm:px-3">
        <HStack align="center" gap={1.5} className="min-w-0 flex-1">
          {leading}
          <Breadcrumbs label={t('文档位置')} className="min-w-0">
            <BreadcrumbItem href="/admin/content" onClick={(event) => {
              if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) return;
              event.preventDefault();
              onSelect(null);
            }}>{t('文档')}</BreadcrumbItem>
            {trail.slice(-1).map((doc) => (
              <BreadcrumbItem key={doc.documentId} href={`/admin/content?doc=${encodeURIComponent(doc.documentId)}`} onClick={(event) => {
                if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) return;
                event.preventDefault();
                onSelect(doc.documentId);
              }}><Text maxLines={1}>{doc.title || t('无标题')}</Text></BreadcrumbItem>
            ))}
            <BreadcrumbItem isCurrent><Text weight="semibold" maxLines={1}>{title.trim() || t('无标题')}</Text></BreadcrumbItem>
          </Breadcrumbs>
        </HStack>
        <HStack align="center" gap={1} className="shrink-0">
          <SaveIndicator state={save} />
          {meta.state !== 'published' ? <Token label={t('草稿')} />
            : upToDate ? <Token label={t('已发布')} color="green" />
              : <Token label={t('有未发布的修改')} color="orange" />}
          {writable && <span className="inline-flex" ref={setToolsHost} />}
          <ActionButton label={t('预览')} isDisabled={busy} size="sm" variant="ghost" onClick={preview} icon={<Icon icon={Eye} />} />
          {canPublish && !upToDate && (
            <ActionButton label={meta.state === 'published' ? t('发布更新') : t('发布')} isDisabled={!writable}
              isLoading={busy} size="sm" variant="primary" icon={<Icon icon={PaperPlane} />} onClick={() => void startPublish()} />
          )}
          <MoreMenu label={t('更多操作')} size="sm" alignment="end" items={[
            ...(link ? [{ label: t('查看公开页'), icon: <Icon icon={ArrowUpRightFromSquare} />, onClick: () => window.open(link, '_blank', 'noopener') }] : []),
            { label: t('页面设置'), icon: <Icon icon={Gear} />, isDisabled: !writable, onClick: () => setDialog('settings') },
            { label: t('移动到…'), icon: <Icon icon={FolderArrowRight} />, isDisabled: !writable, onClick: () => setDialog('move') },
            { type: 'divider' },
            { label: t('区块草稿历史'), icon: <Icon icon={ClockArrowRotateLeft} />, onClick: () => {
              const current = editorRef.current;
              const block = current ? editingBlockId(current) : null;
              void flush(true).then((saved) => {
                if (!saved) return;
                setHistoryBlock(block);
                setDialog('blocks');
              });
            } },
            ...(canPublish ? [{ label: t('发布历史'), icon: <Icon icon={ClockArrowRotateLeft} />, onClick: () => setDialog('history') }] : []),
            { label: wide ? t('标准宽度') : t('加宽编辑区'), icon: <Icon icon={ArrowsExpandHorizontal} />, onClick: () => setWide((value) => !value) },
            { label: t('快捷键'), icon: <Icon icon={Keyboard} />, onClick: () => setDialog('shortcuts') },
            ...(canPublish ? [
              { type: 'divider' as const },
              ...(meta.state === 'published' && !upToDate ? [{ label: t('放弃未发布的修改'), icon: <Icon icon={ArrowRotateLeft} />, isDisabled: !writable, onClick: () => void discard() }] : []),
              ...(meta.state === 'published' ? [{ label: t('撤回发布'), icon: <Icon icon={Withdraw} />, isDisabled: !writable, onClick: () => void withdraw() }] : []),
              { label: t('移入回收站'), icon: <Icon icon={TrashBin} />, variant: 'destructive' as const, onClick: () => void remove() },
            ] : []),
          ]} />
        </HStack>
      </InHeader>
      <Editor doc={initial} docs={docs} documentId={documentId} editable={writable} editorRef={editorRef} header={header} toolsHost={toolsHost} wide={wide} onChange={onChange} onLeaveBlock={leaveBlock} />
      {previewURL && <PreviewDialog title={title.trim() || meta.title} url={previewURL} onClose={() => setPreviewURL(null)} />}
      {dialog === 'settings' && <SettingsDialog meta={meta} onClose={() => setDialog(null)} onSaved={async () => { await refreshMeta(); setDialog(null); }} />}
      {dialog === 'move' && (
        <MoveDialog
          docs={docs}
          meta={meta}
          onClose={() => setDialog(null)}
          onMove={(parentId) => act(async () => {
            if (!(await flush())) return;
            await api('/v1/tree:move', { method: 'POST', body: { documentId, newParentId: parentId, beforeDocumentId: null, expectedTreeRevision: treeRevision } });
            await refreshMeta();
            setDialog(null);
            notify.success(t('已移动'));
          })}
        />
      )}
      {dialog === 'shortcuts' && <ShortcutsDialog onClose={() => setDialog(null)} />}
      {dialog === 'blocks' && (
        <BlockHistory documentId={documentId} blockId={historyBlock} writable={writable} onClose={() => setDialog(null)}
          onRestore={async (detail, side) => {
            const editor = editorRef.current;
            if (!editor || !writable || !(await flush(true))) return false;
            const restored = restoreCheckpointBlocks(editor.getJSON() as JSONNode, detail, side, documentId);
            if (!editor.commands.setContent(restored)) return false;
            if (!(await flush(true))) return false;
            setDialog(null);
            notify.success(t('区块已恢复到草稿'));
            return true;
          }}
        />
      )}
      {dialog === 'history' && (
        <HistoryDrawer
          documentId={documentId}
          published={meta.state === 'published'}
          writable={writable}
          onClose={() => setDialog(null)}
          onRollback={(historyId) => rollback(historyId, t('已回滚并重新发布'))}
        />
      )}
    </div>
  );
}

function SaveIndicator({ state }: { state: SaveState }) {
  const base = 'hidden items-center gap-1 whitespace-nowrap text-xs text-muted @xl:inline-flex';
  switch (state.kind) {
    case 'dirty': return <span className={base}>{t('未保存')}</span>;
    case 'saving': return <span className={base}><Spinner size="sm" />{t('保存中')}</span>;
    case 'saved': return <span className={base} title={t('已保存 {0}', fmtTime(state.at))}><CircleCheck className="size-3.5 text-success" />{t('已保存')}</span>;
    case 'error': return <span className="inline-flex items-center gap-1 whitespace-nowrap text-xs text-danger" title={state.message}><CircleExclamation className="size-3.5" />{t('保存失败')}</span>;
    default: return null;
  }
}
