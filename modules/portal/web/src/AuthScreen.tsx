import { Accordion, AccordionHeader, AccordionItem, AccordionPanel, Caption1 } from '@fluentui/react-components';
import { Banner, Button, Card, Center, Grid, Heading, HStack, Text, TextInput, VStack } from '@ui/kit';
import { adminLanguage, api, ApiError, CenteredSpinner, chosenAdminLanguage, errorText, findSiteLanguage, LanguageMenu, newKey, setAdminLanguage, siteLanguages, storeSession, ThemeMenu, t } from '@ui';
import { solveChallenge } from '@ui/pow';
import { useEffect, useState } from 'react';
import { ensureBaseLanguage, type Account } from './App';
import { SiteMark, useSiteBrand } from './brand';

// 进入后台的向导。首次进站：选语言 → 注册唯一的超级管理员 → 填站点名完成初始化；所选语言既是站点基准语言，也是后台界面语言。
// 已有账号 → 登录；登录后站点还没初始化 → 继续选语言和填站点名。
type Step = 'loading' | 'language' | 'register' | 'login' | 'site';
type SessionReply = { session: { csrfToken: string; sessionId: string; auth?: { grants?: string[] } }; account?: Account };

// 登录设备列表里显示的说明，如“Chrome · macOS”；只取浏览器和系统名，不带版本号。
function deviceLabel(): string {
  const agent = navigator.userAgent;
  const browser = /Edg\//.test(agent) ? 'Edge' : /OPR\//.test(agent) ? 'Opera' : /Firefox\//.test(agent) ? 'Firefox' : /Chrome\//.test(agent) ? 'Chrome' : /Safari\//.test(agent) ? 'Safari' : t('浏览器');
  const system = /iPhone|iPad/.test(agent) ? 'iOS' : /Android/.test(agent) ? 'Android' : /Mac OS X/.test(agent) ? 'macOS' : /Windows/.test(agent) ? 'Windows' : /Linux/.test(agent) ? 'Linux' : '';
  return system ? `${browser} · ${system}` : browser;
}

export function AuthScreen({ onSignedIn, pending }: { onSignedIn: (account: Account) => Promise<void>; pending?: Account }) {
  const [step, setStep] = useState<Step>('loading');
  const [accountName, setAccountName] = useState('');
  const [password, setPassword] = useState('');
  const [confirmation, setConfirmation] = useState('');
  const [siteName, setSiteName] = useState('');
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const [account, setAccount] = useState<Account | null>(null);
  const brand = useSiteBrand();

  // 站点还没初始化时，没选过语言就先选语言（选完整页刷新，界面换成该语言）。
  const setupStep = (next: Step): Step => (chosenAdminLanguage() ? next : 'language');

  useEffect(() => {
    if (pending) {
      setAccount(pending);
      setStep(setupStep('site'));
      return;
    }
    api<{ registrationOpen: boolean }>('/v1/registration')
      .then((state) => {
        // 只有创建第一个管理员时预填 admin；登录页留空，子账号不用先删掉它。
        if (state.registrationOpen) setAccountName('admin');
        setStep(state.registrationOpen ? setupStep('register') : 'login');
      })
      .catch((problem) => { setError(errorText(problem)); setStep('login'); });
  }, [pending]);

  async function run(action: () => Promise<void>) {
    setBusy(true);
    setError('');
    try { await action(); } catch (problem) { setError(errorText(problem)); } finally { setBusy(false); }
  }

  async function afterLogin(result: SessionReply) {
    storeSession(result.session);
    const signedIn = result.account ?? (await api<{ account: Account }>('/v1/self')).account;
    const init = await api<{ initialized: boolean }>('/v1/initialization');
    if (init.initialized) await onSignedIn(signedIn);
    else { setAccount(signedIn); setStep(setupStep('site')); }
  }

  const submit = () => run(async () => {
    if (step === 'register') {
      if (password !== confirmation) throw new Error(t('两次输入的密码不一致'));
      await afterLogin(await api<SessionReply>('/v1/registration', { method: 'POST', body: { accountName: accountName.trim(), password, passwordConfirmation: confirmation } }));
    } else if (step === 'login') {
      const body = { accountName: accountName.trim(), password, deviceLabel: deviceLabel() };
      try {
        await afterLogin(await api<SessionReply>('/v1/sessions', { method: 'POST', body }));
      } catch (problem) {
        // 账号近期多次登录失败：浏览器先解一道工作量证明，带上它重试这一次登录（每次尝试都要一份新的）。
        if (!(problem instanceof ApiError && problem.code === 'CHALLENGE_REQUIRED')) throw problem;
        const issued = await api<{ challengeId: string; nonce: string; difficulty: number }>('/v1/challenges', { method: 'POST', body: { requestId: newKey(), method: 'login-pow' } });
        const challengeProof = await solveChallenge(issued.nonce, issued.difficulty);
        await afterLogin(await api<SessionReply>('/v1/sessions', { method: 'POST', body: { ...body, challengeId: issued.challengeId, challengeProof } }));
      }
    } else if (step === 'site') {
      await api('/v1/initialization', { method: 'POST', body: { name: siteName, baseLanguage: adminLanguage() } });
      await ensureBaseLanguage(adminLanguage());
      await onSignedIn(account!);
    }
  });

  const heading: Record<Step, string> = {
    loading: '', language: '', register: t('创建管理员账号'),
    login: t('登录后台'), site: t('初始化站点'),
  };
  const submitLabel = step === 'register' ? t('创建并继续') : step === 'login' ? t('登录') : t('完成初始化');
  const canSubmit = step === 'site' ? Boolean(siteName.trim()) : Boolean(accountName.trim() && password && (step !== 'register' || (password.length >= 8 && confirmation === password)));

  return (
    <Center role="main" axis="both" minHeight="100dvh" className="nw-auth px-4 py-16">
      <header className="absolute end-4 top-4">
        <HStack gap={1}>{step !== 'loading' && step !== 'language' && <LanguageMenu />}<ThemeMenu /></HStack>
      </header>
      <VStack gap={6} hAlign="center" width={step === 'language' ? "min(100%, 36rem)" : "min(100%, 27rem)"}>
        <HStack gap={2} align="center">
          <SiteMark brand={brand} className="size-9 shrink-0 rounded-lg text-sm" />
          <span className="min-w-0 break-words text-2xl font-bold tracking-tight">{brand.name || 'nice-wiki'}</span>
        </HStack>
        <Card padding={6} width="100%">
          {step === 'loading' ? <CenteredSpinner /> : step === 'language' ? <LanguagePicker /> : (
            <VStack gap={4}>
              <VStack gap={1}>
                {(step === 'register' || step === 'site') && <Text type="supporting" color="secondary">{t('第 {0} 步，共 {1} 步', step === 'register' ? 2 : 3, 3)}</Text>}
                <Heading level={2} accessibilityLevel={1}>{heading[step]}</Heading>
                {step === 'register' && <Text color="secondary">{t('这是站点唯一的超级管理员，请记好密码。')}</Text>}
              </VStack>
              <form onSubmit={(event) => { event.preventDefault(); if (canSubmit && !busy) void submit(); }}>
                <fieldset disabled={busy} className="flex min-w-0 flex-col gap-4">
                  {step === 'site' ? (
                    <>
                      <TextInput hasAutoFocus isRequired label={t('站点名称')} placeholder={t('例如：产品文档')} value={siteName} onChange={(value) => setSiteName(value.slice(0, 120))} />
                      <VStack gap={1}>
                        <HStack gap={2} align="center">
                          <Text type="label">{t('写作语言')}</Text>
                          <Text>{findSiteLanguage(adminLanguage())?.native}</Text>
                          <Button size="sm" variant="ghost" label={t('更换')} onClick={() => setAdminLanguage('')} />
                        </HStack>
                        <Text type="supporting" color="secondary">{t('文档原文使用的语言，也是站点的基准语言；其他语言版本从它翻译。')}</Text>
                      </VStack>
                    </>
                  ) : (
                    <>
                      <TextInput hasAutoFocus isRequired autoComplete="username" label={t('账号名')} value={accountName} onChange={setAccountName} />
                      <TextInput isRequired autoComplete={step === 'register' ? 'new-password' : 'current-password'} label={t('密码')} type="password" value={password} onChange={setPassword}
                        description={step === 'register' ? t('至少 8 位。') : undefined} />
                      {step === 'register' && <TextInput isRequired autoComplete="new-password" label={t('确认密码')} type="password" value={confirmation}
                        onChange={setConfirmation} status={confirmation && confirmation !== password ? { type: 'error', message: t('两次输入的密码不一致') } : undefined} />}
                    </>
                  )}
                  {error && <Banner status="error" title={error} />}
                  <Button label={submitLabel} variant="primary" size="lg" type="submit" width="100%" isLoading={busy} isDisabled={!canSubmit} />
                </fieldset>
              </form>
              {/* 没有邮件找回：超管忘记密码时在服务器上放一个重置文件，身份服务几秒内读到并改密码。 */}
              {step === 'login' && (
                <Accordion collapsible>
                  <AccordionItem value="reset">
                    <AccordionHeader size="small">{t('忘记密码？')}</AccordionHeader>
                    <AccordionPanel><Caption1>{t('在服务器上把新密码写进数据目录下的 data/identity/control/reset-superadmin.txt（文件权限 0600），几秒后文件会被删除，就可以用新密码登录；登录后需要再改一次密码。')}</Caption1></AccordionPanel>
                  </AccordionItem>
                </Accordion>
              )}
            </VStack>
          )}
        </Card>
      </VStack>
    </Center>
  );
}

// 初次进入使用双语标题，语言名称沿用各自的本族语。
function LanguagePicker() {
  return (
    <VStack gap={4}>
      <VStack gap={1}>
        {/* i18n-ignore：设置后台语言之前的固定双语标题 */}
        <Heading level={2} accessibilityLevel={1}>选择语言 · Choose a language</Heading>
        {/* i18n-ignore：同上 */}
        <Text color="secondary">用于后台界面和文档写作 · For the admin and the language you write in</Text>
      </VStack>
      <Grid columns={{ minWidth: 120, max: 3 }} gap={2}>
        {siteLanguages.map((language) => (
          <Button key={language.tag} width="100%" label={language.native} onClick={() => setAdminLanguage(language.tag)} />
        ))}
      </Grid>
    </VStack>
  );
}
