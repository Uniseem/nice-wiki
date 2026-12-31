import {
  Avatar, Body1, Button, Caption1, Card, CardFooter, CardHeader, Input, Subtitle1, Text, Title1, makeStyles, mergeClasses, tokens,
} from '@fluentui/react-components';
import { ArrowRightRegular, BookOpenRegular, ChatRegular, ChevronRightRegular, DocumentRegular, SearchRegular, SendRegular } from '@fluentui/react-icons';
import { useState } from 'react';
import type { Translate } from './islands';

// 默认首页：「坚守传统」与「拥抱 AI」两张 Fluent Card。数据由服务端随页面下发（config.home），
// 服务端同时输出同样内容的链接，供不运行脚本的访客和搜索引擎使用。
export type HomeData = {
  title: string; subtitle: string; wikiUrl?: string; docCountText?: string; askUrl?: string;
  sections: { title: string; text?: string; href: string }[];
  suggestions: { id: string; question: string; source?: string }[];
};

const useStyles = makeStyles({
  main: {
    display: 'flex', flexDirection: 'column', alignItems: 'center', gap: 'clamp(1.75rem, 4vw, 3rem)',
    width: '100%', maxWidth: '71rem', margin: '0 auto', padding: 'clamp(2.25rem, 6vw, 5rem) clamp(1rem, 3vw, 2rem) 3rem',
  },
  intro: { display: 'flex', flexDirection: 'column', gap: tokens.spacingVerticalM, textAlign: 'center', maxWidth: '48rem', overflowWrap: 'anywhere' },
  title: { fontSize: 'clamp(2.25rem, 5vw, 3.75rem)', lineHeight: '1.12', fontWeight: 600, letterSpacing: '-.035em', textWrap: 'balance' },
  subtitle: { fontSize: '1.0625rem', lineHeight: '1.65', color: tokens.colorNeutralForeground3, textWrap: 'pretty' },
  grid: {
    display: 'grid', gridTemplateColumns: 'repeat(2, minmax(0, 1fr))', gap: tokens.spacingHorizontalXXL, width: '100%',
    '@media (max-width: 860px)': { gridTemplateColumns: 'minmax(0, 1fr)', maxWidth: '42rem' },
  },
  single: { gridTemplateColumns: 'minmax(0, 1fr)', maxWidth: '42rem' },
  card: { padding: 'clamp(1.25rem, 3vw, 2rem)', gap: tokens.spacingVerticalXL, minWidth: 0 },
  bookIcon: { backgroundColor: 'var(--nw-book-background)', color: 'var(--nw-book-foreground)' },
  chatIcon: { backgroundColor: 'var(--nw-chat-background)', color: 'var(--nw-chat-foreground)' },
  heading: { fontSize: '1.4375rem', lineHeight: '1.35', letterSpacing: '-.02em' },
  field: { minWidth: 0, flex: 1, minHeight: '46px', backgroundColor: tokens.colorNeutralBackground2 },
  searchField: {
    width: '100%', minHeight: '46px', justifyContent: 'flex-start', fontWeight: tokens.fontWeightRegular,
    color: tokens.colorNeutralForeground3, backgroundColor: tokens.colorNeutralBackground2,
    ':hover': { backgroundColor: tokens.colorNeutralBackground3Hover },
  },
  shortcut: { marginInlineStart: 'auto', paddingInline: tokens.spacingHorizontalXS, borderRadius: tokens.borderRadiusSmall, border: `${tokens.strokeWidthThin} solid ${tokens.colorNeutralStroke2}`, fontSize: tokens.fontSizeBase100 },
  ask: { display: 'flex', gap: tokens.spacingHorizontalS },
  list: { display: 'flex', flexDirection: 'column', margin: 0, padding: 0, listStyleType: 'none' },
  row: {
    display: 'flex', alignItems: 'center', gap: tokens.spacingHorizontalM, padding: tokens.spacingHorizontalM,
    borderRadius: tokens.borderRadiusLarge, color: tokens.colorNeutralForeground3, textDecorationLine: 'none',
    transitionProperty: 'background-color', transitionDuration: tokens.durationFast,
    ':hover': { backgroundColor: tokens.colorSubtleBackgroundHover },
  },
  rowText: { display: 'flex', flexDirection: 'column', flex: 1, minWidth: 0, gap: '3px' },
  ellipsis: { overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' },
  suggestHead: { display: 'flex', justifyContent: 'space-between', color: tokens.colorNeutralForeground3 },
  suggestion: {
    display: 'flex', flexDirection: 'column', gap: '2px', padding: `${tokens.spacingVerticalS} ${tokens.spacingHorizontalM}`, borderRadius: tokens.borderRadiusMedium,
    color: tokens.colorNeutralForeground3, textDecorationLine: 'none', ':hover': { backgroundColor: tokens.colorSubtleBackgroundHover },
  },
  strong: { color: tokens.colorNeutralForeground1, overflowWrap: 'anywhere' },
  footer: { marginTop: 'auto', alignItems: 'center', flexWrap: 'wrap', gap: tokens.spacingHorizontalM },
  note: { color: tokens.colorNeutralForeground3 },
});

export function Home({ data, t, onSearch, onSearchIntent }: { data: HomeData; t: Translate; onSearch: () => void; onSearchIntent: () => void }) {
  const styles = useStyles();
  const [question, setQuestion] = useState('');
  const mac = /Mac|iPhone|iPad/.test(navigator.platform);
  const ask = () => {
    if (!data.askUrl) return;
    location.href = question.trim() ? `${data.askUrl}?q=${encodeURIComponent(question.trim())}` : data.askUrl;
  };
  return (
    <div className={styles.main}>
      <header className={styles.intro}>
        <Title1 as="h1" className={styles.title}>{data.title}</Title1>
        <Body1 className={styles.subtitle}>{data.subtitle || t('选一种你习惯的方式开始。')}</Body1>
      </header>
      {/* 没开 AI 问答时只留文档卡片，居中显示，不摆一张空卡片。 */}
      <div className={mergeClasses(styles.grid, !data.askUrl && styles.single)}>
        <Card className={styles.card} size="large" aria-labelledby="nw-path-docs">
          <CardHeader
            image={<Avatar size={48} icon={<BookOpenRegular />} className={styles.bookIcon} aria-hidden />}
            header={<Subtitle1 as="h2" className={styles.heading} id="nw-path-docs">{t('坚守传统')}</Subtitle1>}
            description={<Caption1 className={styles.note}>{t('按目录读文档，自己找答案')}</Caption1>}
          />
          <Button appearance="subtle" size="large" className={styles.searchField} icon={<SearchRegular />} onClick={onSearch} onFocus={onSearchIntent} onMouseEnter={onSearchIntent}>
            {t('搜索文档标题和正文')}<kbd className={styles.shortcut}>{mac ? '⌘ K' : 'Ctrl K'}</kbd>
          </Button>
          {data.sections.length ? (
            <ul className={styles.list}>
              {data.sections.map((section) => (
                <li key={section.href}>
                  <a className={styles.row} href={section.href}>
                    <DocumentRegular fontSize={20} aria-hidden />
                    <span className={styles.rowText}>
                      <Text weight="semibold" className={styles.strong}>{section.title}</Text>
                      {section.text && section.text !== section.title && <Caption1 className={styles.ellipsis}>{section.text}</Caption1>}
                    </span>
                    <ChevronRightRegular aria-hidden />
                  </a>
                </li>
              ))}
            </ul>
          ) : <Body1 className={styles.note}>{t('还没有已发布文档。')}</Body1>}
          <CardFooter className={styles.footer}>
            <Button as="a" appearance="primary" size="large" icon={<ArrowRightRegular />} iconPosition="after" href={data.wikiUrl} disabled={!data.wikiUrl} data-home-choice="docs">{t('浏览全部文档')}</Button>
            {data.docCountText && <Caption1 className={styles.note}>{data.docCountText}</Caption1>}
          </CardFooter>
        </Card>
        {data.askUrl && (
          <Card className={styles.card} size="large" aria-labelledby="nw-path-ai">
            <CardHeader
              image={<Avatar size={48} icon={<ChatRegular />} className={styles.chatIcon} aria-hidden />}
              header={<Subtitle1 as="h2" className={styles.heading} id="nw-path-ai">{t('拥抱 AI')}</Subtitle1>}
              description={<Caption1 className={styles.note}>{t('直接提问，回答附上文档出处')}</Caption1>}
            />
            <form className={styles.ask} action={data.askUrl} method="get" onSubmit={(event) => { event.preventDefault(); ask(); }}>
              <Input appearance="filled-darker" className={styles.field} size="large" name="q" autoComplete="off" contentBefore={<ChatRegular />} value={question}
                placeholder={t('问点什么，比如：怎么部署？')} aria-label={t('提问')} onChange={(_, value) => setQuestion(value.value)} />
              <Button type="submit" appearance="primary" size="large" icon={<SendRegular />} aria-label={t('提问')} />
            </form>
            {data.suggestions.length > 0 && (
              <>
                <div className={styles.suggestHead}><Text size={200} weight="semibold">{t('大家常问')}</Text><Caption1>{t('每天 03:00 更新')}</Caption1></div>
                <ul className={styles.list}>
                  {data.suggestions.map((item) => (
                    <li key={item.id}>
                      <a className={styles.suggestion} href={`${data.askUrl}?s=${encodeURIComponent(item.id)}`}>
                        <Text weight="semibold" className={styles.strong}>{item.question}</Text>
                        {item.source && <Caption1>{t('来自')} · {item.source}</Caption1>}
                      </a>
                    </li>
                  ))}
                </ul>
              </>
            )}
            <CardFooter className={styles.footer}>
              <Button as="a" appearance="primary" size="large" icon={<ArrowRightRegular />} iconPosition="after" href={data.askUrl} data-home-choice="agent">{t('进入 AI 问答')}</Button>
              <Caption1 className={styles.note}>{t('回答由 AI 生成，请以原文为准')}</Caption1>
            </CardFooter>
          </Card>
        )}
      </div>
    </div>
  );
}
