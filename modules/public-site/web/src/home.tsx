import { Button, Input } from '@fluentui/react-components';
import { ArrowRightRegular, DocumentRegular, SearchRegular, SendRegular } from '@fluentui/react-icons';
import type { Translate } from './islands';

// 首页与 Go 模板共用布局。站长填写的副标题和文档摘要保留在对应的标题与链接上。
export type HomeData = {
  title: string; subtitle: string; wikiUrl?: string; docCountText?: string; askUrl?: string;
  sections: { title: string; text?: string; href: string }[];
  suggestions: { id: string; question: string; source?: string }[];
};

export function Home({ data, t, onSearch, onSearchIntent }: { data: HomeData; t: Translate; onSearch: () => void; onSearchIntent: () => void }) {
  const { askUrl } = data;
  const mac = /Mac|iPhone|iPad/.test(navigator.platform);
  return (
    <div className="nw-home-index">
      <header>
        <h1>{data.title}</h1>
        {data.subtitle && <p>{data.subtitle}</p>}
      </header>
      <section aria-labelledby="nw-path-docs">
        <h2 id="nw-path-docs">{t('坚守传统')}</h2>
        <Button appearance="outline" className="nw-index-search" icon={<SearchRegular />} onClick={onSearch}
          onFocus={onSearchIntent} onMouseEnter={onSearchIntent}>
          {t('搜索文档')}<kbd>{mac ? '⌘ K' : 'Ctrl K'}</kbd>
        </Button>
        {data.sections.length ? (
          <ul>
            {data.sections.map((section) => (
              <li key={section.href}>
                <a href={section.href} title={section.text || undefined}>
                  <DocumentRegular fontSize={18} aria-hidden />{section.title}
                </a>
              </li>
            ))}
          </ul>
        ) : <p>{t('还没有已发布文档。')}</p>}
        {data.wikiUrl && (
          <Button as="a" appearance="transparent" href={data.wikiUrl} data-home-choice="docs" title={data.docCountText}
            icon={<ArrowRightRegular />} iconPosition="after">{t('浏览全部文档')}</Button>
        )}
      </section>
      {askUrl && (
        <section aria-labelledby="nw-path-ai">
          <h2 id="nw-path-ai">{t('拥抱 AI')}</h2>
          <form action={askUrl} method="get" onSubmit={(event) => {
            event.preventDefault();
            const question = new FormData(event.currentTarget).get('q')?.toString().trim();
            location.href = question ? askUrl + '?q=' + encodeURIComponent(question) : askUrl;
          }}>
            <Input name="q" autoComplete="off" placeholder={t('问问这个站点的文档…')} aria-label={t('提问')} />
            <Button type="submit" appearance="primary" icon={<SendRegular />} aria-label={t('提问')} />
          </form>
          {data.suggestions.length > 0 && (
            <ul aria-label={t('大家常问')}>
              {data.suggestions.map((item) => (
                <li key={item.id}>
                  <a href={askUrl + '?s=' + encodeURIComponent(item.id)} title={item.source || undefined}>{item.question}</a>
                </li>
              ))}
            </ul>
          )}
          <Button as="a" appearance="transparent" href={askUrl} data-home-choice="agent"
            icon={<ArrowRightRegular />} iconPosition="after">{t('进入 AI 问答')}</Button>
        </section>
      )}
    </div>
  );
}
