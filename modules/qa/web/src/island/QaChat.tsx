import { Button, Card, ChatComposerInput, type ChatComposerInputHandle, ChatMessage, ChatMessageBubble, HStack, Icon, Text, useStreamingText, VStack } from '@ui/kit';
import { CompoundButton } from '@fluentui/react-components';
import { ArrowSyncRegular as ArrowSync, ChatRegular as Chat, ArrowUpRegular as ArrowUp, CheckmarkRegular as Check, CopyRegular as Copy, DocumentTextRegular as FileText, AddRegular as Plus, SquareRegular as Stop, ThumbDislikeRegular as ThumbsDown, ThumbLikeRegular as ThumbsUp } from '@fluentui/react-icons';
import { cn } from '@ui/dom';
import { useEffect, useLayoutEffect, useRef, useState, type RefObject } from 'react';
import { cancelTurn, followTurn, QaError, recordSuggestionClick, resetConversation, sendFeedback, startTurn, transient, verifyHuman, type Citation, type StreamEvent, type TurnInfo } from './client';
import { Activity, finishSteps, mergeStep, type StepView } from './Activity';
import { Markdown } from './markdown';

// suggestions 是问答服务每天 03:00 按文档生成的推荐问题，回答已缓存：点开时只演示思考过程，不调用模型。
export type QaSuggestion = { suggestionId: string; question: string; sourceTitle: string; sourceHref: string; answer: string; citations: Citation[] };
export type QaWelcome = { name: string; description: string; topics: {title: string; href: string}[]; suggestions?: QaSuggestion[] };

export type Translate = (key: string) => string;

type Message = {
  id: string;
  role: 'user' | 'assistant';
  text: string;
  status: 'streaming' | 'done' | 'error' | 'cancelled';
  citations: Citation[];
  steps?: StepView[];
  turn?: TurnInfo;
  feedback?: 'helpful' | 'unhelpful';
  live?: boolean; // 本次打开后新提问得到的回答：逐字写出
  replacing?: boolean; // 服务端要求整段重发：下一段文字替换现有正文，不先清空
  reconnecting?: boolean;
  error?: string;
};

// 触屏设备（手机、平板）上从不主动聚焦输入框：聚焦会直接弹出软键盘、挡住大半屏，等访客自己点输入框。
// 发送后收起键盘，让出地方看回答。
const touch = matchMedia('(pointer: coarse)').matches;

// 服务暂时不可用（发版重启等）时客户端已经自动重试过一阵，仍不行就给一句友好提示，不显示错误码。
const busy = (t: Translate) => t('服务正在更新，请稍后再试。');

const maxQuestionChars = 500;

function clampQuestion(value: string): string {
  const chars = Array.from(value);
  return chars.length > maxQuestionChars ? chars.slice(0, maxQuestionChars).join('') : value;
}

function friendlyError(t: Translate, code: string, status = 0): string | null {
  if (code === 'DEPENDENCY_UNAVAILABLE') return busy(t);
  if (code === 'CHALLENGE_REQUIRED' || code === 'challenge-failed') return t('人机验证没有完成');
  if (code === 'challenge-unsupported') return t('人机验证无法在此浏览器运行');
  if (code === 'RATE_LIMITED' || status === 429) return t('提问太频繁，请稍后再试。');
  if (code === 'BUDGET_EXCEEDED') return t('提问人数较多，请稍后再试。');
  if (code === 'CONFLICT' || code === 'LOCKED') return t('当前有正在回答的问题，请等它结束或先点停止。');
  if (code === 'DEADLINE_EXCEEDED') return t('回答超时了，请缩短问题或稍后再试。');
  if (code === 'VALIDATION') return t('问题内容不符合要求，请调整后再试。');
  return null;
}

function failure(t: Translate, problem: unknown): string {
  if (transient(problem)) return busy(t);
  if (problem instanceof QaError) {
    const known = friendlyError(t, problem.code, problem.status);
    if (known) return known;
    if (problem.code === 'STREAM') return `${t('回答连接失败（')}${problem.status}${t('），请稍后再试。')}`;
    return `${t('请求失败（')}${problem.code || problem.status}${t('），请稍后再试。')}`;
  }
  return (problem as Error)?.message || busy(t);
}

// 刷新或切换语言时从空白开始，服务端也另起一个会话；同语言文档页内切换时保持当前浮窗对话。
// documentId 是访客所在页面：每次提问都带上，AI 会先读这一页全文再回答。
// 滚动只发生在对话区里，从不滚动页面：提问后把这一轮滚到对话区顶部，回答逐字写出时不自动往下滚，
// 访客可以从头读；最新内容在可视范围外时显示“回到最新”。
export function QaChat({ locale, t, autoFocus, className, documentId, pageTitle, fullPage, welcome, onReferenceNavigate }: { locale: string; t: Translate; autoFocus?: boolean; className?: string; documentId?: string; pageTitle?: string; fullPage?: boolean; welcome?: QaWelcome; onReferenceNavigate?: () => void }) {
  const [messages, setMessages] = useState<Message[]>([]);
  const [question, setQuestion] = useState('');
  const [running, setRunning] = useState<{ turnId?: string; controller: AbortController } | null>(null);
  const activeRun = useRef<typeof running>(null);
  // pinned 是本次打开后最新提问的那一轮：它至少占满对话区可视高度，问题才能滚到顶部、回答在下方展开。
  const [pinned, setPinned] = useState('');
  const [view, setView] = useState(0);
  const [behind, setBehind] = useState(false);
  const scroller = useRef<HTMLDivElement>(null);
  const list = useRef<HTMLOListElement>(null);
  const end = useRef<HTMLDivElement>(null);
  const input = useRef<ChatComposerInputHandle>(null);

  // 最新回答的末尾在可视范围之下时显示“回到最新”。
  const check = () => {
    const box = scroller.current;
    const mark = end.current;
    setBehind(!!box && !!mark && mark.getBoundingClientRect().top > box.getBoundingClientRect().bottom + 1);
  };

  // 打开时停在对话末尾；之后跟踪对话区高度（新一轮的最小高度）和内容变化（逐字输出时更新“回到最新”）。
  useLayoutEffect(() => {
    const box = scroller.current;
    if (!box) return;
    box.scrollTop = messages.length ? box.scrollHeight : 0;
    const observer = new ResizeObserver(() => { setView(box.clientHeight); check(); });
    observer.observe(box);
    if (list.current) observer.observe(list.current);
    return () => observer.disconnect();
  }, [!messages.length]);

  // 提问后把这一轮平滑滚到对话区顶部。
  useLayoutEffect(() => {
    const box = scroller.current;
    const turn = pinned ? box?.querySelector<HTMLElement>(`[data-turn="${pinned}"]`) : null;
    if (!box || !turn) return;
    box.scrollTo({ top: box.scrollTop + turn.getBoundingClientRect().top - box.getBoundingClientRect().top - 16, behavior: 'smooth' });
  }, [pinned]);

  const focus = () => { if (!touch) input.current?.focus(); };
  useEffect(() => { if (autoFocus) focus(); }, [autoFocus]);

  const patch = (id: string, update: (message: Message) => Message) => setMessages((current) => current.map((message) => message.id === id ? update(message) : message));

  function trackRun(value: typeof running) { activeRun.current = value; setRunning(value); }
  function endRun(controller: AbortController) { if (activeRun.current?.controller === controller) trackRun(null); }

  // 模型每一轮的文字都实时流出；带工具调用的一轮结束时，它的过程说明随步骤进入时间线，从正文末尾移走，
  // 正文只留最终回答。服务端收尾时若要求整段重发，等新文字到了再替换，已经写出的部分不会清空重打。
  function receive(id: string, event: StreamEvent, allowChallenge = false): boolean {
    if (event.kind === 'step') patch(id, (message) => {
      const narration = event.step.key === 'answer' && event.step.status === 'done' && !event.step.tool ? event.step.detail?.trim() : undefined;
      const text = narration && message.text.trimEnd().endsWith(narration) ? message.text.trimEnd().slice(0, -narration.length) : message.text;
      return { ...message, text, steps: mergeStep(message.steps ?? [], event.step) };
    });
    else if (event.kind === 'delta') patch(id, (message) => ({ ...message, text: message.replacing ? event.text : message.text + event.text, replacing: false }));
    else if (event.kind === 'reset') patch(id, (message) => ({ ...message, replacing: true }));
    else if (event.kind === 'citation') patch(id, (message) => ({ ...message, citations: [...message.citations, event.citation] }));
    else if (event.kind === 'done') patch(id, (message) => ({ ...message, status: 'done', text: message.replacing ? '' : message.text, replacing: false, steps: finishSteps(message.steps, 'done'), reconnecting: false, turn: event.turn?.turnId ? event.turn : message.turn }));
    else if (event.kind === 'cancelled') patch(id, (message) => ({ ...message, status: 'cancelled', steps: finishSteps(message.steps, 'cancelled'), reconnecting: false }));
    else if (event.kind === 'failed') {
      if (event.code === 'CHALLENGE_REQUIRED' && allowChallenge) return true;
      const error = event.rateLimitMessage || friendlyError(t, event.code) || `${t('这次没有回答成功（')}${event.code || 'error'}${t('），请稍后再试。')}`;
      patch(id, (message) => ({ ...message, status: 'error', steps: finishSteps(message.steps, 'error'), reconnecting: false, error }));
    }
    return false;
  }

  // 断网或服务重启时 followTurn 自己从最后一个序号续读，这里只把“正在重新连接”显示出来。
  const cursor = (id: string) => ({ onConnection: (reconnecting: boolean) => patch(id, (message) => ({ ...message, reconnecting })) });

  // 每次挂载都另起服务端会话；离开（换页、换语言、关掉）时停掉还在写的回答，服务端也不再继续花钱。
  useEffect(() => {
    resetConversation(locale);
    return () => {
      const run = activeRun.current;
      run?.controller.abort();
      if (run?.turnId) void cancelTurn(run.turnId).catch(() => {});
    };
  }, [locale]);

  function latest() {
    const box = scroller.current;
    const mark = end.current;
    if (box && mark) box.scrollTo({ top: box.scrollTop + mark.getBoundingClientRect().top - box.getBoundingClientRect().bottom + 24, behavior: 'smooth' });
  }

  async function ask(suggestion?: string) {
    const text = (suggestion ?? question).trim();
    if (!text || activeRun.current) return;
    const id = crypto.randomUUID();
    const controller = new AbortController();
    setQuestion('');
    if (touch && document.activeElement instanceof HTMLElement) document.activeElement.blur();
    trackRun({ controller });
    setPinned(id);
    setMessages((current) => [...current, { id: `${id}-q`, role: 'user', text, status: 'done', citations: [] }, { id, role: 'assistant', text: '', status: 'streaming', citations: [], live: true }]);
    try {
      // 风控在回答途中要求人机验证（例如判断这个问题可疑）时，先做完验证，再把同一个问题重新问一次；第二次还要求就如实提示。
      for (let attempt = 0; attempt < 2; attempt++) {
        let challenged = false;
        const started = await startTurn(text, locale, documentId);
        if (controller.signal.aborted) {
          await cancelTurn(started.turn.turnId).catch(() => {});
          throw new DOMException('Aborted', 'AbortError');
        }
        trackRun({ controller, turnId: started.turn.turnId });
        patch(id, (message) => ({ ...message, turn: started.turn }));
        await followTurn(started, (event) => {
          if (receive(id, event, attempt === 0)) challenged = true;
        }, controller.signal, cursor(id));
        if (!challenged) break;
        patch(id, (message) => ({ ...message, text: '', steps: [], citations: [] }));
        await verifyHuman();
      }
    } catch (problem) {
      if (!controller.signal.aborted) patch(id, (message) => ({ ...message, status: 'error', error: failure(t, problem), steps: finishSteps(message.steps, 'error'), reconnecting: false }));
      else patch(id, (message) => ({ ...message, status: 'cancelled', steps: finishSteps(message.steps, 'cancelled'), reconnecting: false }));
    } finally {
      endRun(controller);
      focus();
    }
  }

  // 推荐问题：按真实回答的节奏依次点亮“理解问题 → 查阅文档 → 组织回答”，再逐字写出缓存的回答。
  async function replay(item: QaSuggestion) {
    if (activeRun.current) return;
    const id = crypto.randomUUID();
    const controller = new AbortController();
    trackRun({ controller });
    setPinned(id);
    void recordSuggestionClick(item.suggestionId);
    setMessages((current) => [...current, { id: `${id}-q`, role: 'user', text: item.question, status: 'done', citations: [] }, { id, role: 'assistant', text: '', status: 'streaming', citations: [], live: true, steps: [] }]);
    const sources = [...new Set(item.citations.map((citation) => citation.title).filter(Boolean))] as string[];
    const steps: { key: StepView['key']; title: string; items?: string[]; ms: number }[] = [
      { key: 'understand', title: t('理解问题'), ms: 500 },
      { key: 'search', title: t('查阅文档'), items: sources.length ? sources : [item.sourceTitle].filter(Boolean), ms: 900 },
      { key: 'answer', title: t('组织回答'), ms: 600 },
    ];
    const pause = (ms: number) => new Promise<void>((resolve) => window.setTimeout(resolve, matchMedia('(prefers-reduced-motion: reduce)').matches ? 0 : ms));
    try {
      for (const [index, step] of steps.entries()) {
        const stepId = `${id}-${index}`;
        patch(id, (message) => ({ ...message, steps: mergeStep(message.steps ?? [], { id: stepId, key: step.key, status: 'running', title: step.title }) }));
        await pause(step.ms);
        if (controller.signal.aborted) throw new DOMException('Aborted', 'AbortError');
        patch(id, (message) => ({ ...message, steps: mergeStep(message.steps ?? [], { id: stepId, key: step.key, status: 'done', title: step.title, items: step.items, durationMs: step.ms }) }));
      }
      patch(id, (message) => ({ ...message, text: item.answer, citations: item.citations }));
      await pause(Math.min(2400, item.answer.length * 6));
      patch(id, (message) => ({ ...message, status: 'done' }));
    } catch {
      patch(id, (message) => ({ ...message, status: 'cancelled', steps: finishSteps(message.steps, 'cancelled') }));
    } finally {
      endRun(controller);
      focus();
    }
  }

  // 从首页带过来的提问：?q= 直接提问，?s= 打开对应的推荐问题；处理后从地址里去掉，刷新不会重复提问。
  const arrived = useRef(false);
  useEffect(() => {
    if (!fullPage || arrived.current) return;
    arrived.current = true;
    const params = new URLSearchParams(location.search);
    const picked = params.get('s') && welcome?.suggestions?.find((item) => item.suggestionId === params.get('s'));
    const typed = params.get('q')?.trim();
    if (!picked && !typed) return;
    history.replaceState(history.state, '', location.pathname);
    if (picked) void replay(picked);
    else if (typed) void ask(clampQuestion(typed));
  }, []);

  async function stop() {
    if (!running) return;
    running.controller.abort();
    setMessages((current) => current.map((message) => message.status === 'streaming' ? { ...message, status: 'cancelled', steps: finishSteps(message.steps, 'cancelled'), reconnecting: false } : message));
    if (running.turnId) await cancelTurn(running.turnId).catch(() => {});
  }

  function restart() {
    running?.controller.abort();
    if (running?.turnId) void cancelTurn(running.turnId).catch(() => {});
    trackRun(null);
    resetConversation(locale);
    setMessages([]);
    setPinned('');
    focus();
  }

  async function rate(message: Message, value: 'helpful' | 'unhelpful') {
    if (!message.turn || message.feedback) return;
    patch(message.id, (current) => ({ ...current, feedback: value }));
    await sendFeedback(message.turn, value).catch(() => patch(message.id, (current) => ({ ...current, feedback: undefined })));
  }

  const rounds = group(messages);
  const questionChars = Array.from(question).length;
  return (
    <div className={cn('flex min-h-0 min-w-0 flex-1 flex-col', fullPage && 'nw-qa-page', className)} data-empty={!messages.length}>
      <div className="nw-qa-thread relative flex min-h-0 flex-1 flex-col">
        <div ref={scroller} className="nw-qa-scroll min-h-0 flex-1 overflow-y-auto px-4 py-4" onScroll={check}>
          {!messages.length && (
            fullPage ? <div className="nw-qa-empty">
              <span className="nw-qa-empty-avatar" aria-hidden><Chat width={28} height={28} /></span>
              <h1>{t('有什么想问的？')}</h1>
              {welcome?.description ? <p className="nw-qa-intro">{welcome.description}</p> : <p className="nw-qa-intro">{t('回答只依据本站已发布的文档，并附上引用。')}</p>}
              {welcome?.suggestions?.length ? <section className="nw-qa-suggest" aria-labelledby="nw-qa-suggest-title">
                <header><h2 id="nw-qa-suggest-title">{t('大家常问')}</h2><span><ArrowSync width={16} height={16} aria-hidden />{t('每天 03:00 由 AI 根据文档更新')}</span></header>
                <div className="nw-qa-suggest-grid">
                  {welcome.suggestions.slice(0, 6).map((item) => (
                    <CompoundButton key={item.suggestionId} appearance="outline" size="large" secondaryContent={item.sourceTitle ? `${t('来自')} · ${item.sourceTitle}` : undefined}
                      className="nw-qa-suggest-item" onClick={() => { void replay(item); }}>{item.question}</CompoundButton>
                  ))}
                </div>
              </section> : <div className="nw-qa-starters">
                {['这个站点有哪些内容？', '我应该从哪里开始？'].map(text => <button key={text} type="button" onClick={() => { void ask(t(text)); }}>{t(text)}<ArrowUp width={16} height={16} aria-hidden /></button>)}
              </div>}
              {!welcome?.suggestions?.length && !!welcome?.topics.length && <nav className="nw-qa-topics" aria-label={t('文档')}>
                {welcome.topics.map(topic => <a key={topic.href} href={topic.href}><FileText width={18} height={18} aria-hidden /><span>{topic.title}</span></a>)}
              </nav>}
            </div> : <div className="flex h-full items-center justify-center py-10 text-center"><p className="max-w-64 text-[15px] text-muted">{t('问问这个站点的文档…')}</p></div>
          )}
          <ol ref={list} className="nw-qa-content mx-auto flex w-full flex-col gap-8">
            {rounds.map((round, index) => (
              <li key={round.id} className="flex flex-col gap-4" data-turn={round.id} data-live={round.answer?.live || undefined} style={round.id === pinned && view ? { minHeight: view - 32 } : undefined}>
                {round.question && <ChatMessage sender="user">
                  <ChatMessageBubble><Text className="whitespace-pre-wrap break-words">{round.question.text}</Text></ChatMessageBubble>
                </ChatMessage>}
                {round.answer && <ChatMessage sender="assistant">
                  <Answer last={index === rounds.length - 1} message={round.answer} t={t} end={end} sameTabReferences={!fullPage} onReferenceNavigate={onReferenceNavigate} onRate={rate} />
                </ChatMessage>}
              </li>
            ))}
          </ol>
        </div>
        {behind && (
          <Button label={t('回到最新')} className="absolute bottom-3 left-1/2 -translate-x-1/2 shadow-overlay"
            size="sm" icon={<Icon icon="arrowDown" />} onClick={latest} />
        )}
      </div>
      <section className={cn('nw-qa-form p-3', fullPage ? 'sm:px-6 sm:pb-6' : 'border-t border-separator')}>
        <VStack className="mx-auto" width="100%" maxWidth="44rem" gap={1}>
          {((documentId && pageTitle) || questionChars >= 400) && (
            <HStack gap={2} align="center" className="min-w-0 justify-between" paddingInline={2}>
              {documentId && pageTitle ? (
                <HStack gap={1} align="center" className="min-w-0 flex-1">
                  <Icon icon={FileText} size="sm" />
                  <Text type="supporting" color="secondary" maxLines={1}>{pageTitle}</Text>
                </HStack>
              ) : <span />}
              {questionChars >= 400 && (
                <span className={cn('shrink-0 text-xs tabular-nums', questionChars >= maxQuestionChars ? 'font-medium text-danger' : 'text-muted')}>
                  {questionChars} / {maxQuestionChars}
                </span>
              )}
            </HStack>
          )}
          <Card padding={2} className="border border-border focus-within:border-accent">
            <HStack align="end" gap={1}>
              {messages.length > 0 && <Button isIconOnly label={t('新对话')} size="sm" variant="ghost" icon={<Icon icon={Plus} />} onClick={restart} />}
              <ChatComposerInput className="min-w-0 flex-1 self-center" handleRef={input} label={t('问问这个站点的文档…')}
                placeholder={t('问问这个站点的文档…')} value={question} onChange={(value) => setQuestion(clampQuestion(value))}
                onSubmit={(value) => void ask(clampQuestion(value))} maxRows={6} pasteAsToken={false} hasHistory={false} />
              {running ? <Button isIconOnly label={t('停止')} size="sm" icon={<Icon icon={Stop} />} onClick={() => void stop()} />
                : <Button isIconOnly label={t('发送')} size="sm" variant="primary" icon={<Icon icon="arrowUp" />}
                    isDisabled={!question.trim()} onClick={() => void ask()} />}
            </HStack>
          </Card>
          <p className="px-2 pt-0.5 text-center text-xs text-muted">{t('回答由 AI 生成，可能有误，请以文档原文为准。')}</p>
        </VStack>
      </section>
    </div>
  );
}

// 一轮对话：访客的问题（ID 为回答 ID 加 -q）和对应的回答。
function group(messages: Message[]): { id: string; question?: Message; answer?: Message }[] {
  const rounds: { id: string; question?: Message; answer?: Message }[] = [];
  for (const message of messages) {
    const last = rounds[rounds.length - 1];
    if (message.role === 'assistant' && last && !last.answer) last.answer = message;
    else rounds.push(message.role === 'user' ? { id: message.id.replace(/-q$/, ''), question: message } : { id: message.id, answer: message });
  }
  return rounds;
}

// 一条回答：思考过程、正文（流式时逐字写出）、引用和反馈；最后一条回答末尾放一个标记，用来判断最新内容是否可见。
function Answer({ message, last, end, t, sameTabReferences, onReferenceNavigate, onRate }: { message: Message; last: boolean; end: RefObject<HTMLDivElement | null>; t: Translate; sameTabReferences?: boolean; onReferenceNavigate?: () => void; onRate: (message: Message, value: 'helpful' | 'unhelpful') => void }) {
  const [copied, setCopied] = useState(false);
  const copyAnswer = () => {
    void navigator.clipboard?.writeText(message.text).then(() => {
      setCopied(true);
      window.setTimeout(() => setCopied(false), 1800);
    }).catch(() => {});
  };
  return (
    <div className="nw-qa-answer flex min-w-0 flex-col gap-3">
      {/* 过程标题行从提问那一刻起就在原位：先是“思考中…”，再换成当前动作，不在占位和过程之间来回切换。 */}
      {(message.status === 'streaming' || !!message.steps?.length) && <Activity answerText={message.text} reconnecting={message.reconnecting} status={message.status} steps={message.steps ?? []} t={t} />}
      {/* 回答直接呈现为正文，出错时才使用提示底色。 */}
      <div className={cn('text-base', message.status === 'error' && !message.error ? 'rounded-xl bg-danger-soft px-3.5 py-2.5 text-danger' : 'text-foreground', message.status === 'streaming' && !message.text && 'hidden')}>
        {message.status === 'error' && !message.error ? message.text : <Typed message={message} t={t} sameTabReferences={sameTabReferences} onReferenceNavigate={onReferenceNavigate} />}
      </div>
      {message.error && <p role="alert" className="rounded-2xl bg-danger-soft px-3.5 py-2.5 text-sm text-danger">{message.error}</p>}
      {message.status === 'cancelled' && <p className="px-1 text-xs text-muted">{t('已停止')}</p>}
      {message.status === 'done' && (message.turn || message.text) && (
        <div className="flex items-center gap-1 ps-1 text-xs text-muted">
          {message.text && (
            <Button isIconOnly label={copied ? t('已复制') : t('复制回答')} size="sm" variant="ghost" icon={<Icon icon={copied ? Check : Copy} />} onClick={copyAnswer} />
          )}
          {message.turn && (message.feedback ? <span className="ms-1">{t('感谢反馈')}</span> : (
            <>
              <Button isIconOnly label={t('有帮助')} size="sm" variant="ghost" icon={<Icon icon={ThumbsUp} />} onClick={() => onRate(message, 'helpful')} />
              <Button isIconOnly label={t('没帮助')} size="sm" variant="ghost" icon={<Icon icon={ThumbsDown} />} onClick={() => onRate(message, 'unhelpful')} />
            </>
          ))}
        </div>
      )}
      {last && <div ref={end} />}
    </div>
  );
}

// 打字效果：流式收到的文字先进缓冲，每 32 毫秒放出一段，积压越多放得越快（大约落后 0.3 秒，最快每秒约 500 字），
// 命中缓存时整段答案一次到达，也照样逐字写出；之前的对话记录直接整段显示。
function Typed({ message, t, sameTabReferences, onReferenceNavigate }: { message: Message; t: Translate; sameTabReferences?: boolean; onReferenceNavigate?: () => void }) {
  const typing = message.status === 'streaming';
  const displayedText = useStreamingText(message.text, typing, { speed: 'fast' });
  return (
    <div className={cn(typing && 'nw-typing')}>
      <Markdown citations={message.citations} copyCodeLabel={t('复制代码')} copiedLabel={t('已复制')} referenceLabel={t('参考文献')} sameTabReferences={sameTabReferences} onReferenceNavigate={onReferenceNavigate} text={displayedText} />
    </div>
  );
}
