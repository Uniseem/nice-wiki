import { Button, HStack, Text, Token, VStack } from '@ui/kit';
import { ArrowDownRegular as ArrowDown, ArrowUpRegular as ArrowUp, ImageRegular as Picture, AddRegular as Plus, DeleteRegular as TrashBin } from '@fluentui/react-icons';
import { LogoGithub } from '@ui/kit/logos';
import {
  api, assetURL, ColorInput, Details, ErrorBlock, FileButton, findSiteLanguage, FormGrid, FormSaveBar, LoadingBlock, Notice, NumberInput, PageHeader, PageTabs, Panel, RadioInput, SelectInput, SwitchInput,
  TextInput, uploadImage, useAction, useLoad, usePageTab, useUnsavedChanges, type AssetRef, t,
} from '@ui';
import { useState, type ReactNode } from 'react';

type Target = { kind: 'external'; url: string } | { kind: 'document'; documentId: string; blockId: null } | { kind: 'qa' };
type HeaderLink = { text: string; url: string; icon?: 'github' | 'external'; newTab?: boolean };

type HomeMode = "auto" | "landing" | "document";
type HomeLayout = "centered" | "split" | "editorial";

type Config = {
  name: string; logo: AssetRef | null; favicon: AssetRef | null; themeColor: string; defaultShareImage: AssetRef | null;
  publicBaseURL: string; baseLanguage: string; titleTemplate: string; description: string; indexingEnabled: boolean;
  home: { pageMode?: HomeMode; pageLayout?: HomeLayout; headerLinks?: HeaderLink[]; mainTitle: string; subtitle: string; backgroundText: string; background: { kind: string; color?: string }; overlayPercent: number; textColor: string; buttons: { buttonId: string; text: string; style: 'primary' | 'secondary'; target: Target }[]; revision: number };
  footer: { copyright: string; links: { linkId: string; text: string; target: Target }[]; icpNumber: string | null; icpLink: string | null; sourceCodeURL: string };
  banner: { announcementId: string; revisionId: string; bodyHash: string; enabled: boolean; startsAt?: string | null; endsAt?: string | null } | null;
  resourceLimits: unknown; securityPolicy: unknown; revision: number;
};


const newId = () => crypto.randomUUID().replace(/-/g, '');

export default function SitePage() {
  const config = useLoad((signal) => api<{ config: Config }>('/v1/config', { signal }).then((result) => result.config), []);
  const [tab, setTab] = usePageTab('basic', ['basic', 'brand', 'menu', 'home', 'banner', 'footer']);
  if (config.error && !config.data) return <ErrorBlock error={config.error} onRetry={config.reload} />;
  const c = config.data;
  return (
    <VStack gap={6}>
      <PageHeader title={t('站点设置')} />
      {!c ? <LoadingBlock lines={6} /> : (
        <PageTabs label={t('设置分组')} value={tab} onChange={setTab} tabs={[
          { id: 'basic', label: t('基本信息'), content: <BasicTab config={c} onSaved={config.setData} /> },
          { id: 'brand', label: t('品牌'), content: <BrandTab config={c} onSaved={config.setData} /> },
          { id: 'menu', label: t('菜单栏'), content: <MenuTab config={c} onSaved={config.setData} /> },
          { id: 'home', label: t('首页'), content: <VStack gap={6}><CustomHomePanel /><HomeTab config={c} onSaved={config.setData} /></VStack> },
          { id: 'banner', label: t('公告横幅'), content: <BannerTab config={c} onSaved={config.setData} /> },
          { id: 'footer', label: t('页脚'), content: <FooterTab config={c} onSaved={config.setData} /> },
        ]} />
      )}
    </VStack>
  );
}

type TabProps = { config: Config; onSaved: (config: Config) => void };

type CustomHome = { uploaded: boolean; fileName: string; byteSize: number; sha256: string; uploadedAt: string | null; linksDocs: boolean; linksAsk: boolean; fallback: boolean };

// 首页来源：默认首页（「坚守传统」进文档、「拥抱 AI」进问答），或站长上传自己做的 HTML。
// 自定义页面里的按钮由站长自己写，链接到 /docs 和 /ask 即可；公开站在隔离框里显示它，不在本站源下运行。
function CustomHomePanel() {
  const current = useLoad((signal) => api<{ customHome: CustomHome }>('/v1/home/custom', { signal }).then((result) => result.customHome), []);
  const { busy, run } = useAction();
  const [source, setSource] = useState<'default' | 'custom' | null>(null);
  const home = current.data;
  const mode = source ?? (home?.uploaded ? 'custom' : 'default');
  const save = (body: { fileName: string; html?: string; fallback: boolean }, done: string) => run(async () => {
    const result = await api<{ customHome: CustomHome }>('/v1/home/custom', { method: 'PUT', body });
    current.setData(result.customHome);
  }, done);
  const upload = (file: File) => void file.text().then((html) => save({ fileName: file.name, html, fallback: home?.fallback ?? true }, t('自定义首页已发布')));
  if (current.error && !home) return <ErrorBlock error={current.error} onRetry={current.reload} />;
  if (!home) return <LoadingBlock lines={3} />;
  const option = (value: 'default' | 'custom', title: string, description: string) => (
    <button type="button" aria-pressed={mode === value} onClick={() => {
      setSource(value);
      if (value === 'default' && home.uploaded) void save({ fileName: '', html: '', fallback: home.fallback }, t('已改回默认首页'));
    }}
      className={`flex min-w-0 flex-1 flex-col gap-1 rounded-[var(--nw-radius-card)] border p-4 text-start transition-colors ${mode === value ? 'border-2 border-accent bg-accent-soft/40' : 'border-border hover:bg-surface-secondary'}`}>
      <span className="text-sm font-semibold text-foreground">{title}</span>
      <span className="text-xs text-muted">{description}</span>
    </button>
  );
  return (
    <Panel title={t('首页来源')}>
      <HStack gap={3} wrap="wrap">
        {option('default', t('默认首页'), t('两块入口：「坚守传统」进文档，「拥抱 AI」进问答。'))}
        {option('custom', t('自定义 HTML'), t('上传你自己做的页面，按钮跳到哪里由你决定。'))}
      </HStack>
      {mode === 'custom' && <VStack gap={4}>
        {home.uploaded ? (
          <HStack gap={3} align="center" className="rounded-[var(--nw-radius-control)] border border-border bg-surface-secondary px-4 py-3">
            <VStack gap={0.5} className="min-w-0 flex-1">
              <Text weight="semibold">{home.fileName}</Text>
              <Text type="supporting" color="secondary">{`${Math.max(1, Math.round(home.byteSize / 1024))} KB`}{home.uploadedAt ? ` · ${new Date(home.uploadedAt).toLocaleString()}` : ''}</Text>
            </VStack>
            <FileButton accept=".html,.htm,text/html" isPending={busy} onFile={upload}>{t('替换')}</FileButton>
            <Button label={t('预览')} variant="ghost" href="/" target="_blank" rel="noopener" />
            <Button label={t('删除')} variant="ghost" isDisabled={busy} onClick={() => void save({ fileName: '', html: '', fallback: home.fallback }, t('已改回默认首页'))} />
          </HStack>
        ) : (
          <VStack gap={2} align="start">
            <FileButton accept=".html,.htm,text/html" isPending={busy} onFile={upload} variant="primary">{t('上传 HTML 文件')}</FileButton>
            <Text type="supporting" color="secondary">{t('单个 .html 文件，最大 2 MB；图片和样式请用完整网址引用。')}</Text>
          </VStack>
        )}
        <VStack gap={2}>
          <Text weight="semibold">{t('入口按钮检查')}</Text>
          <Text type="supporting" color="secondary">{t('页面里的按钮由你自己写，链接到下面两个地址即可。')}</Text>
          <Details items={[
            [t('传统文档'), <HStack key="docs" gap={2} align="center"><code className="rounded bg-surface-tertiary px-1.5 py-0.5 text-xs">/docs</code>{home.uploaded && <Token label={home.linksDocs ? t('已找到链接') : t('未找到链接')} color={home.linksDocs ? 'green' : 'yellow'} />}</HStack>],
            [t('AI 问答'), <HStack key="ask" gap={2} align="center"><code className="rounded bg-surface-tertiary px-1.5 py-0.5 text-xs">/ask</code>{home.uploaded && <Token label={home.linksAsk ? t('已找到链接') : t('未找到链接')} color={home.linksAsk ? 'green' : 'yellow'} />}</HStack>],
          ]} />
          {home.uploaded && (!home.linksDocs || !home.linksAsk) && <Notice status="warning">{t('页面里缺少指向 /docs 或 /ask 的链接，访客可能进不了对应入口。可以照样发布。')}</Notice>}
        </VStack>
        {home.uploaded && <SwitchInput label={t('文件丢失或打不开时，自动回退到默认首页')} isSelected={home.fallback} isDisabled={busy}
          onChange={() => void save({ fileName: home.fileName, fallback: !home.fallback }, t('已保存'))} />}
      </VStack>}
    </Panel>
  );
}


const basicFields = (config: Config) => ({
  name: config.name, themeColor: config.themeColor, titleTemplate: config.titleTemplate, publicBaseURL: config.publicBaseURL,
  description: config.description, indexingEnabled: config.indexingEnabled,
});

// “自动”显示默认首页（坚守传统 / 拥抱 AI 两块）；只有选“文档”时才直接打开第一篇文档。
const homeModeHint: Record<string, string> = {
  auto: t('显示默认首页：「坚守传统」与「拥抱 AI」两块入口；选了首页版式时用版式。'),
  landing: t('总是先显示下面的首页主视觉。'),
  document: t('访客打开站点直接看到第一篇文档。'),
};

// 后台只能从 --public-url 的地址打开（服务端核对来源），所以当前地址就是部署时填的公开地址。
function sameOrigin(url: string): boolean {
  try { return new URL(url).origin === location.origin; } catch { return false; }
}

function BasicTab({ config, onSaved }: TabProps) {
  const [form, setForm] = useState(() => basicFields(config));
  const { busy, run } = useAction();
  const set = <K extends keyof typeof form>(key: K) => (value: (typeof form)[K]) => setForm((current) => ({ ...current, [key]: value }));
  const brandingChanged = form.name !== config.name || form.themeColor !== config.themeColor;
  const searchChanged = form.titleTemplate !== config.titleTemplate || form.description !== config.description || form.indexingEnabled !== config.indexingEnabled || form.publicBaseURL !== config.publicBaseURL;
  const dirty = brandingChanged || searchChanged;
  useUnsavedChanges(dirty, busy);
  const example = form.titleTemplate ? form.titleTemplate.replace('{title}', t('快速开始')).replace('{site}', form.name || t('站名')) : t('快速开始');

  const save = () => run(async () => {
    let current = config;
    if (brandingChanged) {
      const result = await api<{ config: Config }>('/v1/branding', { method: 'PUT', body: { name: form.name, logo: config.logo, favicon: config.favicon, themeColor: form.themeColor, defaultShareImage: config.defaultShareImage, expectedRevision: config.revision } });
      current = result.config;
      onSaved(current);
      setForm((draft) => ({ ...draft, name: result.config.name, themeColor: result.config.themeColor }));
    }
    if (searchChanged) {
      const result = await api<{ config: Config }>('/v1/config', { method: 'PUT', body: { publicBaseURL: form.publicBaseURL.trim(), titleTemplate: form.titleTemplate, description: form.description, indexingEnabled: form.indexingEnabled, resourceLimits: current.resourceLimits, securityPolicy: current.securityPolicy, expectedRevision: current.revision } });
      current = result.config;
      onSaved(current);
    }
    setForm(basicFields(current));
  }, t('基本信息已保存'));

  return (
    <div className="grid gap-6 xl:grid-cols-3">
      <Panel className="xl:col-span-2" title={t('基本信息')} description={t('显示在公开站页头、浏览器标签和搜索结果里。')}>
        <form onSubmit={(event) => { event.preventDefault(); if (dirty && !busy) void save(); }}>
          <fieldset disabled={busy} className="flex min-w-0 flex-col gap-5">
            <FormGrid>
              <TextInput isRequired label={t('站点名称')} maxLength={120} value={form.name} onChange={set('name')} />
              <ColorInput description={t('公开站的按钮、链接等强调色。')} label={t('主题色')} value={form.themeColor} onChange={set('themeColor')} />
            </FormGrid>
            <TextInput description={t('示例：{0}', example)} label={t('标题模板')} placeholder="{title} | {site}" value={form.titleTemplate} onChange={set('titleTemplate')} />
            <TextInput isRequired label={t('公开地址')} type="url" value={form.publicBaseURL} onChange={set('publicBaseURL')}
              description={t('站点地图、llms.txt、分享卡片和 MCP 里的链接都用这个地址。')} />
            {!sameOrigin(form.publicBaseURL) && (
              <Notice status="warning" title={t('和你现在访问后台的地址不一致')}>
                <VStack gap={2} hAlign="start">
                  <Text color="secondary">{t('现在是用 {0} 打开后台的；换了域名或接上反向代理后，这里也要改成访客实际使用的地址。', location.origin)}</Text>
                  <Button label={t('改成 {0}', location.origin)} size="sm" variant="secondary" onClick={() => set('publicBaseURL')(location.origin)} />
                </VStack>
              </Notice>
            )}
            <TextInput description={t('没有单独摘要的页面用它做搜索摘要。')} label={t('站点描述')} maxLength={300} value={form.description} onChange={set('description')} />
            <SwitchInput description={t('关闭后 robots.txt、sitemap 与各页面都会声明不要索引，也不再提供 llms.txt；访客搜索只能匹配标题。')} isSelected={form.indexingEnabled} label={t('允许搜索引擎收录')} onChange={set('indexingEnabled')} />
            <FormSaveBar busy={busy} dirty={dirty} />
          </fieldset>
        </form>
      </Panel>
      <Panel title={t('站点信息')}>
        <Details items={[
          [t('公开地址'), <a className="break-all text-accent hover:underline" href={config.publicBaseURL} rel="noopener" target="_blank">{config.publicBaseURL}</a>],
          [t('基准语言'), <span><span lang={config.baseLanguage}>{findSiteLanguage(config.baseLanguage)?.native ?? config.baseLanguage}</span> <span className="text-muted">{config.baseLanguage}</span></span>],
        ]} />
      </Panel>
    </div>
  );
}

function BrandTab({ config, onSaved }: TabProps) {
  const { busy, run } = useAction();
  useUnsavedChanges(false, busy);
  const saveAsset = async (field: 'logo' | 'favicon' | 'defaultShareImage', ref: AssetRef | null) => {
    const result = await api<{ config: Config }>('/v1/branding', {
      method: 'PUT',
      body: { name: config.name, logo: config.logo, favicon: config.favicon, themeColor: config.themeColor, defaultShareImage: config.defaultShareImage, expectedRevision: config.revision, [field]: ref },
    });
    onSaved(result.config);
  };
  const update = (field: 'logo' | 'favicon' | 'defaultShareImage', label: string, file: File | null) => run(async () => {
    await saveAsset(field, file ? await uploadImage(file) : null);
  }, file ? t('{0}已更新', label) : t('{0}已清除', label));
  const items: { field: 'logo' | 'favicon' | 'defaultShareImage'; label: string; hint: string; shape: string }[] = [
    { field: 'logo', label: t('站标'), hint: t('显示在公开站页头站名左侧。建议透明背景的方形或横向图片。'), shape: 'h-16 w-32' },
    { field: 'favicon', label: t('浏览器图标'), hint: t('浏览器标签页上的小图标（favicon）。建议 256×256 的方形图片。'), shape: 'size-16' },
    { field: 'defaultShareImage', label: t('默认分享图'), hint: t('分享到社交平台时的预览图（Open Graph）。建议 1200×630。'), shape: 'h-16 w-32' },
  ];
  return (
    <div className="grid gap-6 md:grid-cols-3">
      {items.map((item) => {
        const ref = config[item.field];
        return (
          <Panel key={item.field} title={item.label} description={item.hint}>
            <div className={`flex items-center justify-center overflow-hidden rounded-xl border border-dashed border-border bg-surface-secondary ${item.shape}`}>
              {ref ? <img alt={item.label} className="max-h-full max-w-full object-contain" src={assetURL(ref)} /> : <Picture className="size-6 text-muted" />}
            </div>
            <HStack wrap="wrap" gap={2}>
              <FileButton accept="image/png,image/jpeg,image/webp" isPending={busy} variant="secondary" size="sm" onFile={(file) => void update(item.field, item.label, file)}>{ref ? t('更换') : t('上传')}</FileButton>
              {ref && <Button label={t('清除')} isDisabled={busy} size="sm" variant="ghost" onClick={() => update(item.field, item.label, null)} />}
            </HStack>
          </Panel>
        );
      })}
    </div>
  );
}

function MenuTab({ config, onSaved }: TabProps) {
  const existing = config.home.headerLinks ?? [];
  const [rows, setRows] = useState(() => existing.map((link) => ({ key: newId(), link })));
  const { busy, run } = useAction();
  const dirty = JSON.stringify(existing) !== JSON.stringify(rows.map(({ link }) => link));
  useUnsavedChanges(dirty, busy);
  const edit = (key: string, patch: Partial<HeaderLink>) => setRows((current) => current.map((row) =>
    row.key === key ? { ...row, link: { ...row.link, ...patch } } : row));
  const move = (index: number, direction: number) => setRows((current) => {
    const next = [...current];
    [next[index], next[index + direction]] = [next[index + direction], next[index]];
    return next;
  });
  const save = () => run(async () => {
    const { config: result } = await api<{ config: Config }>('/v1/home', { method: 'PUT', body: {
      home: { ...config.home, headerLinks: rows.map(({ link }) => ({ ...link, text: link.text.trim(), url: link.url.trim() })) },
      expectedRevision: config.revision, expectedHomeRevision: config.home.revision,
    } });
    onSaved(result);
    setRows((result.home.headerLinks ?? []).map((link, index) => ({ key: rows[index].key, link })));
  }, t('菜单栏已保存'));
  const add = () => setRows((current) => [...current, { key: newId(), link: { text: '', url: '' } }]);

  return <Panel title={t('公开站菜单栏')} description={t('链接按列表顺序出现在首页、文档和问答页。')}
    actions={<Button label={t('添加链接')} icon={<Plus />} variant="secondary" isDisabled={busy || rows.length >= 6} onClick={add} />}>
    <form onSubmit={(event) => { event.preventDefault(); if (dirty && !busy) void save(); }}>
      <fieldset disabled={busy} className="flex min-w-0 flex-col gap-5">
        {!rows.length && <Text color="secondary">{t('还没有菜单链接。')}</Text>}
        {rows.map(({ key, link }, index) => (
          <VStack key={key} gap={3} className="border-b border-separator pb-4">
            <FormGrid>
              <TextInput label={t('链接文字')} isRequired maxLength={24} value={link.text} onChange={(text) => edit(key, { text })} />
              <TextInput label={t('链接地址')} placeholder={t('站内路径或完整网址')} isRequired maxLength={2048} value={link.url} onChange={(url) => edit(key, { url })} />
            </FormGrid>
            <HStack align="end" hAlign="between" wrap="wrap" gap={2}>
              <HStack align="end" wrap="wrap" gap={3}>
                <SelectInput label={t('显示方式')} className="min-w-40" value={link.icon ?? 'text'} options={[
                  { value: 'text', label: t('文字') },
                  { value: 'github', label: t('GitHub 图标') },
                  { value: 'external', label: t('文字和外链图标') },
                ]} onChange={(icon) => edit(key, { icon: icon === 'text' ? undefined : icon })} />
                <SwitchInput label={t('在新标签页打开')} isSelected={link.newTab ?? Boolean(link.url && !link.url.startsWith('/'))}
                  onChange={(newTab) => edit(key, { newTab })} />
              </HStack>
              <HStack align="center" gap={1}>
                {link.icon === 'github' && <LogoGithub aria-hidden />}
                <Button label={t('上移')} icon={<ArrowUp />} isIconOnly size="sm" variant="ghost" isDisabled={index === 0} onClick={() => move(index, -1)} />
                <Button label={t('下移')} icon={<ArrowDown />} isIconOnly size="sm" variant="ghost" isDisabled={index >= rows.length - 1} onClick={() => move(index, 1)} />
                <Button label={t('移除')} icon={<TrashBin />} isIconOnly size="sm" variant="ghost" onClick={() => setRows((items) => items.filter((row) => row.key !== key))} />
              </HStack>
            </HStack>
          </VStack>
        ))}
        <FormSaveBar busy={busy} dirty={dirty} />
      </fieldset>
    </form>
  </Panel>;
}

function HomeTab({ config, onSaved }: TabProps) {
  const fromConfig = (config: Config) => ({
    pageMode: config.home.pageMode ?? ('auto' as const), pageLayout: config.home.pageLayout ?? ('theme' as const),
    mainTitle: config.home.mainTitle, subtitle: config.home.subtitle, backgroundText: config.home.backgroundText,
    mode: config.home.background?.kind === 'color' ? 'color' as const : 'theme' as const,
    color: config.home.background?.color ?? '#e6e6e6', overlayPercent: config.home.overlayPercent, textColor: config.home.textColor as 'light' | 'dark',
  });
  const [form, setForm] = useState(() => fromConfig(config));
  const { busy, run } = useAction();
  const dirty = JSON.stringify(form) !== JSON.stringify(fromConfig(config));
  useUnsavedChanges(dirty, busy);
  const themed = form.mode === 'theme';
  const save = () => run(async () => {
    const result = await api<{ config: Config }>('/v1/home', { method: 'PUT', body: {
      home: { ...config.home, pageMode: form.pageMode, pageLayout: form.pageLayout === 'theme' ? undefined : form.pageLayout,
        mainTitle: form.mainTitle, subtitle: form.subtitle, backgroundText: form.backgroundText,
        overlayPercent: form.overlayPercent, textColor: form.textColor,
        background: themed ? { kind: 'theme' } : { kind: 'color', color: form.color } },
      expectedRevision: config.revision, expectedHomeRevision: config.home.revision,
    } });
    onSaved(result.config);
    setForm(fromConfig(result.config));
  }, t('首页已保存'));

  return (
    <form onSubmit={(event) => { event.preventDefault(); if (dirty && !busy) void save(); }}>
      <fieldset disabled={busy} className="grid min-w-0 gap-6 xl:grid-cols-5">
        <VStack gap={6} className="xl:col-span-3">
          <Panel title={t('首页')}>
            <FormGrid>
              <SelectInput<HomeMode> label={t('默认入口')} value={form.pageMode} description={homeModeHint[form.pageMode]} options={[
                { value: 'auto', label: t('自动') },
                { value: 'landing', label: t('显示首页') },
                { value: 'document', label: t('直接阅读文档') },
              ]} onChange={(pageMode) => setForm({ ...form, pageMode })} />
              <SelectInput<HomeLayout | 'theme'> label={t('首页版式')} value={form.pageLayout} isDisabled={form.pageMode === 'document'} options={[
                { value: 'theme', label: t('跟随主题') },
                { value: 'centered', label: t('居中') },
                { value: 'split', label: t('两栏') },
                { value: 'editorial', label: t('杂志式') },
              ]} onChange={(pageLayout) => setForm({ ...form, pageLayout })} />
            </FormGrid>
          </Panel>
          <Panel title={t('首页主视觉')}>
            <TextInput isRequired label={t('主标题')} maxLength={160} value={form.mainTitle} onChange={(mainTitle) => setForm({ ...form, mainTitle })} />
            <TextInput label={t('副标题')} maxLength={1000} value={form.subtitle} onChange={(subtitle) => setForm({ ...form, subtitle })} />
            <TextInput description={t('显示在主标题上方的小标签，可以留空。')} label={t('背景文字')} maxLength={200} value={form.backgroundText} onChange={(backgroundText) => setForm({ ...form, backgroundText })} />
            <RadioInput label={t('背景')} options={[{ value: 'theme', label: t('跟随主题') }, { value: 'color', label: t('纯色') }]} value={form.mode} onChange={(mode) => setForm({ ...form, mode, textColor: mode === 'color' && themed ? 'dark' : form.textColor })} />
            {!themed && <>
              <FormGrid>
                <ColorInput isRequired label={t('背景颜色')} value={form.color} onChange={(color) => setForm({ ...form, color })} />
                <NumberInput description={t('0 为不加遮罩，数值越大背景越暗。')} label={t('遮罩浓度（%）')} maxValue={100} minValue={0} value={form.overlayPercent} onChange={(overlayPercent) => setForm({ ...form, overlayPercent })} />
              </FormGrid>
              <RadioInput label={t('文字颜色')} options={[{ value: 'light', label: t('浅色（深色背景用）') }, { value: 'dark', label: t('深色（浅色背景用）') }]} value={form.textColor} onChange={(textColor) => setForm({ ...form, textColor })} />
            </>}
          </Panel>
          <FormSaveBar busy={busy} dirty={dirty} />
        </VStack>
        <VStack className="xl:col-span-2">
          <Panel title={t('预览')}>
            {form.pageMode === 'document' ? <Text color="secondary">{t('直接阅读文档')}</Text> : (
              <div className={`flex min-h-56 flex-col justify-center gap-3 rounded-2xl border border-border p-6 ${form.pageLayout === 'split' || form.pageLayout === 'editorial' ? 'items-start' : 'items-center'} ${themed ? 'bg-background text-foreground' : ''}`}
                style={!themed ? { background: `color-mix(in srgb, ${form.color}, black ${form.overlayPercent}%)`, color: form.textColor === 'light' ? '#fcfcfc' : '#171717' } : undefined}>
                {form.backgroundText && <span className={`text-xs ${themed ? 'text-muted' : 'opacity-75'}`}>{form.backgroundText}</span>}
                <span className="text-base font-semibold">{form.mainTitle}</span>
                {form.subtitle && <span className={`text-sm ${themed ? 'text-muted' : 'opacity-80'}`}>{form.subtitle}</span>}
                <Button label={t('进入 wiki')} variant="secondary" size="sm" isDisabled />
              </div>
            )}
          </Panel>
        </VStack>
      </fieldset>
    </form>
  );
}

type BannerBody = { text?: string; target?: Target | null };

function BannerTab(props: TabProps) {
  const banner = props.config.banner;
  return banner ? <LoadedBanner key={banner.revisionId} {...props} banner={banner} /> : <BannerForm {...props} body={{}} />;
}

function LoadedBanner(props: TabProps & { banner: NonNullable<Config['banner']> }) {
  const { revisionId, bodyHash } = props.banner;
  const body = useLoad((signal) => api<BannerBody>(`/v1/objects/${revisionId}?version=1&expectedHash=${bodyHash}`, { signal }), [revisionId, bodyHash]);
  if (body.error) return <ErrorBlock error={body.error} onRetry={body.reload} />;
  if (!body.data) return <LoadingBlock lines={3} />;
  return <BannerForm {...props} body={body.data} />;
}

function localDateTime(value?: string | null) {
  if (!value) return '';
  const date = new Date(value);
  return new Date(date.getTime() - date.getTimezoneOffset() * 60000).toISOString().slice(0, 16);
}

function BannerForm({ config, onSaved, body }: TabProps & { body: BannerBody }) {
  const originalText = body.text ?? '';
  const originalURL = body.target?.kind === 'external' ? body.target.url : '';
  const originalEnabled = config.banner?.enabled ?? true;
  const [text, setText] = useState(originalText);
  const [url, setURL] = useState(originalURL);
  const [enabled, setEnabled] = useState(originalEnabled);
  const initialStart = localDateTime(config.banner?.startsAt);
  const initialEnd = localDateTime(config.banner?.endsAt);
  const [start, setStart] = useState(initialStart);
  const [end, setEnd] = useState(initialEnd);
  const { busy, run } = useAction();
  const dirty = text !== originalText || url !== originalURL || enabled !== originalEnabled || start !== initialStart || end !== initialEnd;
  useUnsavedChanges(dirty, busy);
  const invalidRange = Boolean(start && end && end <= start);
  const save = () => run(async () => {
    const result = await api<{ config: Config }>('/v1/banner', {
      method: 'PUT', body: {
        announcementId: config.banner?.announcementId ?? null,
        body: { schemaVersion: 1, text, target: url === originalURL ? body.target ?? null : url ? { kind: 'external', url } : null },
        enabled,
        startsAt: start === initialStart ? config.banner?.startsAt ?? null : start ? new Date(start).toISOString() : null,
        endsAt: end === initialEnd ? config.banner?.endsAt ?? null : end ? new Date(end).toISOString() : null,
        expectedRevision: config.revision,
      },
    });
    onSaved(result.config);
  }, t('公告横幅已保存'));
  const bannerStatus = (() => {
    if (!config.banner) return null;
    if (!config.banner.enabled) return { label: t('已关闭'), color: 'default' as const };
    const now = Date.now();
    if (config.banner.startsAt && Date.parse(config.banner.startsAt) > now) return { label: t('未到开始时间'), color: 'blue' as const };
    if (config.banner.endsAt && Date.parse(config.banner.endsAt) <= now) return { label: t('已结束'), color: 'default' as const };
    return { label: t('展示中'), color: 'green' as const };
  })();
  return (
    <div className="grid gap-6 xl:grid-cols-3">
      <Panel className="xl:col-span-2" title={t('公告横幅')} description={t('显示在公开站每个页面顶部的一条通知，访客可以关闭。')}>
        <form onSubmit={(event) => { event.preventDefault(); if (dirty && !busy && !invalidRange) void save(); }}>
          <fieldset disabled={busy} className="flex min-w-0 flex-col gap-5">
            <TextInput isRequired label={t('横幅文字')} maxLength={2000} placeholder={t('例如：v2.0 已发布，查看更新说明')} value={text} onChange={setText} />
            <TextInput description={t('点击横幅时打开的地址，可以留空。')} label={t('链接')} placeholder="https://…" type="url" value={url} onChange={setURL} />
            <SwitchInput description={t('关闭后保留内容，但不再显示。')} isSelected={enabled} label={t('显示横幅')} onChange={setEnabled} />
            <FormGrid>
              <TextInput label={t('开始显示')} type="datetime-local" value={start} onChange={setStart} />
              <TextInput label={t('结束显示')} type="datetime-local" value={end} onChange={setEnd}
                error={invalidRange ? t('结束时间须晚于开始时间') : null} />
            </FormGrid>
            <FormSaveBar busy={busy} dirty={dirty} canSave={dirty && !invalidRange} />
          </fieldset>
        </form>
      </Panel>
      <Panel title={t('当前状态')}>
        {bannerStatus ? <Token label={bannerStatus.label} color={bannerStatus.color} /> : <Text color="secondary">{t('还没有设置横幅。')}</Text>}
        {text && <div className="rounded-xl bg-accent px-4 py-2 text-center text-sm text-accent-foreground">{text}</div>}
      </Panel>
    </div>
  );
}

function FooterTab({ config, onSaved }: TabProps) {
  const fromConfig = (config: Config) => ({
    copyright: config.footer.copyright, icpNumber: config.footer.icpNumber ?? '', icpLink: config.footer.icpLink ?? '', sourceCodeURL: config.footer.sourceCodeURL,
    links: config.footer.links.filter((link) => link.target.kind === 'external').map((link) => ({ linkId: link.linkId, text: link.text, url: link.target.kind === 'external' ? link.target.url : '' })),
  });
  const [form, setForm] = useState(() => fromConfig(config));
  const { busy, run } = useAction();
  const dirty = JSON.stringify(form) !== JSON.stringify(fromConfig(config));
  const incompleteLinks = form.links.some((link) => !link.text.trim() || !link.url.trim());
  useUnsavedChanges(dirty, busy);
  const save = () => run(async () => {
    const result = await api<{ config: Config }>('/v1/footer', {
      method: 'PUT', body: {
        footer: {
          ...config.footer, copyright: form.copyright, icpNumber: form.icpNumber || null, icpLink: form.icpLink || null, sourceCodeURL: form.sourceCodeURL,
          // 这里只编辑外链；经接口设置的站内文档/问答链接原样保留。
          links: [...config.footer.links.filter((link) => link.target.kind !== 'external'), ...form.links.map((link) => ({ linkId: link.linkId, text: link.text.trim(), target: { kind: 'external' as const, url: link.url.trim() } }))],
        },
        expectedRevision: config.revision,
      },
    });
    onSaved(result.config);
    setForm(fromConfig(result.config));
  }, t('页脚已保存'));
  const kept = config.footer.links.filter((link) => link.target.kind !== 'external').length;
  const setLink = (index: number, patch: Partial<{ text: string; url: string }>) => setForm((current) => ({ ...current, links: current.links.map((link, i) => i === index ? { ...link, ...patch } : link) }));
  return (
    <Panel title={t('页脚')} description={t('显示在公开站每个页面底部。')}>
      <form onSubmit={(event) => { event.preventDefault(); if (dirty && !incompleteLinks && !busy) void save(); }}>
        <fieldset disabled={busy} className="flex min-w-0 max-w-3xl flex-col gap-5">
          <TextInput label={t('版权信息')} placeholder={t('© 2026 示例团队')} value={form.copyright} onChange={(copyright) => setForm({ ...form, copyright })} />
          <FormGrid>
            <TextInput label={t('ICP 备案号')} value={form.icpNumber} onChange={(icpNumber) => setForm({ ...form, icpNumber })} />
            <TextInput description={t('以 https:// 开头。')} label={t('ICP 备案链接')} type="url" value={form.icpLink} onChange={(icpLink) => setForm({ ...form, icpLink })} />
          </FormGrid>
          <TextInput isRequired description={t('页脚“源代码”链接指向的地址。nice-wiki 采用 AGPL-3.0，对外提供服务要让访客取得源代码；改过代码就填你自己的仓库。')} label={t('源码链接')} type="url" value={form.sourceCodeURL} onChange={(sourceCodeURL) => setForm({ ...form, sourceCodeURL })} />
          <Group title={t('自定义链接')} action={form.links.length + kept < 10 ? <Button label={t('添加链接')} size="sm" variant="secondary" onClick={() => setForm({ ...form, links: [...form.links, { linkId: newId(), text: '', url: '' }] })} icon={<Plus />} /> : null}>
            {!form.links.length && <p className="text-sm text-muted">{t('例如“联系我们”“隐私政策”，只支持 https 外链。')}</p>}
            {kept > 0 && <p className="text-sm text-muted">{t('另有 {0} 个站内链接不能在这里编辑，保存时原样保留。', kept)}</p>}
            {form.links.map((link, index) => (
              <div key={link.linkId} className="flex flex-wrap items-start gap-2">
                <TextInput isRequired aria-label={t('链接文字')} className="sm:w-48" placeholder={t('链接文字')} value={link.text} onChange={(text) => setLink(index, { text })}
                  error={!link.text.trim() && link.url.trim() ? t('请填写链接文字') : null} />
                <TextInput isRequired aria-label={t('链接地址')} className="min-w-56 flex-1" placeholder="https://…" type="url" value={link.url} onChange={(url) => setLink(index, { url })}
                  error={link.text.trim() && !link.url.trim() ? t('请填写链接地址') : null} />
                <Button label={t('移除')} variant="ghost" onClick={() => setForm({ ...form, links: form.links.filter((_, i) => i !== index) })} icon={<TrashBin />} isIconOnly />
              </div>
            ))}
          </Group>
          <FormSaveBar busy={busy} dirty={dirty} canSave={dirty && !incompleteLinks} />
        </fieldset>
      </form>
    </Panel>
  );
}

function Group({ title, action, children }: { title: string; action?: ReactNode; children: ReactNode }) {
  return (
    <div className="flex flex-col gap-3">
      <div className="flex items-center justify-between"><span className="text-sm font-medium text-foreground">{title}</span>{action}</div>
      {children}
    </div>
  );
}
