import { HStack, VStack } from '@astryxdesign/core/Layout';
import { Button } from '@astryxdesign/core/Button';
import { Text } from '@astryxdesign/core/Text';
import { Token } from '@astryxdesign/core/Token';
import { AssetPicker } from '@modules/media/web/src/LibraryBrowser';
import { Picture, Plus, TrashBin } from '@gravity-ui/icons';
import { Form } from '@heroui/react';
import {
  api, assetURL, ColorInput, Details, ErrorBlock, FileButton, findSiteLanguage, FormGrid, FormSaveBar, LoadingBlock, NumberInput, PageHeader, PageTabs, Panel, RadioInput, SelectInput, SwitchInput,
  TextInput, uploadImage, useAction, useLoad, usePageTab, useUnsavedChanges, type AssetRef, t,
} from '@ui';
import { useState, type ReactNode } from 'react';

type Target = { kind: 'external'; url: string } | { kind: 'document'; documentId: string; blockId: null } | { kind: 'qa' };
type Config = {
  name: string; logo: AssetRef | null; favicon: AssetRef | null; themeColor: string; defaultShareImage: AssetRef | null;
  publicBaseURL: string; baseLanguage: string; titleTemplate: string; description: string; indexingEnabled: boolean;
  home: { headerLinks?: { text: string; url: string }[]; mainTitle: string; subtitle: string; backgroundText: string; background: { kind: string; color?: string }; overlayPercent: number; textColor: string; buttons: { buttonId: string; text: string; style: 'primary' | 'secondary'; target: Target }[]; revision: number };
  footer: { copyright: string; links: { linkId: string; text: string; target: Target }[]; icpNumber: string | null; icpLink: string | null; sourceCodeURL: string };
  banner: { announcementId: string; revisionId: string; bodyHash: string; enabled: boolean } | null;
  resourceLimits: unknown; securityPolicy: unknown; revision: number;
};


const newId = () => crypto.randomUUID().replace(/-/g, '');

export default function SitePage() {
  const config = useLoad((signal) => api<{ config: Config }>('/v1/config', { signal }).then((result) => result.config), []);
  const [tab, setTab] = usePageTab('basic', ['basic', 'brand', 'home', 'banner', 'footer']);
  if (config.error && !config.data) return <ErrorBlock error={config.error} onRetry={config.reload} />;
  const c = config.data;
  return (
    <VStack gap={6}>
      <PageHeader title={t('站点设置')} />
      {!c ? <LoadingBlock lines={6} /> : (
        <PageTabs label={t('设置分组')} value={tab} onChange={setTab} tabs={[
          { id: 'basic', label: t('基本信息'), content: <BasicTab config={c} onSaved={config.setData} /> },
          { id: 'brand', label: t('品牌'), content: <BrandTab config={c} onSaved={config.setData} /> },
          { id: 'home', label: t('首页'), content: <HomeTab config={c} onSaved={config.setData} /> },
          { id: 'banner', label: t('公告横幅'), content: <BannerTab config={c} onSaved={config.setData} /> },
          { id: 'footer', label: t('页脚'), content: <FooterTab config={c} onSaved={config.setData} /> },
        ]} />
      )}
    </VStack>
  );
}

type TabProps = { config: Config; onSaved: (config: Config) => void };

const basicFields = (config: Config) => ({
  name: config.name, themeColor: config.themeColor, titleTemplate: config.titleTemplate,
  description: config.description, indexingEnabled: config.indexingEnabled,
});

function BasicTab({ config, onSaved }: TabProps) {
  const [form, setForm] = useState(() => basicFields(config));
  const { busy, run } = useAction();
  const set = <K extends keyof typeof form>(key: K) => (value: (typeof form)[K]) => setForm((current) => ({ ...current, [key]: value }));
  const brandingChanged = form.name !== config.name || form.themeColor !== config.themeColor;
  const searchChanged = form.titleTemplate !== config.titleTemplate || form.description !== config.description || form.indexingEnabled !== config.indexingEnabled;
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
      const result = await api<{ config: Config }>('/v1/config', { method: 'PUT', body: { publicBaseURL: current.publicBaseURL, titleTemplate: form.titleTemplate, description: form.description, indexingEnabled: form.indexingEnabled, resourceLimits: current.resourceLimits, securityPolicy: current.securityPolicy, expectedRevision: current.revision } });
      current = result.config;
      onSaved(current);
    }
    setForm(basicFields(current));
  }, t('基本信息已保存'));

  return (
    <div className="grid gap-6 xl:grid-cols-3">
      <Panel className="xl:col-span-2" title={t('基本信息')} description={t('显示在公开站页头、浏览器标签和搜索结果里。')}>
        <Form onSubmit={(event) => { event.preventDefault(); if (dirty && !busy) void save(); }}>
          <fieldset disabled={busy} className="flex min-w-0 flex-col gap-5">
            <FormGrid>
              <TextInput isRequired label={t('站点名称')} maxLength={120} value={form.name} onChange={set('name')} />
              <ColorInput description={t('公开站的按钮、链接等强调色。')} label={t('主题色')} value={form.themeColor} onChange={set('themeColor')} />
            </FormGrid>
            <TextInput description={t('示例：{0}', example)} label={t('标题模板')} placeholder="{title} | {site}" value={form.titleTemplate} onChange={set('titleTemplate')} />
            <TextInput description={t('没有单独摘要的页面用它做搜索摘要。')} label={t('站点描述')} maxLength={300} value={form.description} onChange={set('description')} />
            <SwitchInput description={t('关闭后 robots.txt、sitemap 与各页面都会声明不要索引。')} isSelected={form.indexingEnabled} label={t('允许搜索引擎收录')} onChange={set('indexingEnabled')} />
            <FormSaveBar busy={busy} dirty={dirty} />
          </fieldset>
        </Form>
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
  const [picker, setPicker] = useState<'logo' | 'favicon' | 'defaultShareImage' | null>(null);
  const { busy, run } = useAction();
  useUnsavedChanges(false, busy);
  const saveAsset = async (field: 'logo' | 'favicon' | 'defaultShareImage', ref: AssetRef | null) => {
    const result = await api<{ config: Config }>('/v1/branding', {
      method: 'PUT',
      body: { name: config.name, logo: config.logo, favicon: config.favicon, themeColor: config.themeColor, defaultShareImage: config.defaultShareImage, expectedRevision: config.revision, [field]: ref },
    });
    onSaved(result.config);
  };
  const select = (field: 'logo' | 'favicon' | 'defaultShareImage', ref: AssetRef) => run(async () => {
    await saveAsset(field, ref);
    setPicker(null);
  }, t('已更新'));
  const update = (field: 'logo' | 'favicon' | 'defaultShareImage', label: string, file: File | null) => run(async () => {
    await saveAsset(field, file ? await uploadImage(file) : null);
  }, file ? t('{0}已更新', label) : t('{0}已清除', label));
  const items: { field: 'logo' | 'favicon' | 'defaultShareImage'; label: string; hint: string; shape: string }[] = [
    { field: 'logo', label: t('站标'), hint: t('显示在公开站页头站名左侧。建议透明背景的方形或横向图片。'), shape: 'h-16 w-32' },
    { field: 'favicon', label: t('浏览器图标'), hint: t('浏览器标签页上的小图标（favicon）。建议 256×256 的方形图片。'), shape: 'size-16' },
    { field: 'defaultShareImage', label: t('默认分享图'), hint: t('分享到社交平台时的预览图（Open Graph）。建议 1200×630。'), shape: 'h-16 w-32' },
  ];
  return (
    <>
    {picker && <AssetPicker onClose={() => { if (!busy) setPicker(null); }} onSelect={(ref) => { if (!busy) void select(picker, ref); }} />}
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
              <Button label={t('从图片库选择')} isDisabled={busy} size="sm" variant="ghost" onClick={() => setPicker(item.field)} />
              {ref && <Button label={t('清除')} isDisabled={busy} size="sm" variant="ghost" onClick={() => update(item.field, item.label, null)} />}
            </HStack>
          </Panel>
        );
      })}
    </div>
    </>
  );
}

function HomeTab({ config, onSaved }: TabProps) {
  const fromConfig = (config: Config) => ({
    mainTitle: config.home.mainTitle, subtitle: config.home.subtitle, backgroundText: config.home.backgroundText,
    mode: config.home.background?.kind === 'color' ? 'color' as const : 'theme' as const,
    color: config.home.background?.color ?? '#e6e6e6', overlayPercent: config.home.overlayPercent, textColor: config.home.textColor as 'light' | 'dark',
    headerLinks: config.home.headerLinks ?? [],
  });
  const [form, setForm] = useState(() => fromConfig(config));
  const { busy, run } = useAction();
  const dirty = JSON.stringify(form) !== JSON.stringify(fromConfig(config));
  useUnsavedChanges(dirty, busy);
  const themed = form.mode === 'theme';
  const save = () => run(async () => {
    const result = await api<{ config: Config }>('/v1/home', { method: 'PUT', body: {
      home: { ...config.home, mainTitle: form.mainTitle, subtitle: form.subtitle, backgroundText: form.backgroundText,
        overlayPercent: form.overlayPercent, textColor: form.textColor,
        background: themed ? { kind: 'theme' } : { kind: 'color', color: form.color },
        headerLinks: form.headerLinks },
      expectedRevision: config.revision, expectedHomeRevision: config.home.revision,
    } });
    onSaved(result.config);
    setForm(fromConfig(result.config));
  }, t('首页已保存'));
  const setLink = (index: number, patch: Partial<{ text: string; url: string }>) => setForm((current) => ({ ...current, headerLinks: current.headerLinks.map((link, position) => position === index ? { ...link, ...patch } : link) }));

  return (
    <Form onSubmit={(event) => { event.preventDefault(); if (dirty && !busy) void save(); }}>
      <fieldset disabled={busy} className="grid min-w-0 gap-6 xl:grid-cols-5">
        <div className="flex flex-col gap-6 xl:col-span-3">
          <Panel title={t('首页主视觉')} description={t('首页固定一屏，问答在框内滚动，入口指向第一篇已发布文档。')}>
            <TextInput isRequired label={t('主标题')} maxLength={160} value={form.mainTitle} onChange={(mainTitle) => setForm({ ...form, mainTitle })} />
            <TextInput label={t('副标题')} maxLength={1000} value={form.subtitle} onChange={(subtitle) => setForm({ ...form, subtitle })} />
            <TextInput description={t('显示在主标题上方的小标签，可以留空。')} label={t('背景文字')} maxLength={200} value={form.backgroundText} onChange={(backgroundText) => setForm({ ...form, backgroundText })} />
            <RadioInput description={themed ? t('自绘 SVG 山雾背景，随浅色和深色模式切换。') : undefined} label={t('背景')} options={[{ value: 'theme', label: t('跟随主题') }, { value: 'color', label: t('纯色') }]} value={form.mode} onChange={(mode) => setForm({ ...form, mode, textColor: mode === 'color' && themed ? 'dark' : form.textColor })} />
            {!themed && <>
              <FormGrid>
                <ColorInput isRequired label={t('背景颜色')} value={form.color} onChange={(color) => setForm({ ...form, color })} />
                <NumberInput description={t('0 为不加遮罩，数值越大背景越暗。')} label={t('遮罩浓度（%）')} maxValue={100} minValue={0} value={form.overlayPercent} onChange={(overlayPercent) => setForm({ ...form, overlayPercent })} />
              </FormGrid>
              <RadioInput label={t('文字颜色')} options={[{ value: 'light', label: t('浅色（深色背景用）') }, { value: 'dark', label: t('深色（浅色背景用）') }]} value={form.textColor} onChange={(textColor) => setForm({ ...form, textColor })} />
            </>}
          </Panel>
          <Panel title={t('主页右上角链接')} description={t('按添加顺序显示，外链在新标签页打开，最多 6 个。')} actions={<Button label={t('添加链接')} isDisabled={form.headerLinks.length >= 6} size="sm" variant="secondary" onClick={() => setForm({ ...form, headerLinks: [...form.headerLinks, { text: '', url: '' }] })} icon={<Plus />} />}>
            {form.headerLinks.map((link, index) => <div key={index} className="flex items-end gap-3">
              <div className="min-w-0 flex-1"><TextInput isRequired label={t('文字')} maxLength={24} value={link.text} onChange={(text) => setLink(index, { text })} /></div>
              <div className="min-w-0 flex-[2]"><TextInput isRequired label={t('链接地址')} maxLength={2048} placeholder="https://example.com" type="url" value={link.url} onChange={(url) => setLink(index, { url })} /></div>
              <Button label={t('移除')} size="sm" variant="ghost" onClick={() => setForm({ ...form, headerLinks: form.headerLinks.filter((_, position) => position !== index) })} icon={<TrashBin />} isIconOnly />
            </div>)}
          </Panel>
          <FormSaveBar busy={busy} dirty={dirty} />
        </div>
        <div className="xl:col-span-2">
          <Panel title={t('预览')}>
            <div className="flex min-h-80 flex-col items-center justify-center rounded-2xl bg-background px-5 py-10 text-center">
              <div className="mb-8 flex w-full justify-end gap-4 text-xs text-muted">{form.headerLinks.map((link, index) => <span key={index}>{link.text}</span>)}</div>
              <p className="text-xs text-muted">{form.backgroundText}</p>
              <p className="mt-3 font-semibold text-foreground" style={{ fontSize: '1.75rem' }}>{form.mainTitle}</p>
              <p className="mt-2 text-sm text-muted">{form.subtitle}</p>
              <div className="my-6 w-full rounded-2xl border border-border bg-field px-4 py-6 text-start text-sm text-muted">{t('AI 问答')}</div>
              <span className="rounded-xl bg-accent px-5 py-2.5 text-sm text-accent-foreground">{t('进入 wiki')}</span>
            </div>
          </Panel>
        </div>
      </fieldset>
    </Form>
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

function BannerForm({ config, onSaved, body }: TabProps & { body: BannerBody }) {
  const originalText = body.text ?? '';
  const originalURL = body.target?.kind === 'external' ? body.target.url : '';
  const originalEnabled = config.banner?.enabled ?? true;
  const [text, setText] = useState(originalText);
  const [url, setURL] = useState(originalURL);
  const [enabled, setEnabled] = useState(originalEnabled);
  const { busy, run } = useAction();
  const dirty = text !== originalText || url !== originalURL || enabled !== originalEnabled;
  useUnsavedChanges(dirty, busy);
  const save = () => run(async () => {
    const result = await api<{ config: Config }>('/v1/banner', {
      method: 'PUT', body: {
        announcementId: config.banner?.announcementId ?? null,
        body: { schemaVersion: 1, text, target: url === originalURL ? body.target ?? null : url ? { kind: 'external', url } : null },
        enabled, startsAt: null, endsAt: null, expectedRevision: config.revision,
      },
    });
    onSaved(result.config);
  }, t('公告横幅已保存'));
  return (
    <div className="grid gap-6 xl:grid-cols-3">
      <Panel className="xl:col-span-2" title={t('公告横幅')} description={t('显示在公开站每个页面顶部的一条通知，访客可以关闭。')}>
        <Form onSubmit={(event) => { event.preventDefault(); if (dirty && !busy) void save(); }}>
          <fieldset disabled={busy} className="flex min-w-0 flex-col gap-5">
            <TextInput isRequired label={t('横幅文字')} maxLength={2000} placeholder={t('例如：v2.0 已发布，查看更新说明')} value={text} onChange={setText} />
            <TextInput description={t('点击横幅时打开的地址，可以留空。')} label={t('链接')} placeholder="https://…" type="url" value={url} onChange={setURL} />
            <SwitchInput description={t('关闭后保留内容，但不再显示。')} isSelected={enabled} label={t('显示横幅')} onChange={setEnabled} />
            <FormSaveBar busy={busy} dirty={dirty} />
          </fieldset>
        </Form>
      </Panel>
      <Panel title={t('当前状态')}>
        {config.banner ? <Token label={config.banner.enabled ? t('展示中') : t('已关闭')} color={config.banner.enabled ? "green" : "default"} /> : <Text color="secondary">{t('还没有设置横幅。')}</Text>}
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
  useUnsavedChanges(dirty, busy);
  const save = () => run(async () => {
    const result = await api<{ config: Config }>('/v1/footer', {
      method: 'PUT', body: {
        footer: {
          ...config.footer, copyright: form.copyright, icpNumber: form.icpNumber || null, icpLink: form.icpLink || null, sourceCodeURL: form.sourceCodeURL,
          // 这里只编辑外链；经接口设置的站内文档/问答链接原样保留。
          links: [...config.footer.links.filter((link) => link.target.kind !== 'external'), ...form.links.filter((link) => link.text && link.url).map((link) => ({ linkId: link.linkId, text: link.text, target: { kind: 'external' as const, url: link.url } }))],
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
      <Form onSubmit={(event) => { event.preventDefault(); if (dirty && !busy) void save(); }}>
        <fieldset disabled={busy} className="flex min-w-0 max-w-3xl flex-col gap-5">
          <TextInput label={t('版权信息')} placeholder={t('© 2026 示例团队')} value={form.copyright} onChange={(copyright) => setForm({ ...form, copyright })} />
          <FormGrid>
            <TextInput label={t('ICP 备案号')} value={form.icpNumber} onChange={(icpNumber) => setForm({ ...form, icpNumber })} />
            <TextInput description={t('以 https:// 开头。')} label={t('ICP 备案链接')} type="url" value={form.icpLink} onChange={(icpLink) => setForm({ ...form, icpLink })} />
          </FormGrid>
          <TextInput isRequired description={t('页脚“源代码”链接指向的地址。')} label={t('源码链接')} type="url" value={form.sourceCodeURL} onChange={(sourceCodeURL) => setForm({ ...form, sourceCodeURL })} />
          <Group title={t('自定义链接')} action={form.links.length + kept < 10 ? <Button label={t('添加链接')} size="sm" variant="secondary" onClick={() => setForm({ ...form, links: [...form.links, { linkId: newId(), text: '', url: '' }] })} icon={<Plus />} /> : null}>
            {!form.links.length && <p className="text-sm text-muted">{t('例如“联系我们”“隐私政策”，只支持 https 外链。')}</p>}
            {kept > 0 && <p className="text-sm text-muted">{t('另有 {0} 个站内链接不能在这里编辑，保存时原样保留。', kept)}</p>}
            {form.links.map((link, index) => (
              <div key={link.linkId} className="flex flex-wrap items-start gap-2">
                <TextInput aria-label={t('链接文字')} className="sm:w-48" placeholder={t('链接文字')} value={link.text} onChange={(text) => setLink(index, { text })} />
                <TextInput aria-label={t('链接地址')} className="min-w-56 flex-1" placeholder="https://…" type="url" value={link.url} onChange={(url) => setLink(index, { url })} />
                <Button label={t('移除')} variant="ghost" onClick={() => setForm({ ...form, links: form.links.filter((_, i) => i !== index) })} icon={<TrashBin />} isIconOnly />
              </div>
            ))}
          </Group>
          <FormSaveBar busy={busy} dirty={dirty} />
        </fieldset>
      </Form>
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
