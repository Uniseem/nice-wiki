import { Display, Key as KeyIcon } from '@gravity-ui/icons';
import { Button } from '@astryxdesign/core/Button';
import { Icon } from '@astryxdesign/core/Icon';
import { HStack, VStack } from '@astryxdesign/core/Layout';
import { Table, type TableColumn } from '@astryxdesign/core/Table';
import { Text } from '@astryxdesign/core/Text';
import { Token } from '@astryxdesign/core/Token';
import { Form } from '@heroui/react';
import { api, ApiError, confirmAction, currentSessionId, ErrorBlock, fmtDateTime, fmtRelative, LoadingBlock, Notice, PageHeader, PageTabs, Panel, storeSession, TextInput, useAction, useLoad, usePageTab, useUnsavedChanges, t } from '@ui';
import { useEffect, useState } from 'react';
import { useAccount } from './AdminLayout';

type Session = { sessionId: string; issuedAt: string; absoluteExpiresAt: string; deviceLabel: string; restrictedToPasswordChange: boolean; revokedAt: string | null };

export default function Profile() {
  const account = useAccount();
  const [oldPassword, setOldPassword] = useState('');
  const [newPassword, setNewPassword] = useState('');
  const [confirmation, setConfirmation] = useState('');
  const [error, setError] = useState('');
  const [done, setDone] = useState(false);
  const { busy, run } = useAction();
  // 还没改初始口令的会话不能读登录设备列表（服务端拒绝），改完口令后再加载。
  const restricted = account.mustChangePassword;
  const [tab, setTab] = usePageTab(restricted ? 'password' : 'devices', restricted ? ['password'] : ['devices', 'password']);
  useUnsavedChanges(tab === 'password' && !done && Boolean(oldPassword || newPassword || confirmation), busy);
  useEffect(() => {
    if (tab === 'password') return;
    setOldPassword('');
    setNewPassword('');
    setConfirmation('');
    setError('');
  }, [tab]);
  const sessions = useLoad((signal) => restricted ? Promise.resolve([] as Session[]) : api<{ sessions: Session[] }>('/v1/sessions?limit=100', { signal }).then((result) => result.sessions), [restricted]);

  async function changePassword() {
    setError('');
    if (newPassword !== confirmation) { setError(t('两次输入的新口令不一致。')); return; }
    if (newPassword === oldPassword) { setError(t('新口令不能与旧口令相同。')); return; }
    try {
      const self = await api<{ credentialRevision: number }>('/v1/self');
      const changed = await api<{ session?: { csrfToken: string; sessionId: string; auth?: { grants?: string[] } } }>('/v1/self/password:change', {
        method: 'POST', body: { oldPassword, newPassword, confirmation, expectedCredentialRevision: self.credentialRevision },
      });
      // 改口令换了新会话（带完整授权），先存下来，否则重载后还是改口令前的受限授权。
      if (changed.session) storeSession(changed.session);
      setDone(true);
      // 其他设备的会话随之失效；整页重载以取回新的授权和导航。
      setTimeout(() => location.assign('/admin/dashboard'), 1200);
    } catch (problem) {
      setError(problem instanceof ApiError && problem.status === 400 ? t('口令不符合要求：旧口令不对，或新口令太简单、太短。') : (problem as Error).message);
    }
  }

  const revoke = async (session: Session) => {
    const ok = await confirmAction({ title: t('让这个设备退出登录？'), body: t('{0}（登录于 {1}）将需要重新登录。', session.deviceLabel || t('未知设备'), fmtDateTime(session.issuedAt)), confirmLabel: t('退出该设备'), tone: 'warning' });
    if (!ok) return;
    await run(() => api(`/v1/sessions/${session.sessionId}`, { method: 'DELETE', body: {} }), t('已让该设备退出'));
    sessions.reload();
  };

  const self = currentSessionId();
  // 访问期限过了仍可续期，只有撤销或超过绝对期限才算失效；当前设备排最前，其余按登录时间倒序。
  const now = new Date().toISOString();
  const active = (sessions.data ?? [])
    .filter((session) => !session.revokedAt && session.absoluteExpiresAt > now)
    .sort((a, b) => Number(b.sessionId === self) - Number(a.sessionId === self) || b.issuedAt.localeCompare(a.issuedAt));
  const others = active.filter((session) => session.sessionId !== self);

  const revokeOthers = async () => {
    const ok = await confirmAction({ title: t('让其他 {0} 个设备全部退出？', others.length), body: t('这些设备需要重新登录，当前设备不受影响。'), confirmLabel: t('全部退出'), tone: 'warning' });
    if (!ok) return;
    await run(async () => {
      for (const session of others) await api(`/v1/sessions/${session.sessionId}`, { method: 'DELETE', body: {} });
    }, t('其他设备已全部退出'));
    sessions.reload();
  };

  const columns: TableColumn<Session>[] = [
    { key: 'device', header: t('设备'), renderCell: (session) => (
      <HStack align="center" gap={2} wrap="wrap">
        <Icon icon={Display} color="secondary" size="sm" />
        <Text>{session.deviceLabel || t('未知设备')}</Text>
        {session.sessionId === self && <Token label={t('当前')} color="blue" />}
      </HStack>
    ) },
    { key: 'issued', header: t('登录时间'), renderCell: (session) => fmtRelative(session.issuedAt) },
    { key: 'expires', header: t('有效期至'), renderCell: (session) => fmtDateTime(session.absoluteExpiresAt) },
    { key: 'actions', header: t('操作'), align: 'end', renderCell: (session) => session.sessionId !== self && (
      <Button label={t('退出该设备')} size="sm" variant="ghost" isDisabled={busy} onClick={() => void revoke(session)} />
    ) },
  ];
  const canSave = oldPassword && newPassword.length >= 8 && confirmation === newPassword && oldPassword !== newPassword;
  const passwordForm = (
    <Panel className="max-w-lg" description={t('至少 8 位。修改后其他设备上的登录会失效。')}>
      {done ? <Notice status="success" title={t('口令已修改')}>{t('正在重新进入后台…')}</Notice> : (
        <Form onSubmit={(event) => { event.preventDefault(); if (canSave && !busy) void run(changePassword); }}>
          <fieldset disabled={busy} className="flex min-w-0 flex-col gap-4">
            <TextInput isRequired autoComplete="current-password" label={t('旧口令')} type="password" value={oldPassword} onChange={setOldPassword} />
            <TextInput isRequired autoComplete="new-password" label={t('新口令')} minLength={8} type="password" value={newPassword} onChange={setNewPassword}
              error={oldPassword && oldPassword === newPassword ? t('新口令不能与旧口令相同。') : null} />
            <TextInput isRequired autoComplete="new-password" error={confirmation && confirmation !== newPassword ? t('两次输入的新口令不一致') : null}
              label={t('确认新口令')} minLength={8} type="password" value={confirmation} onChange={setConfirmation} />
            {error && <Notice status="danger">{error}</Notice>}
            <HStack hAlign="end">
              <Button label={t('修改口令')} variant="primary" icon={<Icon icon={KeyIcon} />} isDisabled={!canSave} isLoading={busy} type="submit" />
            </HStack>
          </fieldset>
        </Form>
      )}
    </Panel>
  );

  return (
    <VStack gap={6}>
      <PageHeader title={t('个人设置')} description={account.accountName} />
      {restricted ? (
        <>
          <Notice status="warning" title={t('请先修改初始口令')} />
          {passwordForm}
        </>
      ) : (
        <PageTabs label={t('个人设置')} value={tab} onChange={setTab} tabs={[
          { id: 'devices', label: t('登录设备'), content: (
            <VStack gap={4}>
              {others.length > 1 && <HStack hAlign="end">
                <Button label={t('让其他设备全部退出')} size="sm" variant="secondary" isDisabled={busy} onClick={() => void revokeOthers()} />
              </HStack>}
              {sessions.error ? <ErrorBlock error={sessions.error} onRetry={sessions.reload} /> : !sessions.data ? <LoadingBlock lines={3} /> : (
                <Table aria-label={t('登录设备')} data={active} columns={columns} idKey="sessionId" hasHover
                  emptyState={<Text color="secondary">{t('没有有效的登录。')}</Text>} />
              )}
            </VStack>
          ) },
          { id: 'password', label: t('修改口令'), content: passwordForm },
        ]} />
      )}
    </VStack>
  );
}
