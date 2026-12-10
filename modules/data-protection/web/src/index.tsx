import { Collapsible } from '@astryxdesign/core/Collapsible';
import { HStack, VStack } from '@astryxdesign/core/Layout';
import { Table, type TableColumn } from '@astryxdesign/core/Table';
import { Text } from '@astryxdesign/core/Text';
import { Button } from '@astryxdesign/core/Button';
import { Token } from '@astryxdesign/core/Token';
import { Archive, ArrowDownToLine, Plus } from '@gravity-ui/icons';
import {
  api, ApiError, Details, EmptyBlock, ErrorBlock, fmtBytes, fmtDateTime, fmtRelative, LoadingBlock, Mono, newKey, Notice, notify, NumberInput, PageDialog, PageHeader, PageTabs, Panel, SwitchInput, TextInput,
  useAction, useCursorPagination, useHasGrant, useLoad, usePageTab, useUnsavedChanges, t,
} from '@ui';
import { useEffect, useState } from 'react';
import type { components } from './gen/api.gen';

type Backup = components['schemas']['ReadBackupResult'] & { backupId: string };
type Manifest = { createdAt?: string; byteSize?: number; includeSecrets?: boolean; remoteStatus?: 'pending' | 'copied' | 'invalid' | 'unavailable' | 'failed'; sha256?: string; domains?: { slug: string; files: number; bytes: number }[] };
const stateText: Record<string, { label: string; color: 'green' | 'blue' | 'red' | 'default' }> = {
  ready: { label: t('就绪'), color: 'green' }, requested: { label: t('排队中'), color: 'default' }, running: { label: t('进行中'), color: 'blue' }, failed: { label: t('失败'), color: 'red' },
};
const remoteLabels = {
  pending: t('进行中'),
  copied: t('就绪'),
  invalid: t('未开启'),
  unavailable: t('未开启'),
  failed: t('失败'),
};
const parse = (raw: string): Manifest => { try { return JSON.parse(raw) as Manifest; } catch { return {}; } };

export default function BackupPage() {
  const isSuperadmin = useHasGrant('superadmin');
  const [tab, setTab] = usePageTab('archives', ['archives', 'schedule', 'restore']);
  const { cursor, hasPrevious, previous, next, reset } = useCursorPagination();
  const backups = useLoad(async (signal) => {
    const page = await api<components['schemas']['ListBackupsResult']>(`/v1/backups?limit=20${cursor ? `&cursor=${encodeURIComponent(cursor)}` : ''}`, { signal });
    const rows = await Promise.all(page.backupIds.map(async (backupId) => ({ ...await api<components['schemas']['ReadBackupResult']>(`/v1/backups/${encodeURIComponent(backupId)}`, { signal }), backupId })));
    return { rows, next: page.nextCursor };
  }, [cursor]);
  const [creating, setCreating] = useState(false);
  const [downloading, setDownloading] = useState<Backup | null>(null);

  const rows = (backups.data?.rows ?? []).map((backup) => ({ ...backup, manifest: parse(backup.manifestJSON) }));
  const waiting = rows.some(({ state, manifest }) => state === 'requested' || state === 'running' || manifest.remoteStatus === 'pending');
  useEffect(() => {
    if (tab !== 'archives' || !waiting) return;
    const timer = window.setInterval(backups.reload, 3000);
    return () => window.clearInterval(timer);
  }, [backups.reload, tab, waiting]);
  const columns: TableColumn<(typeof rows)[number]>[] = [
    { key: 'createdAt', header: t('备份'), renderCell: ({ backupId, manifest }) => (
      <VStack gap={1}>
        <Text weight="semibold">{manifest.createdAt ? fmtDateTime(manifest.createdAt) : '—'}</Text>
        <HStack align="center" gap={1}><Text type="supporting" color="secondary">{manifest.createdAt ? fmtRelative(manifest.createdAt) : ''}</Text><Mono>{backupId.slice(0, 12)}</Mono></HStack>
      </VStack>
    ) },
    { key: 'state', header: t('状态'), renderCell: (backup) => (
      <VStack align="start" gap={1}>
        <Token label={stateText[backup.state]?.label ?? backup.state} color={stateText[backup.state]?.color} />
        {backup.issues.length > 0 && <Text type="supporting" color="secondary">
          {backup.issues.map((issue) => t('{0}：{1}', issue.owner, issue.reason)).join(t('；'))}
        </Text>}
      </VStack>
    ) },
    { key: 'size', header: t('大小'), renderCell: ({ manifest }) => fmtBytes(manifest.byteSize) },
    { key: 'contents', header: t('内容'), renderCell: ({ manifest }) => (
      <HStack wrap="wrap" align="center" gap={2}>
        {manifest.includeSecrets && <Token label={t('含密钥')} color="orange" />}
        {manifest.remoteStatus && <Token label={`rclone · ${remoteLabels[manifest.remoteStatus]}`}
          color={manifest.remoteStatus === 'copied' ? 'green' : manifest.remoteStatus === 'pending' ? 'blue' : 'orange'} />}
        <Text type="supporting" color="secondary">{t('{0} 个数据卷', manifest.domains?.length ?? 0)}</Text>
      </HStack>
    ) },
    { key: 'actions', header: t('操作'), align: 'end', renderCell: (backup) => backup.state === 'ready' && isSuperadmin && (
      <Button label={t('下载')} icon={<ArrowDownToLine />} size="sm" onClick={() => setDownloading(backup)} />
    ) },
  ];
  return (
    <VStack gap={6}>
      <PageHeader title={t('备份与恢复')} actions={tab === 'archives' && (
        <Button label={t('创建备份')} variant="primary" onClick={() => setCreating(true)} icon={<Plus />} />
      )} />
      <PageTabs label={t('备份与恢复')} value={tab} onChange={setTab} tabs={[
        { id: 'archives', label: t('备份列表'), content: (
          <VStack gap={4}>
            {backups.error ? <ErrorBlock error={backups.error} onRetry={backups.reload} /> : !backups.data ? <LoadingBlock lines={4} /> : (
              <Table aria-label={t('备份')} idKey="backupId" data={rows} columns={columns} hasHover
                emptyState={<EmptyBlock icon={<Archive />} title={t('还没有备份')} />} />
            )}
            {(hasPrevious || backups.data?.next || rows.length > 0) && <HStack gap={2} hAlign="end" wrap="wrap">
              <Button label={t('刷新')} size="sm" variant="ghost" isLoading={backups.loading} onClick={backups.reload} />
              {hasPrevious && <Button label={t('上一页')} isDisabled={backups.loading} size="sm" onClick={previous} />}
              {backups.data?.next && <Button label={t('下一页')} isDisabled={backups.loading} size="sm" onClick={() => next(backups.data?.next)} />}
            </HStack>}
          </VStack>
        ) },
        { id: 'schedule', label: t('每日自动备份'), content: <Schedule /> },
        { id: 'restore', label: t('如何恢复'), content: <RestoreGuide onArchives={() => setTab('archives')} /> },
      ]} />
      {creating && <CreateDialog isSuperadmin={isSuperadmin} onClose={() => setCreating(false)} onCreated={() => { setCreating(false); reset(); backups.reload(); }} />}
      {downloading && <DownloadDialog backup={downloading} onClose={() => setDownloading(null)} />}
    </VStack>
  );
}

function RestoreGuide({ onArchives }: { onArchives: () => void }) {
  return (
    <VStack gap={5}>
      <HStack align="center" gap={3} wrap="wrap">
        <Button label={t('备份列表')} size="sm" variant="secondary" onClick={onArchives} />
      </HStack>
      <Panel title={t('单文件部署')} description={t('将备份恢复到一个新目录，再以该目录启动 Wiki。')}>
        <Mono>nice-wiki --restore-archive backup.tar.gz --data-dir restored-wiki</Mono>
      </Panel>
      <Panel title={t('分服务部署')}>
        <Mono>{`deploy/restore-archive.sh <${t('备份文件的绝对路径')}>`}</Mono>
        <Text color="secondary">{t('脚本会校验归档、停服务、逐个数据卷替换并重新启动；含密钥的备份把密钥解到')} <Mono>deploy/secrets-restored</Mono>{t('，确认后再覆盖')} <Mono>deploy/secrets</Mono>{t('。')}</Text>
      </Panel>
      <Text color="secondary">{t('加密备份（.enc）会先提示输入口令，也可以设环境变量')} <Mono>NW_BACKUP_PASSPHRASE</Mono> {t('免交互。')}</Text>
      <Text color="secondary">{t('恢复完成后用备份里的账号重新登录。')}</Text>
    </VStack>
  );
}

function Schedule() {
  const settings = useLoad((signal) => api<components['schemas']['ReadProtectionSettingsResult']>('/v1/settings', { signal }), []);
  const [keepCount, setKeepCount] = useState<number | null>(null);
  const { busy, run } = useAction();
  const schedule = settings.data?.schedule;
  const value = keepCount ?? schedule?.keepCount ?? 7;
  const dirty = keepCount !== null && keepCount !== (schedule?.keepCount ?? 7);
  useUnsavedChanges(dirty, busy);
  // 保留份数为 0 表示关闭；已有备份保留。
  const save = (keep: number, message: string) => run(async () => {
    const timezone = Intl.DateTimeFormat().resolvedOptions().timeZone;
    await api('/v1/local-backup-schedule', { method: 'PUT', body: { keepCount: keep, timezone }, idempotencyKey: newKey() });
    setKeepCount(null);
    settings.reload();
  }, message);
  if (settings.error) return <ErrorBlock error={settings.error} onRetry={settings.reload} />;
  if (!settings.data) return <LoadingBlock lines={4} />;
  return (
    <Panel className="max-w-2xl" title={t('每日自动备份')} description={t('每天 03:00（按浏览器所在时区）自动创建一份，超出份数的旧备份会被清理。')}>
      {schedule ? <Token label={t('已开启 · {0} · 保留 {1} 份', schedule.timezone, schedule.keepCount)} color="green" /> : <Token label={t('未开启')} />}
      <NumberInput label={t('保留份数')} isDisabled={busy || settings.loading} maxValue={60} minValue={1} value={value} onChange={setKeepCount} />
      <HStack gap={2} wrap="wrap">
        {schedule && <Button label={t('关闭自动备份')} isDisabled={busy || settings.loading} variant="ghost" onClick={() => save(0, t('已关闭每日自动备份，已有备份保留'))} />}
        <Button label={schedule ? t('更新设置') : t('开启自动备份')} variant="primary" isDisabled={settings.loading || (!!schedule && !dirty)}
          onClick={() => save(value, schedule ? t('自动备份设置已更新') : t('已开启每日自动备份'))} isLoading={busy} />
      </HStack>
    </Panel>
  );
}

function CreateDialog({ isSuperadmin, onClose, onCreated }: { isSuperadmin: boolean; onClose: () => void; onCreated: () => void }) {
  const [includeSecrets, setIncludeSecrets] = useState(false);
  const { busy, run } = useAction();
  const [operationId] = useState(newKey);
  const create = async () => {
    const result = await run(() => api<components['schemas']['CreateBackupResult']>('/v1/backups', { method: 'POST', body: { includeSecrets: isSuperadmin && includeSecrets }, idempotencyKey: operationId }));
    if (result) { notify.success(t('备份已受理')); onCreated(); }
  };
  return (
    <PageDialog title={t('创建完整备份')} onClose={() => { if (!busy) onClose(); }} isForm>
      <p className="text-sm leading-6 text-muted">{t('把各服务的数据目录打成一个 tar.gz，SQLite 取一致快照。站点照常运行。')}</p>
      {isSuperadmin && <SwitchInput description={t('包含各服务的签名密钥和加密主密钥。含密钥的备份下载时必须设口令。')} isSelected={includeSecrets} label={t('包含密钥和敏感配置')} onChange={setIncludeSecrets} />}
      <HStack hAlign="end" gap={2} wrap="wrap">
        <Button label={t('取消')} isDisabled={busy} onClick={onClose} />
        <Button label={t('创建')} variant="primary" onClick={create} isLoading={busy} />
      </HStack>
    </PageDialog>
  );
}

// 便携包可能很大：用浏览器的文件流写盘，不把整包读进内存。
function DownloadDialog({ backup, onClose }: { backup: Backup; onClose: () => void }) {
  const manifest = parse(backup.manifestJSON);
  const [passphrase, setPassphrase] = useState('');
  const [busy, setBusy] = useState(false);
  const required = manifest.includeSecrets === true;
  const tooShort = passphrase !== '' && passphrase.length < 12;
  const picker = (window as Window & { showSaveFilePicker?: (options: { suggestedName: string }) => Promise<{ createWritable(): Promise<WritableStream<Uint8Array>> }> }).showSaveFilePicker;

  // 支持文件流保存的浏览器（Chrome、Edge）边下边写盘；其他浏览器（Safari、Firefox）先整包读进内存再按普通下载保存。
  const download = async () => {
    setBusy(true);
    let output: WritableStream<Uint8Array> | undefined;
    try {
      const name = `backup-${backup.backupId}.tar.gz${passphrase ? '.enc' : ''}`;
      const handle = picker ? await picker.call(window, { suggestedName: name }) : null;
      const authorization = await api<components['schemas']['AuthorizeBackupDownloadResult']>(`/v1/backups/${encodeURIComponent(backup.backupId)}:download`, { method: 'POST', body: {}, idempotencyKey: newKey() });
      const response = await api<Response>(`/v1/backups/${encodeURIComponent(backup.backupId)}/download`, { responseType: 'stream', backupDownloadToken: authorization.downloadToken, backupPassphrase: passphrase || undefined });
      if (!response.ok || !response.body) throw new Error(t('备份数据流不可用'));
      if (handle) {
        output = await handle.createWritable();
        await response.body.pipeTo(output);
        output = undefined;
      } else {
        const url = URL.createObjectURL(await response.blob());
        const link = Object.assign(document.createElement('a'), { href: url, download: name });
        link.click();
        window.setTimeout(() => URL.revokeObjectURL(url), 60_000);
      }
      notify.success(t('备份已保存'), passphrase ? t('已用口令加密，请妥善保管口令。') : t('请妥善保管。'));
      onClose();
    } catch (problem) {
      if (output && !output.locked) await output.abort().catch(() => {});
      if ((problem as { name?: string })?.name !== 'AbortError') notify.error(t('下载失败'), problem instanceof ApiError ? problem.message : (problem as Error).message);
    } finally { setBusy(false); }
  };

  return (
    <PageDialog title={t('下载备份')} onClose={() => { if (!busy) onClose(); }} isForm>
      <Details items={[[t('创建时间'), fmtDateTime(manifest.createdAt)], [t('大小'), fmtBytes(manifest.byteSize)], [t('含密钥'), required ? t('是') : t('否')]]} />
      {!picker && <Notice status="default">{t('当前浏览器不支持边下边存，备份会先完整读入内存再保存；很大的备份建议用 Chrome 或 Edge 下载。')}</Notice>}
      <TextInput
        autoComplete="new-password"
        description={<>{t('可选；{0}至少 12 个字符。解密：', required ? t('这份备份含密钥，必须设口令。') : '')}<Mono>openssl enc -d -aes-256-cbc -pbkdf2 -iter 100000</Mono></>}
        error={tooShort ? t('至少 12 个字符') : null}
        isRequired={required}
        label={t('下载口令')}
        type="password"
        value={passphrase}
        onChange={setPassphrase}
      />
      {manifest.domains && (
        <Collapsible trigger={<Text>{t('查看包含的数据卷')}</Text>}>
          <VStack as="ul" gap={1}>
            {manifest.domains.map((domain) => (
              <HStack as="li" key={domain.slug} hAlign="between" gap={3}>
                <Text>{domain.slug}</Text>
                <Text color="secondary">{t('{0} 个文件 · {1}', domain.files, fmtBytes(domain.bytes))}</Text>
              </HStack>
            ))}
          </VStack>
        </Collapsible>
      )}
      <HStack hAlign="end" gap={2} wrap="wrap">
        <Button label={t('取消')} isDisabled={busy} onClick={onClose} />
        <Button label={picker ? t('选择位置并下载') : t('下载')} isDisabled={tooShort || (required && !passphrase)} variant="primary" onClick={download} isLoading={busy} icon={<ArrowDownToLine />} />
      </HStack>
    </PageDialog>
  );
}
