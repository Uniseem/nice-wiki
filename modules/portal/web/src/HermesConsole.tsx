import { AlertDialog } from '@astryxdesign/core/AlertDialog';
import { Banner } from '@astryxdesign/core/Banner';
import { Button } from '@astryxdesign/core/Button';
import { Card } from '@astryxdesign/core/Card';
import { Center } from '@astryxdesign/core/Center';
import { ChatComposerInput, ChatLayout, ChatMessage, ChatMessageBubble, ChatMessageList, ChatMessageMetadata, ChatSystemMessage } from '@astryxdesign/core/Chat';
import { Dialog, DialogHeader } from '@astryxdesign/core/Dialog';
import { EmptyState } from '@astryxdesign/core/EmptyState';
import { FieldStatus } from '@astryxdesign/core/FieldStatus';
import { Icon } from '@astryxdesign/core/Icon';
import { IconButton } from '@astryxdesign/core/IconButton';
import { HStack, LayoutHeader, VStack } from '@astryxdesign/core/Layout';
import { List, ListItem } from '@astryxdesign/core/List';
import { Markdown } from '@astryxdesign/core/Markdown';
import { MoreMenu } from '@astryxdesign/core/MoreMenu';
import { SegmentedControl, SegmentedControlItem } from '@astryxdesign/core/SegmentedControl';
import { Spinner } from '@astryxdesign/core/Spinner';
import { StatusDot } from '@astryxdesign/core/StatusDot';
import { Heading, Text } from '@astryxdesign/core/Text';
import { Timestamp } from '@astryxdesign/core/Timestamp';
import { useClipboard, useMediaQuery } from '@astryxdesign/core/hooks';
import { ArrowRotateLeft, FaceRobot, ListCheck } from '@gravity-ui/icons';
import { api, errorText, fmtDate, InHeader, newKey, t, useStoredState } from '@ui';
import { Fragment, useEffect, useMemo, useRef, useState } from 'react';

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
const maxMessageLength = 4000;
const markdownComponents = { image: () => null };

function stateLabel(state?: string) {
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
}

function stateColor(state?: string) {
  if (state === 'failed' || state === 'unavailable') return 'error';
  if (state === 'interrupted' || state === 'queued') return 'warning';
  if (state === 'ready' || state === 'completed') return 'success';
  if (state === 'running' || state === 'starting' || state === 'restarting') return 'accent';
  return 'neutral';
}

const sourceLabel = (source?: Entry['source']) => source === 'chat' ? t('对话') : source === 'visitor' ? t('访客巡检') : t('信箱维护');
const isChatMessage = (entry: Entry) => entry.source === 'chat' && (entry.kind === 'message' || entry.kind === 'reply');

export default function HermesPage() {
  const { view, entries, hasOlder, error, loadOlder, loadingOlder } = useConsole();
  const [text, setText] = useState('');
  const [sending, setSending] = useState(false);
  const [sendError, setSendError] = useState('');
  const [restartOpen, setRestartOpen] = useState(false);
  const [restarting, setRestarting] = useState(false);
  const [restartError, setRestartError] = useState('');
  const [dock, setDock] = useStoredState('nw-hermes-activity-dock', true);
  const [activityOpen, setActivityOpen] = useState(false);
  const [activityFilter, setActivityFilter] = useState('all');
  const wide = useMediaQuery('(min-width: 80rem)');
  const narrow = useMediaQuery('(max-width: 40rem)');
  const density = narrow ? 'compact' : 'spacious';
  const draftKey = useRef<{ text: string; id: string } | null>(null);
  const isSending = useRef(false);
  const messages = useMemo(() => entries.filter(isChatMessage), [entries]);
  const runs = useMemo(() => new Map(entries.filter(entry => entry.kind === 'run' && entry.source === 'chat')
    .map(entry => [entry.runId, entry])), [entries]);
  const activity = useMemo(() => activityRows(entries), [entries]);
  const limitReached = Array.from(text.trim()).length > maxMessageLength;

  const send = async (value: string) => {
    const message = value.trim();
    if (!message || Array.from(message).length > maxMessageLength || isSending.current || !view?.enabled) return;
    if (draftKey.current?.text !== message) draftKey.current = { text: message, id: newKey() };
    isSending.current = true;
    setSending(true);
    setSendError('');
    try {
      await api('/v1/hermes/messages', { method: 'POST', body: { text: message }, idempotencyKey: draftKey.current.id });
      setText(current => current.trim() === message ? '' : current);
      draftKey.current = null;
    } catch (cause) {
      setSendError(errorText(cause));
    } finally {
      isSending.current = false;
      setSending(false);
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
      <InHeader className="shrink-0 border-b border-separator bg-[var(--color-background-surface)] px-4 py-1">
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
        <ChatLayout
          density={narrow ? 'compact' : 'balanced'}
          className="min-h-0 min-w-0 flex-1 bg-[var(--color-background-surface)]"
          emptyState={!view && !error ? <Spinner label={t('加载中…')} /> : view?.enabled === false
            ? <EmptyState icon={<RobotMark large />} title={t('未启用')} description={t('使用 --hermes-config 启用 Hermes。')} />
            : <EmptyState icon={<RobotMark large />} title={t('与 Hermes 对话')} description={t('询问维护进度，或交办站内任务。')} />}
          composer={
            <VStack className="mx-auto" width="100%" maxWidth="40rem" gap={1}>
              <Card padding={1.5}>
                <HStack align="end" gap={1}>
                  <ChatComposerInput className="min-w-0 flex-1 self-center" label={t('输入维护消息')}
                    placeholder={t('输入维护消息')} isDisabled={!view?.enabled} value={text}
                    onChange={(value) => { setText(value); setSendError(''); }} onSubmit={(value) => void send(value)}
                    maxRows={6} pasteAsToken={false} hasHistory={false} />
                  <IconButton label={t('发送')} tooltip={t('发送')} icon={<Icon icon="arrowUp" />} size="sm"
                    variant="primary" isLoading={sending} isDisabled={!view?.enabled || !text.trim() || limitReached} onClick={() => void send(text)} />
                </HStack>
              </Card>
              {(limitReached || sendError) && <FieldStatus variant="detached" type={limitReached ? 'warning' : 'error'}
                message={limitReached ? t('最多输入 {0} 个字符', maxMessageLength) : sendError} />}
            </VStack>
          }
        >
          {messages.length > 0 && <ChatMessageList density={density} align="top" scrollToTopAction={hasOlder ? loadOlder : undefined}>
            {hasOlder && <Center><Button label={t('读取更早记录')} size="sm" variant="ghost" isLoading={loadingOlder} onClick={() => void loadOlder()} /></Center>}
            {messages.map((entry, index) => (
              <Fragment key={entry.sequence}>
                {(index === 0 || fmtDate(entry.at) !== fmtDate(messages[index - 1].at)) &&
                  <ChatSystemMessage variant="divider"><Timestamp format="date" value={entry.at} /></ChatSystemMessage>}
                <Message entry={entry} run={runs.get(entry.runId)} showAvatar={!narrow} />
              </Fragment>
            ))}
          </ChatMessageList>}
        </ChatLayout>
        {wide && dock && <VStack as="aside" aria-label={activityLabel}
          className="min-h-0 w-80 shrink-0 border-s border-[var(--color-border)] bg-[var(--color-background-body)] 2xl:w-96">
          <LayoutHeader padding={0} hasDivider>
            <HStack paddingInline={4} paddingBlock={2}><Heading level={4}>{activityLabel}</Heading></HStack>
          </LayoutHeader>
          {activityPanel}
        </VStack>}
      </HStack>

      <Dialog isOpen={!wide && activityOpen} onOpenChange={setActivityOpen} width="36rem" padding={0}>
        <DialogHeader title={activityLabel} className="px-5 py-3" onOpenChange={setActivityOpen} />
        {activityOpen && !wide && activityPanel}
      </Dialog>
      <AlertDialog isOpen={restartOpen} onOpenChange={setRestartOpen}
        title={t('强制重启 Hermes')} description={t('会中断正在执行的轮次，待办和已保存的对话会保留。')}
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
        let incoming = result.entries;
        if (!initialized) {
          let more = result.hasMore;
          // 工具流水密集时继续向前读取，直到找到对话或到达开头。
          while (more && incoming.length && !incoming.some(isChatMessage)) {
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
      }
      if (!abort.signal.aborted) timer = window.setTimeout(() => void poll(), delay);
    };
    void poll();
    return () => {
      abort.abort();
      older.current?.abort();
      window.clearTimeout(timer);
    };
  }, []);

  const loadOlder = async () => {
    if (!entries.length || !hasOlder || older.current) return;
    const abort = new AbortController();
    older.current = abort;
    setLoadingOlder(true);
    try {
      const result = await api<ConsoleView>(`${path}?before=${entries[0].sequence}`, { signal: abort.signal });
      if (abort.signal.aborted) return;
      setEntries(current => appendEntries(result.entries, current));
      setHasOlder(result.hasMore);
    } catch (cause) {
      if (!abort.signal.aborted) setError(errorText(cause));
    } finally {
      older.current = null;
      if (!abort.signal.aborted) setLoadingOlder(false);
    }
  };
  return { view, entries, hasOlder, error, loadOlder, loadingOlder };
}

function appendEntries(first: Entry[], second: Entry[]): Entry[] {
  const entries = new Map(first.map(entry => [entry.sequence, entry]));
  for (const entry of second) entries.set(entry.sequence, entry);
  return Array.from(entries.values()).sort((a, b) => a.sequence - b.sequence);
}

function RobotMark({ large = false }: { large?: boolean }) {
  return <Center className={`${large ? 'size-12 rounded-2xl' : 'size-8 rounded-xl'} shrink-0 bg-[var(--color-accent-muted)]`}>
    <Icon icon={FaceRobot} color="accent" size={large ? 'lg' : 'sm'} />
  </Center>;
}

function Message({ entry, run, showAvatar }: { entry: Entry; run?: Entry; showAvatar: boolean }) {
  const user = entry.kind === 'message';
  const message = entry.text ?? '';
  const state = run?.state ?? entry.state;
  const { copy, isCopied } = useClipboard({ announce: t('已复制') });
  const meta = <ChatMessageMetadata
    timestamp={<Timestamp value={entry.at} format="time" />}
    footer={user
      ? (state && state !== 'completed' && <HStack gap={1} align="center">
        <StatusDot variant={stateColor(state)} label={stateLabel(state)} aria-hidden />
        <Text type="supporting" color="secondary">{stateLabel(state)}</Text>
      </HStack>)
      : <IconButton label={isCopied ? t('已复制') : t('复制回复')} tooltip={t('复制回复')}
        icon={<Icon icon={isCopied ? 'check' : 'copy'} />} size="sm" variant="ghost" onClick={() => void copy(message)} />}
  />;
  return <ChatMessage sender={user ? 'user' : 'assistant'} avatar={!user && showAvatar ? <RobotMark /> : undefined}>
    <ChatMessageBubble name={user ? undefined : 'Hermes'} variant={user ? 'filled' : 'ghost'}
      width={user ? undefined : '100%'} metadata={meta}>
      {user ? <Text className="whitespace-pre-wrap break-words">{message}</Text>
        : <Markdown headingLevelStart={3} components={markdownComponents}>{message}</Markdown>}
    </ChatMessageBubble>
  </ChatMessage>;
}

function activityRows(entries: Entry[]) {
  const rows: Entry[] = [];
  const open = new Map<string, number[]>();
  for (const entry of entries) {
    if (isChatMessage(entry) || entry.kind === 'message') continue;
    if (entry.kind === 'tool' || entry.kind === 'run') {
      const key = JSON.stringify([entry.kind, entry.runId, entry.tool, entry.target]);
      const pending = open.get(key) ?? [];
      if (entry.state === 'running') {
        pending.push(rows.length);
        open.set(key, pending);
      } else if (pending.length) {
        rows[pending.shift()!] = entry;
        continue;
      }
    }
    rows.push(entry);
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
  entries: Entry[]; filter: string; onFilter: (filter: string) => void; hasOlder: boolean; loadOlder: () => Promise<void>; loadingOlder: boolean;
}) {
  const records = filter === 'failed' ? entries.filter(entry => entry.state === 'failed' || entry.state === 'interrupted') : entries;
  return <VStack gap={3} className="min-h-0 flex-1 overflow-auto overscroll-contain px-4 py-4">
    <SegmentedControl label={t('操作记录')} value={filter} onChange={onFilter} layout="fill" size="sm">
      <SegmentedControlItem value="all" label={t('全部')} />
      <SegmentedControlItem value="failed" label={t('异常')} />
    </SegmentedControl>
    {records.length ? <List hasDividers aria-label={t('操作记录')}>
      {records.map(entry => (
        <ListItem key={entry.sequence} align="first-line"
          startContent={<StatusDot variant={stateColor(entry.state)} label={stateLabel(entry.state)} aria-hidden />}
          label={<Text weight="semibold">{entry.kind === 'tool' ? toolLabel(entry.tool) : entry.kind === 'process' ? 'Hermes' : sourceLabel(entry.source)}</Text>}
          description={<VStack gap={0.5}>
            <Text type="supporting" color="secondary">{entry.kind === 'tool' && `${sourceLabel(entry.source)} · `}{entry.kind === 'reply' ? t('已完成') : stateLabel(entry.state)}{entry.statusCode ? ` · ${entry.statusCode}` : ''}</Text>
            {(entry.target || entry.text) && <Text type="supporting" color="secondary" maxLines={2} wordBreak="break-all">{entry.target || entry.text}</Text>}
          </VStack>}
          endContent={<Timestamp value={entry.at} format="time" />}
        />
      ))}
    </List> : <EmptyState title={t('暂无活动')} isCompact />}
    {hasOlder && <Center><Button label={t('读取更早记录')} variant="ghost" size="sm" isLoading={loadingOlder} onClick={() => void loadOlder()} /></Center>}
  </VStack>;
}
