import { Banner } from '@astryxdesign/core/Banner';
import { Button } from '@astryxdesign/core/Button';
import { Card } from '@astryxdesign/core/Card';
import { HStack, VStack } from '@astryxdesign/core/Layout';
import { StatusDot } from '@astryxdesign/core/StatusDot';
import { Tab, TabList } from '@astryxdesign/core/TabList';
import { Heading, Text } from '@astryxdesign/core/Text';
import { TextArea } from '@astryxdesign/core/TextArea';
import { ArrowRotateLeft, Comments, ListCheck, PaperPlane } from '@gravity-ui/icons';
import { api, confirmAction, ErrorBlock, errorText, fmtTime, LoadingBlock, newKey, notify, t } from '@ui';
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

const tabs = ['chat', 'activity'] as const;
type ConsoleTab = typeof tabs[number];

export default function HermesPage() {
  const [view, setView] = useState<ConsoleView | null>(null);
  const [entries, setEntries] = useState<Entry[]>([]);
  const [hasOlder, setHasOlder] = useState(false);
  const [error, setError] = useState<unknown>(null);
  const [text, setText] = useState('');
  const [tab, setTab] = useState<ConsoleTab>('chat');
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
  }, [entries, tab, view?.enabled]);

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
  const disabled = view?.enabled === false;
  const tabLabels = { chat: t('对话'), activity: t('操作') };
  return (
    <VStack gap={5}>
      <HStack as="header" align="center" hAlign="between" gap={3} wrap="wrap">
        <VStack gap={2}>
          <Heading level={1}>Hermes</Heading>
          {view && <HStack gap={2} align="center">
            <StatusDot label={stateLabel(view.status)} aria-hidden variant={view.status === 'ready' ? 'success' : view.status === 'running' ? 'accent' : 'neutral'} />
            <Text color="secondary" role="status">{stateLabel(view.status)}</Text>
            {view.queued > 0 && <Text color="secondary">{t('排队 {0} 条', view.queued)}</Text>}
          </HStack>}
        </VStack>
        <Button label={t('强制重启 Hermes')} icon={<ArrowRotateLeft />}
          isDisabled={!view?.enabled || view.status === 'restarting'} isLoading={restarting} onClick={() => void restart()} />
      </HStack>
      {disabled && <Banner status="info" title={t('使用 --hermes-config 启用 Hermes。')} />}
      <Card padding={0} className="overflow-hidden">
        <section className="border-b border-separator px-4 sm:px-6">
          <TabList role="tablist" value={tab} onChange={(value) => { follow.current = true; setTab(value as ConsoleTab); }}>
            <Tab id="hermes-chat" panelId="hermes-chat-panel" value="chat" label={tabLabels.chat} icon={<Comments />} />
            <Tab id="hermes-activity" panelId="hermes-activity-panel" value="activity" label={tabLabels.activity} icon={<ListCheck />} />
          </TabList>
        </section>
        {tabs.map((item) => (
          <section key={item} id={`hermes-${item}-panel`} role="tabpanel" aria-labelledby={`hermes-${item}`} hidden={tab !== item}>
            {tab === item && <>
              <section ref={scroller} className="min-h-56 max-h-[48dvh] overflow-y-auto overscroll-contain px-4 py-5 sm:px-6"
                onScroll={(event) => { const node = event.currentTarget; follow.current = node.scrollHeight - node.scrollTop - node.clientHeight < 64; }}>
                {error != null && <ErrorBlock error={error} />}
                {!view && !error && <LoadingBlock lines={4} />}
                {hasOlder && <Button className="mb-3" size="sm" variant="ghost" label={t('读取更早记录')} isLoading={loadingOlder} onClick={() => void loadOlder()} />}
                {view && !visible.length && <Text color="secondary">{t('暂无活动')}</Text>}
                <ol className={item === 'chat' ? 'space-y-3' : 'divide-y divide-separator'}>
                  {visible.map(entry => <ConsoleRow key={entry.sequence} entry={entry} />)}
                </ol>
              </section>
              {item === 'chat' && <form onSubmit={send} className="flex items-end gap-3 border-t border-separator px-4 py-4 sm:px-6">
                <TextArea label={t('输入维护消息')} placeholder={t('输入维护消息')} isLabelHidden rows={2} htmlMaxLength={4000}
                  containerClassName="min-w-0 flex-1" width="100%" value={text} isDisabled={!view?.enabled} onChange={setText} />
                <Button label={t('发送')} icon={<PaperPlane />} type="submit" variant="primary" isLoading={sending} isDisabled={!view?.enabled || !text.trim()} />
              </form>}
            </>}
          </section>
        ))}
      </Card>
    </VStack>
  );
}

function appendEntries(first: Entry[], second: Entry[]): Entry[] {
  const entries = new Map(first.map(entry => [entry.sequence, entry]));
  for (const entry of second) entries.set(entry.sequence, entry);
  return Array.from(entries.values()).sort((a, b) => a.sequence - b.sequence);
}

function ConsoleRow({ entry }: { entry: Entry }) {
  if (entry.kind === 'message' || entry.kind === 'reply') {
    return <li className={entry.kind === 'message' ? 'ms-8 rounded-xl bg-surface-secondary px-4 py-3 sm:ms-auto sm:max-w-4/5' : 'me-8 rounded-xl border border-separator px-4 py-3 sm:me-auto sm:max-w-4/5'}>
      <HStack hAlign="between" gap={2} className="mb-1 text-xs text-muted">
        <Text weight="semibold" size="sm">{entry.kind === 'message' ? t('你') : 'Hermes'}{entry.source !== 'chat' ? ` · ${sourceLabel(entry.source)}` : ''}</Text>
        <time dateTime={entry.at}>{fmtTime(entry.at)}</time>
      </HStack>
      <Text className="whitespace-pre-wrap break-words">{entry.text}</Text>
    </li>;
  }
  return <li className="flex items-start justify-between gap-3 py-3">
    <VStack gap={1} className="min-w-0">
      <Text weight="semibold">{entry.kind === 'tool' ? entry.tool : entry.kind === 'process' ? 'Hermes' : sourceLabel(entry.source)}</Text>
      {entry.target && <Text color="secondary" className="break-all font-mono">{entry.target}</Text>}
    </VStack>
    <VStack gap={1} className="shrink-0 text-end text-xs text-muted">
      <Text size="sm" color="secondary">{stateLabel(entry.state)}{entry.statusCode ? ` · ${entry.statusCode}` : ''}</Text>
      <time dateTime={entry.at}>{fmtTime(entry.at)}</time>
    </VStack>
  </li>;
}
