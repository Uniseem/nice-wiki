import { Button } from '@astryxdesign/core/Button';
import { Divider } from '@astryxdesign/core/Divider';
import { HStack, VStack } from '@astryxdesign/core/Layout';
import { List, ListItem } from '@astryxdesign/core/List';
import { Switch } from '@astryxdesign/core/Switch';
import { Text } from '@astryxdesign/core/Text';
import { Key, Plus } from '@gravity-ui/icons';
import { useState } from 'react';
import { api, ErrorBlock, LoadingBlock, newKey, PageDialog, TextInput, useAction, useLoad, t } from '@ui';
import type { Provider } from './connections';
import type { components } from './gen/api.gen';

export type ProviderKey = components['schemas']['ProviderCredentialStatus'];
type KeyPool = components['schemas']['ListProviderCredentialsResult'];

export const providerKeyName = (key: ProviderKey) => key.label || t('密钥 {0}', key.credentialVersion);

export function ProviderKeysDialog({ provider, canTest, onTest, onChanged, onClose }: {
  provider: Provider;
  canTest: boolean;
  onTest: (key: ProviderKey) => void;
  onChanged: () => void;
  onClose: () => void;
}) {
  const providerId = provider.providerId;
  const path = `/v1/admin/providers/${encodeURIComponent(providerId)}/credentials`;
  const keys = useLoad((signal) => api<KeyPool>(path, { signal }), [path]);
  const { busy, run } = useAction();
  const [adding, setAdding] = useState(false);
  const [label, setLabel] = useState('');
  const [secret, setSecret] = useState('');
  const ready = keys.data && !keys.loading && !keys.error && !busy;

  const cancelAdd = () => {
    setAdding(false);
    setSecret('');
    setLabel('');
  };
  const add = () => {
    if (!ready || !secret.trim() || !keys.data) return;
    const expectedVersion = keys.data.credentialVersion;
    void run(async () => {
      const idempotencyKey = newKey();
      try {
        await api(path, {
          method: 'POST', idempotencyKey,
          body: { providerId, secret: secret.trim(), expectedVersion, idempotencyKey, append: true, label: label.trim() },
        });
        cancelAdd();
        onChanged();
      } finally {
        keys.reload();
      }
    }, t('密钥已加密保存'));
  };
  const toggle = (key: ProviderKey, enabled: boolean) => {
    if (!ready || !keys.data) return;
    const expectedProviderVersion = keys.data.providerVersion;
    void run(async () => {
      const idempotencyKey = newKey();
      try {
        await api(`${path}/${key.credentialVersion}`, {
          method: 'PUT', idempotencyKey, body: { enabled, expectedProviderVersion, idempotencyKey },
        });
        onChanged();
      } finally {
        keys.reload();
      }
    });
  };

  return <PageDialog title={t('管理密钥')} onClose={() => { if (!busy) onClose(); }} width="min(36rem, 94vw)">
    <VStack gap={3} className="min-h-0">
      <Text color="secondary">{provider.displayName} · {t('启用的密钥按顺序轮询。')}</Text>
      {keys.error ? <ErrorBlock error={keys.error} onRetry={keys.reload} /> : keys.data ? (
        keys.data.keys.length ? (
          <VStack isScrollable className="min-h-0 max-h-64">
            <List aria-label={t('API 密钥')}>
              {keys.data.keys.map((key) => (
                <ListItem key={key.credentialVersion} label={providerKeyName(key)}
                  description={!key.configured ? t('未配置') : key.enabled ? t('启用') : t('已停用')}
                  startContent={<Key className="size-4" />}
                  endContent={<HStack align="center" gap={2}>
                    <Switch label={t('启用密钥“{0}”', providerKeyName(key))} isLabelHidden size="sm" value={key.enabled}
                      isDisabled={!ready || !key.configured} onChange={(enabled) => toggle(key, enabled)} />
                    <Button label={t('测试连接')} variant="secondary" size="sm" isDisabled={busy || !canTest || !key.configured} onClick={() => onTest(key)} />
                  </HStack>} />
              ))}
            </List>
          </VStack>
        ) : <Text color="secondary">{t('还没有密钥')}</Text>
      ) : <LoadingBlock lines={2} />}
      <Divider />
      {adding ? (
        <VStack as="form" gap={3} onSubmit={(event: React.FormEvent) => { event.preventDefault(); add(); }}>
          <TextInput label={t('密钥名称')} value={label} maxLength={80} onChange={setLabel} isDisabled={busy} />
          <TextInput label={t('API 密钥')} type="password" autoComplete="off" value={secret} onChange={setSecret} isDisabled={busy} />
          <HStack hAlign="end" gap={2}>
            <Button label={t('取消')} isDisabled={busy} onClick={cancelAdd} />
            <Button label={t('保存密钥')} type="submit" variant="primary" isLoading={busy} isDisabled={!ready || !secret.trim()} />
          </HStack>
        </VStack>
      ) : <HStack hAlign="end" gap={2}>
        <Button label={t('添加密钥')} icon={<Plus />} variant="primary" isDisabled={!ready} onClick={() => setAdding(true)} />
      </HStack>}
    </VStack>
  </PageDialog>;
}
