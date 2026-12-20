import { Button, Card, Grid, Heading, HStack, Icon, MoreMenu, Text, Token, VStack } from '@ui/kit';
import { ArrowDownloadRegular as ArrowDownToLine, ArrowUploadRegular as ArrowUpFromLine, ShoppingBagRegular as ShoppingBag, DeleteRegular as TrashBin } from '@fluentui/react-icons';
import {
  api, confirmAction, EmptyBlock, ErrorBlock, FileButton, fmtBytes, LoadingBlock, Notice, notify, PageHeader, PageTabs, Panel, SelectInput, t, TextInput, useAction, useLoad, usePageTab, useUnsavedChanges,
} from '@ui';
import { useEffect, useState, type ReactNode } from 'react';
import { downloadFile, localized, ThemeSwatch, zipBody, type Manifest } from './themes';

// 站点外观（docs/theme-standard.md）：选用内置或本站装的外观、上传外观包，以及从外观市场安装。
// 市场由本站服务端代取，浏览器不直接访问市场。

type Scheme = 'system' | 'light' | 'dark';
type ThemeEntry = { digest: string; builtin: boolean; byteSize: number; installedAt?: string; manifest: Manifest };
type Appearance = { themeDigest: string; colorScheme: Scheme };
type Loaded = { appearance: Appearance; themes: ThemeEntry[] };
type MarketTheme = { themeId: string; version: string; digest: string; manifest: Manifest; byteSize: number; publisher: string; publishedAt: string };
type Market = { marketUrl: string; themes: MarketTheme[]; problem?: string };

export default function AppearancePage() {
  const loaded = useLoad((signal) => api<Loaded>('/v1/appearance', { signal }), []);
  const [tab, setTab] = usePageTab('installed', ['installed', 'market']);
  return (
    <VStack gap={6}>
      <PageHeader title={t('外观')} />
      <PageTabs label={t('外观')} value={tab} onChange={setTab} tabs={[
        { id: 'installed', label: t('本站外观'), content: loaded.error && !loaded.data ? <ErrorBlock error={loaded.error} onRetry={loaded.reload} /> : !loaded.data ? <LoadingBlock lines={6} /> : <InstalledTab data={loaded.data} reload={loaded.reload} /> },
        { id: 'market', label: t('外观市场'), content: loaded.error && !loaded.data ? <ErrorBlock error={loaded.error} onRetry={loaded.reload} /> : !loaded.data ? <LoadingBlock lines={6} /> : <MarketTab data={loaded.data} reload={loaded.reload} /> },
      ]} />
    </VStack>
  );
}

function useApply(data: Loaded, reload: () => void) {
  const { busy, run } = useAction();
  const apply = (digest: string, colorScheme = data.appearance.colorScheme) =>
    run(() => api('/v1/appearance', { method: 'PUT', body: { themeDigest: digest, colorScheme } }), t('外观已更新，公开站几秒内生效')).then(reload);
  // 换外观会立刻改变访客看到的样子：先说清楚，并告诉站长可以随时换回。
  const switchTo = async (digest: string, name: string) => {
    const current = data.themes.find((entry) => entry.digest === data.appearance.themeDigest);
    const ok = await confirmAction({
      title: t('换用外观“{0}”？', name),
      body: current ? t('公开站几秒内会换成新外观，之后可以随时换回“{0}”。', localized(current.manifest.name)) : t('公开站几秒内会换成新外观。'),
      confirmLabel: t('换用'),
    });
    if (ok) await apply(digest);
  };
  return { busy, apply, switchTo };
}

function InstalledTab({ data, reload }: { data: Loaded; reload: () => void }) {
  const { busy, apply, switchTo } = useApply(data, reload);
  const upload = useAction();
  const current = data.themes.find((entry) => entry.digest === data.appearance.themeDigest);
  const single = current && current.manifest.colorSchemes.length === 1;
  const install = (file: File) => upload.run(() => api('/v1/appearance/themes', { method: 'POST', body: zipBody(file) }), t('外观包已装到本站')).then(reload);
  const remove = async (entry: ThemeEntry) => {
    if (!(await confirmAction({ title: t('删除外观“{0}”？', localized(entry.manifest.name)), body: t('只从本站删除这个外观包，以后可以重新上传或从市场安装。'), confirmLabel: t('删除'), tone: 'danger' }))) return;
    await upload.run(() => api(`/v1/appearance/themes/${entry.digest}`, { method: 'DELETE' }), t('已删除'));
    reload();
  };
  const themes = [...data.themes].sort((a, b) => Number(b.digest === current?.digest) - Number(a.digest === current?.digest));
  return (
    <VStack gap={6}>
      <HStack hAlign="end">
        <FileButton accept=".zip,application/zip" isPending={upload.busy} onFile={(file) => void install(file)} variant="secondary" icon={<ArrowUpFromLine />}>{t('上传外观包')}</FileButton>
      </HStack>
      <Grid columns={{ minWidth: 230, max: 3 }} gap={4}>
        {themes.map((entry) => {
          const active = entry.digest === data.appearance.themeDigest;
          return (
            <ThemeCard key={entry.digest} manifest={entry.manifest} chips={<>
              {active && <Token label={t('使用中')} color="green" />}
              {entry.builtin && <Token label={t('内置')} />}
              {entry.manifest.home && <Token label={t('自带首页')} />}
            </>} footer={<>
              {!active && <Button label={t('使用')} size="sm" onClick={() => void switchTo(entry.digest, localized(entry.manifest.name))} isDisabled={busy} />}
              <MoreMenu label={t('更多操作')} alignment="end" size="sm" items={[
                { label: t('导出'), icon: <Icon icon={ArrowDownToLine} />, onClick: () => void downloadFile(`/v1/appearance/packages/${entry.digest}`, `${entry.manifest.id}-${entry.manifest.version}.zip`) },
                ...(!entry.builtin && !active ? [{ label: t('删除'), variant: 'destructive' as const, icon: <Icon icon={TrashBin} />, onClick: () => void remove(entry) }] : []),
              ]} />
            </>} />
          );
        })}
      </Grid>
      <Panel className="max-w-xl" title={t('访客默认明暗')}
        description={single ? t('当前外观只有一种配色。') : t('访客第一次打开时使用这里的设置。')}>
        <SelectInput<Scheme>
          aria-label={t('访客默认明暗')} className="max-w-xs" isDisabled={single || busy} value={data.appearance.colorScheme}
          options={[{ value: 'system', label: t('跟随系统') }, { value: 'light', label: t('浅色') }, { value: 'dark', label: t('深色') }]}
          onChange={(scheme) => void apply(data.appearance.themeDigest, scheme)}
        />
      </Panel>
    </VStack>
  );
}

function ThemeCard({ manifest, image, chips, footer, meta }: { manifest: Manifest; image?: ReactNode; chips?: ReactNode; footer?: ReactNode; meta?: ReactNode }) {
  return (
    <Card padding={4} height="100%">
      <VStack gap={3} className="h-full min-w-0">
        {image ?? <ThemeSwatch manifest={manifest} />}
        <VStack gap={1} className="min-w-0 flex-1">
          <Heading level={4} accessibilityLevel={2} maxLines={1}>{localized(manifest.name)}</Heading>
          <HStack align="center" wrap="wrap" gap={1.5}>
            <Text type="supporting" color="secondary">{manifest.version}</Text>
            {chips}
          </HStack>
          {manifest.description && <Text color="secondary" maxLines={2}>{localized(manifest.description)}</Text>}
        </VStack>
        <VStack gap={2}>
          <Text type="supporting" color="secondary" maxLines={1}>{meta ?? `${manifest.author} · ${manifest.license}`}</Text>
          {footer && <HStack align="center" wrap="wrap" gap={1}>{footer}</HStack>}
        </VStack>
      </VStack>
    </Card>
  );
}

// MarketPreview 经本站代取市场预览图（后台的内容安全策略只允许本站与 blob: 图片）；取不到时画配色示意图。
function MarketPreview({ item }: { item: MarketTheme }) {
  const [url, setUrl] = useState('');
  useEffect(() => {
    let objectUrl = '';
    let alive = true;
    api<Blob>(`/v1/appearance/market/${item.themeId}/${item.version}/preview`, { responseType: 'blob' })
      .then((blob) => { if (alive) setUrl(objectUrl = URL.createObjectURL(blob)); })
      .catch(() => undefined);
    return () => { alive = false; if (objectUrl) URL.revokeObjectURL(objectUrl); };
  }, [item.themeId, item.version]);
  return url ? <img alt="" className="h-28 w-full rounded-xl border border-border object-cover" src={url} /> : <ThemeSwatch manifest={item.manifest} />;
}

function MarketTab({ data, reload }: { data: Loaded; reload: () => void }) {
  const market = useLoad((signal) => api<Market>('/v1/appearance/market', { signal }), []);
  const { busy, apply, switchTo } = useApply(data, reload);
  const saving = useAction();
  const [address, setAddress] = useState<string>();
  const [query, setQuery] = useState('');
  const [installing, setInstalling] = useState('');
  const marketURLChanged = address !== undefined && address.trim() !== market.data?.marketUrl;
  useUnsavedChanges(marketURLChanged, saving.busy);
  if (market.error && !market.data) return <ErrorBlock error={market.error} onRetry={market.reload} />;
  if (!market.data) return <LoadingBlock lines={6} />;
  const { marketUrl, themes, problem } = market.data;
  const value = address ?? marketUrl;
  const save = () => saving.run(async () => {
    await api('/v1/appearance/market', { method: 'PUT', body: { marketUrl: value.trim() } });
    market.reload();
    setAddress(undefined);
  }, t('市场地址已保存'));
  const install = async (item: MarketTheme) => {
    setInstalling(item.digest);
    try {
      await api('/v1/appearance/market/install', { method: 'POST', body: { themeId: item.themeId, version: item.version, digest: item.digest } });
      notify.success(t('外观已装到本站'));
      reload();
    } catch (error) {
      notify.error(t('安装失败'), error instanceof Error ? error.message : String(error));
    } finally { setInstalling(''); }
  };
  const words = query.trim().toLowerCase();
  const shown = themes.filter((item) => !words || [item.themeId, localized(item.manifest.name), localized(item.manifest.description), item.publisher].join(' ').toLowerCase().includes(words));
  return (
    <VStack gap={6}>
      <Panel title={t('外观市场地址')} description={t('填写静态市场的 market.json 地址或兼容的市场站点地址。')}>
        <HStack wrap="wrap" align="center" gap={2}>
          <TextInput aria-label={t('外观市场地址')} className="min-w-0 flex-1 sm:max-w-md" placeholder="https://example.com/themes/market.json" isDisabled={saving.busy || market.loading} value={value} onChange={setAddress} />
          <Button label={t('保存')} isDisabled={!marketURLChanged || market.loading} variant="primary" onClick={() => void save()} isLoading={saving.busy} />
        </HStack>
        {problem && <Notice status="danger">{problem}</Notice>}
      </Panel>
      {marketUrl && !problem && (!themes.length
        ? <EmptyBlock icon={<ShoppingBag />} title={t('外观市场里还没有外观')} />
        : (
          <VStack gap={4}>
            <TextInput aria-label={t('搜索外观')} className="max-w-sm" placeholder={t('搜索外观')} value={query} onChange={setQuery} />
            {!shown.length && <Text color="secondary">{t('没有匹配的外观')}</Text>}
            <Grid columns={{ minWidth: 230, max: 3 }} gap={4}>
              {shown.map((item) => {
                const installed = data.themes.find((entry) => entry.digest === item.digest);
                const older = !installed && data.themes.some((entry) => !entry.builtin && entry.manifest.id === item.themeId);
                const active = installed?.digest === data.appearance.themeDigest;
                return (
                  <ThemeCard
                    key={item.digest} manifest={item.manifest}
                    image={item.manifest.preview ? <MarketPreview item={item} /> : undefined}
                    meta={`${item.publisher} · ${item.manifest.license} · ${fmtBytes(item.byteSize)}`}
                    chips={<>{active ? <Token label={t('使用中')} color="green" /> : installed && <Token label={t('已安装')} />}{item.manifest.home && <Token label={t('自带首页')} />}</>}
                    footer={installed
                      ? !active && <Button label={t('使用')} size="sm" onClick={() => void switchTo(installed.digest, localized(item.manifest.name))} isLoading={busy} />
                      : <Button label={older ? t('更新到 {0}', item.version) : t('安装')} size="sm" variant={older ? 'primary' : 'secondary'} onClick={() => void install(item)} isLoading={installing === item.digest} />}
                  />
                );
              })}
            </Grid>
          </VStack>
        ))}
    </VStack>
  );
}
