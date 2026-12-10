const astryxLocales: Record<string, () => Promise<{ default: Record<string, string> }>> = {
  'zh-Hans': () => import('@astryxdesign/core/locales/zh-CN.generated.js'),
  'zh-Hant': () => import('@astryxdesign/core/locales/zh-TW.generated.js'),
  ja: () => import('@astryxdesign/core/locales/ja-JP.generated.js'),
  ko: () => import('@astryxdesign/core/locales/ko-KR.generated.js'),
  fr: () => import('@astryxdesign/core/locales/fr-FR.generated.js'),
  de: () => import('@astryxdesign/core/locales/de-DE.generated.js'),
  es: () => import('@astryxdesign/core/locales/es-ES.generated.js'),
  pt: () => import('@astryxdesign/core/locales/pt-BR.generated.js'),
  ru: () => import('@astryxdesign/core/locales/ru-RU.generated.js'),
  it: () => import('@astryxdesign/core/locales/it-IT.generated.js'),
  vi: () => import('@astryxdesign/core/locales/vi-VN.generated.js'),
  ar: () => import('@astryxdesign/core/locales/ar-SA.generated.js'),
};

export async function loadAstryxMessages(locale: string): Promise<Record<string, Record<string, string>> | undefined> {
  const module = await astryxLocales[locale]?.();
  return module && { [locale]: module.default };
}
