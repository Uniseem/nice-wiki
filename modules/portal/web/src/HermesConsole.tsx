import { ArrowRotateLeft, FaceRobot, PaperPlane } from '@gravity-ui/icons';
import { Button, Chip, Drawer } from '@heroui/react';
import { api, confirmAction, ErrorBlock, errorText, fmtTime, LoadingBlock, newKey, Notice, notify, t } from '@ui';
import { useEffect, useRef, useState, type FormEvent } from 'react';

type Entry = {
  sequence: number;
  runId?: string;
  kind: 'message' | 'reply' | 'run' | 'tool' | 'process';
  source?: 'chat' | 'mail' | 'visitor';
  text?: string;
  tool?: string;
  target?: string;
  state?: string;
  statusCode?: number;
  at: string;
};
type ConsoleView = { enabled: boolean; status: string; entries: Entry[]; queued: number; hasMore: boolean };
const path = '/v1/hermes/console';

const stateLabel = (state?: string) => {
  switch (state) {
    case 'ready': return t('已就绪');
    case 'running': return t('处理中');
    case 'starting': return t('正在启动');
    case 'restarting': return t('正在重启');
    case 'disabled': return t('未启用');
    case 'queued': return t('排队中');
    case 'completed': return t('已完成');
    case 'failed': return t('执行失败');
    case 'interrupted': return t('已中断');
    default: return t('暂不可用');
  }
};
const sourceLabel = (source?: Entry['source']) => source === 'chat' ? t('对话') : source === 'visitor' ? t('访客巡检') : t('信箱维护');

export function HermesConsole() {
  const [open, setOpen] = useState(false);
  return (
    <>
      <Button size="sm" variant="ghost" onPress={() => setOpen(true)} aria-label={t('Hermes 对话')}>
        <FaceRobot /><span className="hidden sm:inline">Hermes</span>
      </Button>
      <Drawer.Backdrop isOpen={open} onOpenChange={setOpen}>
        <Drawer.Content placement="right">
          <Drawer.Dialog aria-label={t('Hermes 对话')} className="flex h-full w-[min(100vw,36rem)] max-w-none flex-col p-0">
            {open && <ConsolePanel onClose={() => setOpen(false)} />}
          </Drawer.Dialog>
        </Drawer.Content>
      </Drawer.Backdrop>
    </>
  );
}

function ConsolePanel({ onClose }: { onClose: () => void }) {
  const [view, setView] = useState<ConsoleView | null>(null);
  const [entries, setEntries] = useState<Entry[]>([]);
  const [hasOlder, setHasOlder] = useState(false);
  const [error, setError] = useState<unknown>(null);
  const [text, setText] = useState('');
  const [tab, setTab] = useState<'chat' | 'activity'>('chat');
  const [sending, setSending] = useState(false);
  const [restarting, setRestarting] = useState(false);
  const [loadingOlder, setLoadingOlder] = useState(false);
  const draftKey = useRef<{ text: string; id: string } | null>(null);
  const scroller = useRef<HTMLDivElement>(null);
  const follow = useRef(true);

  useEffect(() => {
    const abort = new AbortController();
    let timer: number;
    let cursor = 0;
    let initialized = false;
    const poll = async () => {
      let delay = 1500;
      try {
        const result = await api<ConsoleView>(cursor ? `${path}?after=${cursor}` : path, { signal: abort.signal });
        if (abort.signal.aborted) return;
        if (!initialized) {
          setHasOlder(result.hasMore);
          initialized = true;
        } else if (cursor && result.hasMore) {
          delay = 0;
        }
        if (result.entries.length) {
          cursor = result.entries.at(-1)!.sequence;
          setEntries(current => appendEntries(current, result.entries));
        }
        setView(result);
        setError(null);
      } catch (cause) {
        if (!abort.signal.aborted) setError(cause);
      }
      if (!abort.signal.aborted) timer = window.setTimeout(() => void poll(), delay);
    };
    void poll();
    return () => { abort.abort(); window.clearTimeout(timer); };
  }, []);

  useEffect(() => {
    if (follow.current && scroller.current) scroller.current.scrollTop = scroller.current.scrollHeight;
  }, [entries, tab]);

  const loadOlder = async () => {
    const first = entries[0];
    if (!first || loadingOlder) return;
    setLoadingOlder(true);
    follow.current = false;
    try {
      const result = await api<ConsoleView>(`${path}?before=${first.sequence}`);
      setEntries(current => appendEntries(result.entries, current));
      setHasOlder(result.hasMore);
    } catch (cause) {
      notify.error(errorText(cause));
    } finally { setLoadingOlder(false); }
  };

  const send = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    const message = text.trim();
    if (!message || sending || !view?.enabled) return;
    if (draftKey.current?.text !== message) draftKey.current = { text: message, id: newKey() };
    setSending(true);
    try {
      await api('/v1/hermes/messages', { method: 'POST', body: { text: message }, idempotencyKey: draftKey.current.id });
      setText(current => current.trim() === message ? '' : current);
      draftKey.current = null;
      follow.current = true;
    } catch (cause) {
      notify.error(errorText(cause));
    } finally { setSending(false); }
  };

  const restart = async () => {
    if (!view?.enabled || restarting) return;
    const accepted = await confirmAction({
      title: t('强制重启 Hermes'),
      body: t('会中断正在执行的轮次，待办和已保存的对话会保留。'),
      confirmLabel: t('强制重启 Hermes'), tone: 'warning',
    });
    if (!accepted) return;
    setRestarting(true);
    try {
      await api('/v1/hermes/restart', { method: 'POST' });
      setView(current => current && { ...current, status: 'restarting' });
    } catch (cause) {
      notify.error(errorText(cause));
    } finally { setRestarting(false); }
  };

  const visible = entries.filter(entry => tab === 'activity' ? entry.kind !== 'message' && !(entry.kind === 'reply' && entry.source === 'chat')
    : entry.source === 'chat' && (entry.kind === 'message' || entry.kind === 'reply' || (entry.kind === 'run' && entry.state !== 'completed')));
  return (
    <>
      <Drawer.Header className="flex shrink-0 items-start justify-between gap-3 border-b border-separator px-5 py-4">
        <div className="min-w-0 space-y-1">
          <Drawer.Heading>Hermes</Drawer.Heading>
          {view && <div className="flex flex-wrap items-center gap-2">
            <Chip size="sm" variant="soft" color={view.status === 'ready' ? 'success' : view.status === 'running' ? 'accent' : 'default'}>{stateLabel(view.status)}</Chip>
            {view.queued > 0 && <span className="text-xs text-muted">{t('排队 {0} 条', view.queued)}</span>}
          </div>}
        </div>
        <div className="flex shrink-0 items-center gap-1">
          <Button size="sm" variant="ghost" isDisabled={!view?.enabled || view.status === 'restarting'} isPending={restarting} onPress={() => void restart()}>
            <ArrowRotateLeft />{t('强制重启 Hermes')}
          </Button>
          <Button size="sm" variant="ghost" onPress={onClose}>{t('关闭')}</Button>
        </div>
      </Drawer.Header>
      <div className="flex shrink-0 gap-2 border-b border-separator px-5 py-2">
        <Button size="sm" variant={tab === 'chat' ? 'primary' : 'ghost'} onPress={() => { follow.current = true; setTab('chat'); }}>{t('对话')}</Button>
        <Button size="sm" variant={tab === 'activity' ? 'primary' : 'ghost'} onPress={() => { follow.current = true; setTab('activity'); }}>{t('操作')}</Button>
      </div>
      <div ref={scroller} className="min-h-0 flex-1 overflow-y-auto px-5 py-4"
        onScroll={(event) => { const node = event.currentTarget; follow.current = node.scrollHeight - node.scrollTop - node.clientHeight < 64; }}>
        {error != null && <ErrorBlock error={error} />}
        {!view && !error && <LoadingBlock lines={4} />}
        {view && !view.enabled && <Notice status="warning">{t('使用 --hermes-config 启用 Hermes。')}</Notice>}
        {hasOlder && <Button className="mb-3" size="sm" variant="ghost" isPending={loadingOlder} onPress={() => void loadOlder()}>{t('读取更早记录')}</Button>}
        {view && !visible.length && <p className="py-3 text-sm text-muted">{t('暂无活动')}</p>}
        <ol className="space-y-3">
          {visible.map(entry => <ConsoleRow key={entry.sequence} entry={entry} />)}
        </ol>
      </div>
      {tab === 'chat' && <form onSubmit={send} className="flex shrink-0 items-end gap-2 border-t border-separator px-5 py-4">
        <textarea
          aria-label={t('输入维护消息')} placeholder={t('输入维护消息')} rows={2} maxLength={4000}
          className="min-w-0 flex-1 resize-y rounded-md border border-separator bg-background px-3 py-2 text-sm"
          value={text} disabled={!view?.enabled} onChange={event => setText(event.target.value)}
        />
        <Button type="submit" isPending={sending} isDisabled={!view?.enabled || !text.trim()}>
          <PaperPlane />{t('发送')}
        </Button>
      </form>}
    </>
  );
}

function appendEntries(first: Entry[], second: Entry[]): Entry[] {
  const entries = new Map(first.map(entry => [entry.sequence, entry]));
  for (const entry of second) entries.set(entry.sequence, entry);
  return Array.from(entries.values()).sort((a, b) => a.sequence - b.sequence);
}

function ConsoleRow({ entry }: { entry: Entry }) {
  if (entry.kind === 'message' || entry.kind === 'reply') {
    return <li className={entry.kind === 'message' ? 'ms-8 rounded-lg bg-default p-3' : 'me-8 rounded-lg border border-separator p-3'}>
      <div className="mb-1 flex items-center justify-between gap-2 text-xs text-muted">
        <span>{entry.kind === 'message' ? t('你') : 'Hermes'}{entry.source !== 'chat' ? ` · ${sourceLabel(entry.source)}` : ''}</span>
        <time dateTime={entry.at}>{fmtTime(entry.at)}</time>
      </div>
      <p className="whitespace-pre-wrap break-words text-sm">{entry.text}</p>
    </li>;
  }
  return <li className="flex items-start justify-between gap-3 rounded-md border border-separator px-3 py-2 text-xs text-muted">
    <span className="min-w-0">
      <span className="font-medium text-foreground">{entry.kind === 'tool' ? entry.tool : entry.kind === 'process' ? 'Hermes' : sourceLabel(entry.source)}</span>
      {entry.target && <span className="mt-0.5 block break-all font-mono">{entry.target}</span>}
    </span>
    <span className="shrink-0 text-end">{stateLabel(entry.state)}{entry.statusCode ? ` · ${entry.statusCode}` : ''}<time className="block" dateTime={entry.at}>{fmtTime(entry.at)}</time></span>
  </li>;
}
