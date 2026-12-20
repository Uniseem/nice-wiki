import { Button, HStack, List, ListItem, Text, VStack } from '@ui/kit';
import { CopyRegular as Copy, KeyRegular as Key, AddRegular as Plus } from '@fluentui/react-icons';
import { useState } from 'react';
import { api, confirmAction, ErrorBlock, fmtDateTime, LoadingBlock, Mono, NumberInput, PageDialog, PageHeader, Panel, SelectInput, TextAreaInput, TextInput, useAction, useLoad, t } from '@ui';

const path = '/v1/admin/mcp/tokens';

const scopes = () => [
  { value: 'read', label: t('只读') },
  { value: 'write', label: t('读写') },
  { value: 'deployment', label: t('读写及部署文件') },
];

// 客户端配置里的服务名：用站点地址的主机名，只留字母数字和连字符，客户端都认。
function clientConfig(token: string): string {
  const name = location.hostname.replace(/[^A-Za-z0-9-]+/g, '-') || 'nice-wiki';
  return JSON.stringify({ mcpServers: { [name]: { type: 'http', url: new URL('/mcp', location.origin).toString(), headers: { Authorization: `Bearer ${token}` } } } }, null, 2);
}

type TokenSummary = { tokenId: string; label: string; scope: string; createdAt: string; expiresAt: string };

export default function MCPSettings() {
  const tokens = useLoad((signal) => api<{ tokens: TokenSummary[] }>(path, { signal }), []);
  const { run, busy } = useAction();
  const [adding, setAdding] = useState(false);
  const endpoint = new URL('/mcp', window.location.origin).toString();
  const copy = (value: string) => void run(() => navigator.clipboard.writeText(value), t('已复制'));
  const revoke = async (token: TokenSummary) => {
    if (!await confirmAction({ title: t('撤销 MCP 令牌“{0}”？', token.label), confirmLabel: t('撤销'), tone: 'warning' })) return;
    await run(async () => {
      await api(`${path}/${encodeURIComponent(token.tokenId)}`, { method: 'DELETE' });
      tokens.reload();
    });
  };
  return <VStack gap={6} className="max-w-4xl">
    <PageHeader title="MCP" description={t('把你自己的 AI 客户端连接到此 Wiki。')} />
    <Panel title={t('连接信息')}>
      <VStack gap={3}>
        <HStack align="center" hAlign="between" gap={3} wrap="wrap">
          <Mono>{endpoint}</Mono>
          <Button label={t('复制地址')} icon={<Copy />} size="sm" variant="secondary" onClick={() => copy(endpoint)} />
        </HStack>
        <Text color="secondary">{t('使用 Streamable HTTP，在 Authorization 请求头填写 Bearer 和令牌。')}</Text>
      </VStack>
    </Panel>
    <Panel title={t('MCP 令牌')} actions={<Button label={t('生成令牌')} variant="primary" icon={<Plus />} onClick={() => setAdding(true)} />}>
      {tokens.error ? <ErrorBlock error={tokens.error} onRetry={tokens.reload} /> : !tokens.data ? <LoadingBlock lines={2} /> : (
        tokens.data.tokens.length ? <List aria-label={t('MCP 令牌')}>
          {tokens.data.tokens.map((token) => <ListItem key={token.tokenId} label={token.label}
            description={`${scopes().find((scope) => scope.value === token.scope)?.label} · ${t('有效期至')} ${fmtDateTime(token.expiresAt)}`}
            startContent={<Key className="size-4" />} endContent={
              <Button label={t('撤销')} size="sm" variant="ghost" isDisabled={busy} onClick={() => void revoke(token)} />
            } />)}
        </List> : <Text color="secondary">{t('还没有 MCP 令牌。')}</Text>
      )}
    </Panel>
    {adding && <CreateTokenDialog onClose={() => setAdding(false)} onCreated={tokens.reload} />}
  </VStack>;
}

function CreateTokenDialog({ onClose, onCreated }: { onClose: () => void; onCreated: () => void }) {
  const [label, setLabel] = useState('');
  const [scope, setScope] = useState('read');
  const [expiresInDays, setExpiresInDays] = useState(90);
  const [token, setToken] = useState('');
  const { busy, run } = useAction();
  const generate = () => {
    if (!label.trim() || !Number.isInteger(expiresInDays) || expiresInDays < 1 || expiresInDays > 365 || busy) return;
    void run(async () => {
      const result = await api<{ token: string }>(path, { method: 'POST', body: { label: label.trim(), scope, expiresInDays } });
      setToken(result.token);
      onCreated();
    });
  };
  const title = t('生成令牌');
  return <PageDialog title={title} isForm onClose={() => { if (!busy) onClose(); }}>
    {token ? <VStack gap={4}>
      <Text color="secondary">{t('令牌仅展示一次，请复制到你的 MCP 客户端。')}</Text>
      <TextInput label={t('MCP 令牌')} value={token} isReadOnly onChange={() => {}} />
      {/* 多数客户端（Cursor、VS Code、Claude Code 的 .mcp.json 等）认这种写法，复制后贴进客户端的 MCP 配置即可。 */}
      <TextAreaInput label={t('客户端配置')} description={t('地址和令牌都已填好，贴进客户端的 MCP 配置文件即可。')} value={clientConfig(token)} rows={9} isReadOnly onChange={() => {}} />
      <HStack hAlign="end" gap={2}>
        <Button label={t('完成')} onClick={onClose} />
        <Button label={t('复制配置')} icon={<Copy />}
          onClick={() => void run(() => navigator.clipboard.writeText(clientConfig(token)), t('已复制'))} />
        <Button label={t('复制令牌')} variant="primary" icon={<Copy />}
          onClick={() => void run(() => navigator.clipboard.writeText(token), t('已复制'))} />
      </HStack>
    </VStack> : <VStack as="form" gap={4} onSubmit={(event: React.FormEvent) => { event.preventDefault(); generate(); }}>
      <TextInput label={t('令牌名称')} value={label} maxLength={80} isRequired isDisabled={busy} onChange={setLabel} />
      <SelectInput label={t('权限范围')} value={scope} options={scopes()} isDisabled={busy} onChange={setScope} />
      {scope === 'deployment' && <Text color="secondary">{t('部署文件由启动时加载的清单指定。')}</Text>}
      <NumberInput label={t('有效期（天）')} minValue={1} maxValue={365} value={expiresInDays} onChange={setExpiresInDays} isDisabled={busy} />
      <HStack hAlign="end" gap={2}>
        <Button label={t('取消')} onClick={onClose} isDisabled={busy} />
        <Button label={title} variant="primary" type="submit" isDisabled={!label.trim()} isLoading={busy} />
      </HStack>
    </VStack>}
  </PageDialog>;
}
