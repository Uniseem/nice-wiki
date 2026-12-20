import { AlertDialog, Banner, Button, Card, Center, ChatComposerInput, ChatMessage, ChatMessageBubble, ChatMessageMetadata, ChatSystemMessage, type ChatToolCallItem, ChatToolCalls, Dialog, DialogHeader, EmptyState, FieldStatus, Heading, HStack, Icon, IconButton, List, ListItem, MoreMenu, SegmentedControl, SegmentedControlItem, Spinner, StatusDot, Text, Timestamp, useClipboard, useMediaQuery, VStack } from '@ui/kit';
import Markdown from 'react-markdown';
import remarkGfm from 'remark-gfm';
import { ArrowCounterclockwiseRegular as ArrowRotateLeft, BotRegular as FaceRobot, TaskListLtrRegular as ListCheck } from '@fluentui/react-icons';
import { api, cn, errorText, fmtDate, InHeader, newKey, t, useStoredState } from '@ui';
import { Fragment, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react';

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
type ActivityEntry = Entry & { startSequence?: number; startedAt?: string };
const path = '/v1/hermes/console';
const maxMessageLength = 4000;
const markdownComponents = { img: () => null, h1: 'h3', h2: 'h4', h3: 'h5' } as const;

function stateLabel(state?: string) {
  switch (state) {
    case 'ready': return t('已就绪');
    case 'running': return t('处理中');
    case 'starting': return t('正在启动');
    case 'restarting': return t('正在重启');
    case 'disabled': return t('未启用');
    case 'queued': return t('排队中');
    case 'steering': return t('等待并入当前轮次');
    case 'completed': return t('已完成');
    case 'failed': return t('执行失败');
    case 'interrupted': return t('已中断');
    default: return t('暂不可用');
  }
}

function stateColor(state?: string) {
  if (state === 'failed' || state === 'unavailable') return 'error';
  if (state === 'interrupted' || state === 'queued') return 'warning';
  if (state === 'ready' || state === 'completed') return 'success';
  if (state === 'running' || state === 'steering' || state === 'starting' || state === 'restarting') return 'accent';
  return 'neutral';
}

const sourceLabel = (source?: Entry['source']) => source === 'chat' ? t('对话') : source === 'visitor' ? t('访客巡检') : t('信箱维护');
const isChatMessage = (entry: Entry) => entry.source === 'chat' && (entry.kind === 'message' || entry.kind === 'reply');
const isActive = (state?: string) => state === 'sending' || state === 'queued' || state === 'steering' || state === 'running';

const hermesExample = `{
  "accountName": "admin",
  "password": "……",
  "model": "deepseek/deepseek-chat",
  "baseUrl": "https://openrouter.ai/api/v1",
  "apiKey": "……"
}`;

export default function HermesPage() {
  const { view, entries, hasOlder, error, loadOlder, loadingOlder, refresh } = useConsole();
  const [text, setText] = useState('');
  const [sending, setSending] = useState(false);
  const [pending, setPending] = useState<Entry[]>([]);
  const [lastSent, setLastSent] = useState('');
  const [sendError, setSendError] = useState('');
  const [restartOpen, setRestartOpen] = useState(false);
  const [restarting, setRestarting] = useState(false);
  const [restartError, setRestartError] = useState('');
  const [dock, setDock] = useStoredState('nw-hermes-activity-dock', false);
  const [activityOpen, setActivityOpen] = useState(false);
  const [activityFilter, setActivityFilter] = useState('all');
  const wide = useMediaQuery('(min-width: 80rem)');
  const narrow = useMediaQuery('(max-width: 40rem)');
  const density = narrow ? 'compact' : 'spacious';
  const draftKey = useRef<{ text: string; id: string } | null>(null);
  const isSending = useRef(false);
  const transcript = useRef<HTMLDivElement>(null);
  const scroller = useRef<HTMLDivElement>(null);
  const atBottom = useRef(true);
  const anchor = useRef<{ scroll: HTMLElement; entry: HTMLElement; top: number } | null>(null);
  const { history, messageIds, replyIds, runs, guides, steps, activity } = useMemo(() => consoleThread(entries), [entries]);
  const messages = [...history, ...pending.filter(entry => !messageIds.has(entry.runId))];
  const limitReached = Array.from(text.trim()).length > maxMessageLength;

  useEffect(() => {
    setPending(current => current.some(entry => messageIds.has(entry.runId))
      ? current.filter(entry => !messageIds.has(entry.runId)) : current);
  }, [messageIds]);

  // 停在底部时，新消息和处理步骤到来后继续贴住底部；往上翻阅时不打扰。
  useLayoutEffect(() => {
    const box = scroller.current;
    if (box && atBottom.current) box.scrollTop = box.scrollHeight;
  }, [entries, pending]);

  useLayoutEffect(() => {
    if (lastSent) document.getElementById(`hermes-message-${lastSent}`)?.scrollIntoView({ block: 'nearest' });
  }, [lastSent]);

  const readHistory = () => loadOlder(() => {
    const scroll = transcript.current?.closest<HTMLElement>('[data-chat-scroll]');
    if (!scroll) return;
    const top = scroll.getBoundingClientRect().top;
    const entry = Array.from(scroll.querySelectorAll<HTMLElement>('[data-hermes-entry]'))
      .find(item => item.getBoundingClientRect().bottom > top);
    if (entry) anchor.current = { scroll, entry, top: entry.getBoundingClientRect().top };
  });

  useLayoutEffect(() => {
    if (!anchor.current) return;
    const { scroll, entry, top } = anchor.current;
    anchor.current = null;
    scroll.scrollTop += entry.getBoundingClientRect().top - top;
  }, [entries]);

  useEffect(() => {
    const scroll = transcript.current?.closest<HTMLElement>('[data-chat-scroll]');
    if (!scroll || !hasOlder) return;
    let last = scroll.scrollTop;
    const onScroll = () => {
      const top = scroll.scrollTop;
      const upward = top < last;
      last = top;
      if (upward && top < 24) void readHistory();
    };
    scroll.addEventListener('scroll', onScroll, { passive: true });
    return () => scroll.removeEventListener('scroll', onScroll);
  }, [entries, hasOlder]);

  const send = async (value: string) => {
    const message = value.trim();
    if (!message || Array.from(message).length > maxMessageLength || isSending.current || !view?.enabled) return;
    if (draftKey.current?.text !== message) draftKey.current = { text: message, id: newKey() };
    const id = draftKey.current.id;
    isSending.current = true;
    setSending(true);
    setSendError('');
    setText(current => current.trim() === message ? '' : current);
    setPending(current => [...current, { sequence: 0, runId: id, kind: 'message', source: 'chat', text: message, state: 'sending', at: new Date().toISOString() }]);
    setLastSent(id);
    try {
      await api('/v1/hermes/messages', { method: 'POST', body: { text: message }, idempotencyKey: id });
      setPending(current => current.map(entry => entry.runId === id ? { ...entry, state: 'queued' } : entry));
      draftKey.current = null;
    } catch (cause) {
      setPending(current => current.filter(entry => entry.runId !== id));
      setText(current => current || message);
      setSendError(errorText(cause));
    } finally {
      isSending.current = false;
      setSending(false);
      refresh();
    }
  };

  const restart = async () => {
    setRestartOpen(false);
    setRestartError('');
    setRestarting(true);
    try {
      await api('/v1/hermes/restart', { method: 'POST' });
    } catch (cause) {
      setRestartError(errorText(cause));
    } finally {
      setRestarting(false);
    }
  };

  const activityLabel = t('操作记录');
  const activityPanel = (
    <Activity entries={activity} filter={activityFilter} onFilter={setActivityFilter} hasOlder={hasOlder} loadingOlder={loadingOlder} loadOlder={loadOlder} />
  );

  return (
    <VStack as="section" className="min-h-0 flex-1" aria-labelledby="hermes-heading">
      <InHeader className="flex h-12 shrink-0 items-center border-b border-separator bg-background px-4">
        <HStack align="center" hAlign="between" gap={3} className="w-full min-w-0">
          <HStack gap={2} align="center" className="min-w-0">
            <Heading id="hermes-heading" level={4} accessibilityLevel={1}>Hermes</Heading>
            {view && <HStack align="center" gap={1.5} wrap="wrap" role="status">
              <HStack align="center" gap={1}>
                <StatusDot variant={stateColor(view.status)} label={stateLabel(view.status)} aria-hidden isPulsing={view.status === 'running'} />
                <Text type="supporting" color="secondary">{stateLabel(view.status)}</Text>
              </HStack>
              {view.queued > 0 && <Text type="supporting" color="secondary">{t('排队 {0} 条', view.queued)}</Text>}
            </HStack>}
          </HStack>
          <HStack align="center" gap={1} className="shrink-0">
            <IconButton label={activityLabel} tooltip={activityLabel} icon={<Icon icon={ListCheck} />}
              size="sm" variant={(wide ? dock : activityOpen) ? 'secondary' : 'ghost'}
              aria-expanded={wide ? dock : activityOpen}
              onClick={() => wide ? setDock(!dock) : setActivityOpen(true)} />
            <MoreMenu label={t('更多操作')} size="sm" alignment="end" items={[{
              label: t('强制重启 Hermes'), icon: <Icon icon={ArrowRotateLeft} />,
              isDisabled: !view?.enabled || view.status === 'restarting' || restarting,
              onClick: () => setRestartOpen(true),
            }]} />
          </HStack>
        </HStack>
      </InHeader>

      {error && <Banner container="section" status="error" title={t('加载失败')} description={error} />}
      {restartError && <Banner container="section" status="error" title={restartError} isDismissable onDismiss={() => setRestartError('')} />}
      <HStack className="min-h-0 flex-1" align="stretch">
        <div className="flex min-h-0 min-w-0 flex-1 flex-col bg-background">
          <div ref={scroller} data-chat-scroll="" className="min-h-0 flex-1 overflow-y-auto [overflow-anchor:none]"
            onScroll={(event) => { const box = event.currentTarget; atBottom.current = box.scrollHeight - box.scrollTop - box.clientHeight < 48; }}>
            {!messages.length ? (
              <div className="flex h-full items-center justify-center px-6">
                {!view && !error ? <Spinner label={t('加载中…')} /> : view?.enabled === false
                  ? <EmptyState icon={<RobotMark large />} title={t('Hermes 未启用')}
                      description={t('Hermes 是站内维护助手：处理翻译失败等故障信件，也可以按你的吩咐调整站点。启动 nice-wiki 时加上 --hermes-config ./hermes.json 即可启用：')}
                      actions={<VStack gap={2} className="w-full max-w-sm text-start">
                        <pre className="w-full overflow-x-auto rounded-[var(--nw-radius-control)] border border-border bg-surface-secondary p-3 font-mono text-xs leading-5 text-foreground">{hermesExample}</pre>
                        <Text type="supporting" color="secondary">{t('账号用本站的超级管理员，模型要支持 OpenAI 兼容的工具调用；文件权限设为 0600。')}</Text>
                      </VStack>} />
                  : <EmptyState icon={<RobotMark large />} title={t('与 Hermes 对话')} description={t('询问维护进度，或交办站内任务。')}
                      actions={<HStack gap={2} wrap="wrap" className="justify-center">
                        {[
                          t('查看当前故障信箱与访客巡检'),
                          t('检查翻译进度与知识库索引状态'),
                          t('查看当前生效的提示词版本'),
                        ].map(prompt => (
                          <Button key={prompt} label={prompt} size="sm" variant="secondary" isDisabled={sending} onClick={() => void send(prompt)} />
                        ))}
                      </HStack>} />}
              </div>
            ) : (
              <div ref={transcript} className={cn('mx-auto flex w-full max-w-3xl flex-col px-3 py-5 sm:px-5', density === 'compact' ? 'gap-3' : 'gap-5')}
                aria-busy={messages.some(entry => entry.kind === 'message' && isActive(runs.get(entry.runId)?.state ?? entry.state)) || undefined}>
                {hasOlder && <Center><Button label={t('读取更早记录')} size="sm" variant="ghost" isLoading={loadingOlder} onClick={() => void readHistory()} /></Center>}
                {messages.map((entry, index) => {
                  const user = entry.kind === 'message';
                  const guide = guides.get(entry.runId);
                  const calls = steps.get(guide?.target ?? entry.runId) ?? [];
                  const visibleCalls = guide ? calls.filter(call => (call.startSequence ?? call.sequence) > guide.sequence) : calls;
                  const runEntry = runs.get(entry.runId);
                  const state = runEntry?.state ?? entry.state;
                  const merged = Boolean(user && state === 'completed' && runEntry?.target && replyIds.has(runEntry.target));
                  return (
                    <Fragment key={user ? `message-${entry.runId ?? entry.sequence}` : entry.sequence}>
                      {(index === 0 || fmtDate(entry.at) !== fmtDate(messages[index - 1].at)) &&
                        <ChatSystemMessage variant="divider"><Timestamp format="date" value={entry.at} /></ChatSystemMessage>}
                      <Message entry={entry} showAvatar={!narrow} steps={user ? [] : visibleCalls} />
                      {user && !replyIds.has(entry.runId) && (
                        merged
                          ? <ChatSystemMessage>{t('已并入下方回复')}</ChatSystemMessage>
                          : <RunProgress state={state} detail={runEntry?.text} steps={visibleCalls} showAvatar={!narrow}
                              retrying={sending} onRetry={(state === 'failed' || state === 'interrupted') && entry.text ? () => void send(entry.text!) : undefined} />
                      )}
                    </Fragment>
                  );
                })}
              </div>
            )}
          </div>
          {view?.enabled !== false && (
            <div className="shrink-0 px-3 pb-4 pt-2 sm:px-5">
              <VStack className="mx-auto" width="100%" maxWidth="46rem" gap={1}>
                <div className="nw-input flex items-end gap-1 p-1.5">
                  <ChatComposerInput className="min-w-0 flex-1 self-center" label={t('输入维护消息')}
                    placeholder={t('输入维护消息')} isDisabled={!view?.enabled} value={text}
                    onChange={(value) => { setText(value); setSendError(''); }} onSubmit={(value) => void send(value)}
                    maxRows={6} pasteAsToken={false} hasHistory={false} />
                  <IconButton label={t('发送')} icon={<Icon icon="arrowUp" />}
                    variant="primary" isLoading={sending} isDisabled={!view?.enabled || !text.trim() || limitReached} onClick={() => void send(text)} />
                </div>
                {(limitReached || sendError) && <FieldStatus variant="detached" type={limitReached ? 'warning' : 'error'}
                  message={limitReached ? t('最多输入 {0} 个字符', maxMessageLength) : sendError} />}
              </VStack>
            </div>
          )}
        </div>
        {wide && dock && <VStack as="aside" aria-label={activityLabel}
          className="min-h-0 w-80 shrink-0 border-s border-separator bg-surface 2xl:w-96">
          <header className="flex h-11 shrink-0 items-center border-b border-separator px-4"><Heading level={4}>{activityLabel}</Heading></header>
          {activityPanel}
        </VStack>}
      </HStack>

      <Dialog isOpen={!wide && activityOpen} onOpenChange={setActivityOpen} width="36rem" padding={0}>
        <DialogHeader title={activityLabel} className="px-5 py-3" onOpenChange={setActivityOpen} />
        {activityOpen && !wide && activityPanel}
      </Dialog>
      <AlertDialog isOpen={restartOpen} onOpenChange={setRestartOpen}
        title={t('强制重启 Hermes')} description={t('会重新加载 hermes.json 配置并中断正在执行的轮次，待办和已保存的对话会保留。')}
        actionLabel={t('强制重启 Hermes')} cancelLabel={t('取消')} onAction={() => void restart()} />
    </VStack>
  );
}

function useConsole() {
  const [view, setView] = useState<ConsoleView | null>(null);
  const [entries, setEntries] = useState<Entry[]>([]);
  const [hasOlder, setHasOlder] = useState(false);
  const [error, setError] = useState('');
  const [loadingOlder, setLoadingOlder] = useState(false);
  const older = useRef<AbortController | null>(null);
  const refresh = useRef(() => {});

  useEffect(() => {
    const abort = new AbortController();
    let timer: number;
    let cursor = 0;
    let initialized = false;
    let fetching = false;
    let refreshRequested = false;
    const poll = async () => {
      if (fetching) {
        refreshRequested = true;
        return;
      }
      fetching = true;
      let delay = 1500;
      try {
        const result = await api<ConsoleView>(cursor ? `${path}?after=${cursor}` : path, { signal: abort.signal });
        if (abort.signal.aborted) return;
        if (result.status === 'running' || result.queued > 0) delay = 400;
        let incoming = result.entries;
        if (!initialized) {
          let more = result.hasMore;
          let lookback = 0;
          // 工具流水密集时最多向前读取 3 页查找最近对话，避免无对话站点打开时连续翻完整库。
          while (more && incoming.length && !incoming.some(isChatMessage) && lookback < 3) {
            lookback++;
            const page = await api<ConsoleView>(`${path}?before=${incoming[0].sequence}`, { signal: abort.signal });
            if (abort.signal.aborted) return;
            if (!page.entries.length) break;
            incoming = [...page.entries, ...incoming];
            more = page.hasMore;
          }
          setHasOlder(more);
          initialized = true;
        } else if (cursor && result.hasMore) {
          delay = 0;
        }
        if (incoming.length) {
          cursor = incoming.at(-1)!.sequence;
          setEntries(current => appendEntries(current, incoming));
        }
        setView(result);
        setError('');
      } catch (cause) {
        if (!abort.signal.aborted) setError(errorText(cause));
      } finally {
        fetching = false;
        if (!abort.signal.aborted && !document.hidden) timer = window.setTimeout(() => void poll(), refreshRequested ? 0 : delay);
        refreshRequested = false;
      }
    };
    const onVisibility = () => {
      window.clearTimeout(timer);
      if (!document.hidden && !abort.signal.aborted) void poll();
    };
    document.addEventListener('visibilitychange', onVisibility);
    refresh.current = () => { window.clearTimeout(timer); void poll(); };
    void poll();
    return () => {
      abort.abort();
      document.removeEventListener('visibilitychange', onVisibility);
      refresh.current = () => {};
      older.current?.abort();
      window.clearTimeout(timer);
    };
  }, []);

  const loadOlder = async (beforeInsert?: () => void) => {
    if (!entries.length || !hasOlder || older.current) return;
    const abort = new AbortController();
    older.current = abort;
    setLoadingOlder(true);
    try {
      const result = await api<ConsoleView>(`${path}?before=${entries[0].sequence}`, { signal: abort.signal });
      if (abort.signal.aborted) return;
      beforeInsert?.();
      setEntries(current => appendEntries(result.entries, current));
      setHasOlder(result.hasMore);
    } catch (cause) {
      if (!abort.signal.aborted) setError(errorText(cause));
    } finally {
      older.current = null;
      if (!abort.signal.aborted) setLoadingOlder(false);
    }
  };
  return { view, entries, hasOlder, error, loadOlder, loadingOlder, refresh: () => refresh.current() };
}

function appendEntries(first: Entry[], second: Entry[]): Entry[] {
  const entries = new Map(first.map(entry => [entry.sequence, entry]));
  for (const entry of second) entries.set(entry.sequence, entry);
  return Array.from(entries.values()).sort((a, b) => a.sequence - b.sequence);
}

function RobotMark({ large = false }: { large?: boolean }) {
  return <Center className={`${large ? 'size-12 rounded-2xl' : 'size-8 rounded-xl'} shrink-0 bg-default`}>
    <Icon icon={FaceRobot} color="accent" size={large ? 'lg' : 'sm'} />
  </Center>;
}

function Message({ entry, showAvatar, steps }: { entry: Entry; showAvatar: boolean; steps: ActivityEntry[] }) {
  const user = entry.kind === 'message';
  const message = entry.text ?? '';
  const { copy, isCopied } = useClipboard({ announce: t('已复制') });
  const meta = <ChatMessageMetadata
    timestamp={<Timestamp value={entry.at} format="time" />}
    footer={!user && <IconButton label={isCopied ? t('已复制') : t('复制回复')} tooltip={t('复制回复')}
        icon={<Icon icon={isCopied ? 'check' : 'copy'} />} size="sm" variant="ghost" onClick={() => void copy(message)} />}
  />;
  return <ChatMessage id={user ? `hermes-message-${entry.runId}` : undefined} data-hermes-entry=""
    sender={user ? 'user' : 'assistant'} avatar={!user && showAvatar ? <RobotMark /> : undefined}>
    <ChatMessageBubble name={user ? undefined : 'Hermes'} className={user ? undefined : 'border border-border'}
      width={user ? undefined : '100%'} metadata={meta}>
      {user ? <Text className="whitespace-pre-wrap break-words">{message}</Text>
        : <VStack gap={3}>
          <ToolSteps steps={steps} />
          <div className="nw-prose nw-prose-compact"><Markdown remarkPlugins={[remarkGfm]} components={markdownComponents}>{message}</Markdown></div>
        </VStack>}
    </ChatMessageBubble>
  </ChatMessage>;
}

function RunProgress({ state, detail, steps, showAvatar, retrying, onRetry }: {
  state?: string; detail?: string; steps: ActivityEntry[]; showAvatar: boolean; retrying?: boolean; onRetry?: () => void;
}) {
  if (!state) return null;
  const active = isActive(state);
  const label = state === 'sending' ? t('正在发送…')
    : state === 'queued' ? t('已收到，等待 Hermes 处理')
      : state === 'running' ? t('Hermes 正在处理…') : stateLabel(state);
  return <ChatMessage sender="assistant" avatar={showAvatar ? <RobotMark /> : undefined}>
    <ChatMessageBubble name="Hermes" className="border border-border" width="100%">
      <VStack gap={2}>
        <HStack align="center" hAlign="between" gap={2} wrap="wrap">
          <HStack align="center" gap={2} role="status">
            {active ? <Spinner size="sm" aria-hidden /> : <StatusDot variant={stateColor(state)} label={label} aria-hidden />}
            <Text color="secondary" type="supporting">{label}</Text>
          </HStack>
          {onRetry && <Button label={t('重新发送')} size="sm" variant="secondary" icon={<Icon icon={ArrowRotateLeft} />} isDisabled={retrying} onClick={onRetry} />}
        </HStack>
        {detail && <Text color="secondary" type="supporting" className="whitespace-pre-wrap break-words">{detail}</Text>}
        <ToolSteps steps={steps} />
      </VStack>
    </ChatMessageBubble>
  </ChatMessage>;
}

function ToolSteps({ steps }: { steps: ActivityEntry[] }) {
  if (!steps.length) return null;
  const calls: ChatToolCallItem[] = steps.map(step => ({
    key: String(step.startSequence ?? step.sequence),
    name: toolLabel(step.tool),
    target: step.target,
    status: step.state === 'running' ? 'running' : step.state === 'completed' ? 'complete' : 'error',
    duration: step.startedAt ? `${Math.max(0.1, (Date.parse(step.at) - Date.parse(step.startedAt)) / 1000).toFixed(1)}s` : undefined,
    errorMessage: step.state === 'failed' ? (step.statusCode ? `HTTP ${step.statusCode}` : stateLabel(step.state)) : undefined,
  }));
  return <ChatToolCalls calls={calls} label={t('执行过程')} />;
}

function consoleThread(entries: Entry[]) {
  const history = entries.filter(isChatMessage);
  const messageIds = new Set(history.filter(entry => entry.kind === 'message').map(entry => entry.runId));
  const replyIds = new Set(history.filter(entry => entry.kind === 'reply').map(entry => entry.runId));
  const runs = new Map<string | undefined, Entry>();
  const guides = new Map<string | undefined, Entry>();
  for (const entry of entries) {
    if (entry.kind !== 'run' || entry.source !== 'chat') continue;
    runs.set(entry.runId, entry);
    if (entry.state === 'steering') guides.set(entry.runId, entry);
    else if (entry.state === 'queued' || entry.state === 'running') guides.delete(entry.runId);
  }
  const activity = activityRows(entries);
  const steps = new Map<string | undefined, ActivityEntry[]>();
  for (const entry of [...activity].reverse()) {
    if (entry.kind !== 'tool') continue;
    const calls = steps.get(entry.runId) ?? [];
    calls.push(entry);
    steps.set(entry.runId, calls);
  }
  return { history, messageIds, replyIds, runs, guides, steps, activity };
}

function activityRows(entries: Entry[]) {
  const rows: ActivityEntry[] = [];
  const open = new Map<string, number[]>();
  const legacyReplies = new Map<string, Entry>();
  for (const entry of entries) {
    if (entry.kind === 'reply' && entry.source !== 'chat' && entry.runId && entry.text) {
      legacyReplies.set(entry.runId, entry);
    }
  }
  const attachedReplies = new Set<string>();
  for (const entry of entries) {
    if (isChatMessage(entry) || entry.kind === 'message') continue;
    if (entry.kind === 'reply' && entry.source !== 'chat' && entry.runId) continue;
    if (entry.kind === 'tool' || entry.kind === 'run') {
      const key = JSON.stringify([entry.kind, entry.runId, entry.tool, entry.target]);
      const pending = open.get(key) ?? [];
      if (entry.state === 'running') {
        pending.push(rows.length);
        open.set(key, pending);
      } else if (pending.length) {
        const index = pending.shift()!;
        const fallbackText = entry.kind === 'run' && entry.runId ? legacyReplies.get(entry.runId)?.text : undefined;
        if (entry.kind === 'run' && entry.runId && fallbackText) attachedReplies.add(entry.runId);
        rows[index] = { ...entry, text: entry.text || fallbackText, startSequence: rows[index].sequence, startedAt: rows[index].at };
        continue;
      }
    }
    if (entry.kind === 'run' && entry.runId && !entry.text && legacyReplies.has(entry.runId)) {
      attachedReplies.add(entry.runId);
      rows.push({ ...entry, text: legacyReplies.get(entry.runId)?.text });
      continue;
    }
    rows.push(entry);
  }
  for (const [runId, reply] of legacyReplies) {
    if (!attachedReplies.has(runId)) rows.push({ ...reply, state: reply.state || 'completed' });
  }
  return rows.sort((a, b) => b.sequence - a.sequence);
}

function toolLabel(tool?: string) {
  switch (tool) {
    case 'inbox_list': return t('查看故障信箱');
    case 'inbox_read': return t('读取故障邮件');
    case 'inbox_update': return t('更新故障邮件');
    case 'wiki_prompt': return t('提示词');
    case 'wiki_api': return 'Wiki API';
    default: return tool ?? '';
  }
}

function Activity({ entries, filter, onFilter, hasOlder, loadOlder, loadingOlder }: {
  entries: ActivityEntry[]; filter: string; onFilter: (filter: string) => void; hasOlder: boolean; loadOlder: () => Promise<void>; loadingOlder: boolean;
}) {
  const records = filter === 'failed'
    ? entries.filter(entry => entry.state === 'failed' || entry.state === 'interrupted')
    : filter === 'runs'
      ? entries.filter(entry => entry.kind !== 'tool')
      : entries;
  return <VStack gap={3} className="min-h-0 flex-1 overflow-auto overscroll-contain px-4 py-4">
    <SegmentedControl label={t('操作记录')} value={filter} onChange={onFilter} layout="fill" size="sm">
      <SegmentedControlItem value="all" label={t('全部')} />
      <SegmentedControlItem value="runs" label={t('巡检与维护')} />
      <SegmentedControlItem value="failed" label={t('异常')} />
    </SegmentedControl>
    {records.length ? <List hasDividers aria-label={t('操作记录')}>
      {records.map(entry => {
        const effectiveState = entry.kind === 'reply' ? (entry.state || 'completed') : entry.state;
        const duration = entry.startedAt && effectiveState !== 'running'
          ? `${Math.max(0.1, (Date.parse(entry.at) - Date.parse(entry.startedAt)) / 1000).toFixed(1)}s`
          : '';
        return (
          <ListItem key={entry.sequence} align="first-line"
            startContent={<StatusDot variant={stateColor(effectiveState)} label={stateLabel(effectiveState)} aria-hidden />}
            label={<Text weight="semibold">{entry.kind === 'tool' ? toolLabel(entry.tool) : entry.kind === 'process' ? 'Hermes' : sourceLabel(entry.source)}</Text>}
            description={<VStack gap={0.5}>
              <Text type="supporting" color="secondary">{entry.kind === 'tool' && `${sourceLabel(entry.source)} · `}{stateLabel(effectiveState)}{entry.statusCode ? ` · ${entry.statusCode}` : ''}{duration ? ` · ${duration}` : ''}</Text>
              {entry.kind === 'tool' && entry.target && <Text type="supporting" color="secondary" maxLines={2} wordBreak="break-all">{entry.target}</Text>}
              {entry.kind !== 'tool' && entry.text && <Text type="supporting" color="secondary" className="whitespace-pre-wrap break-words">{entry.text}</Text>}
            </VStack>}
            endContent={<Timestamp value={entry.at} format="time" />}
          />
        );
      })}
    </List> : <EmptyState title={t('暂无活动')} isCompact />}
    {hasOlder && <Center><Button label={t('读取更早记录')} variant="ghost" size="sm" isLoading={loadingOlder} onClick={() => void loadOlder()} /></Center>}
  </VStack>;
}
