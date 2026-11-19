import { cookies, headers } from "next/headers";
import { redirect } from "next/navigation";
import { languageCode, languageURL, originalLanguage, type Language } from "../../lib/languages";
import { citationsAllowed } from "./site";
import type { Snapshot } from "./schema";
import { enabledLanguages, translated, translationFailed } from "./translation-store";
import type { TranslatedPage, TranslatedSite } from "./translate";

export type PageQuery = Record<string, string | string[] | undefined>;

function preferred(header: string, enabled: Language[]): Language {
  const list = header.split(",").map((entry) => {
    const [tag, weight] = entry.trim().split(";q=");
    return { tag: tag.toLowerCase(), weight: weight === undefined ? 1 : Number(weight) };
  }).filter(({ weight }) => Number.isFinite(weight) && weight > 0).sort((a, b) => b.weight - a.weight);
  for (const { tag } of list) {
    if (tag.startsWith("zh")) {
      if (enabled.includes("zh-Hant") && /hant|tw|hk|mo/.test(tag)) return "zh-Hant";
      return originalLanguage;
    }
    const found = enabled.find((code) => code.toLowerCase() === tag || code.toLowerCase() === tag.split("-")[0]);
    if (found) return found;
  }
  return originalLanguage;
}

export async function pageLocale(path: string, query: PageQuery): Promise<{ locale: Language; languages: Language[] }> {
  const languages = enabledLanguages();
  const requested = languageCode.safeParse(query.lang);
  if (requested.success && languages.includes(requested.data)) return { locale: requested.data, languages };
  const [jar, requestHeaders] = await Promise.all([cookies(), headers()]);
  const saved = languageCode.safeParse(jar.get("nice_wiki_language")?.value);
  const resolved = saved.success && languages.includes(saved.data) ? saved.data :
    preferred(requestHeaders.get("accept-language") ?? "", languages);
  if (resolved !== originalLanguage || query.lang !== undefined) {
    const params = new URLSearchParams();
    for (const [key, value] of Object.entries(query)) if (key !== "lang" && typeof value === "string") params.set(key, value);
    redirect(languageURL(path + (params.size ? "?" + params : ""), resolved));
  }
  return { locale: originalLanguage, languages };
}

export function localize(site: Snapshot, locale: Language, owner: boolean) {
  type Missing = "pending" | "failed";
  const missing = new Map<string, Missing>();
  if (locale === originalLanguage) return { site, missing, homePending: undefined };
  const homeVisible = owner || (site.config.homepageVisibility === "public" && citationsAllowed(site.config.homepageCitations, false));
  const config = translated<TranslatedSite>("site", site.id, locale);
  if (config) {
    if (homeVisible) Object.assign(site.config, { title: config.title, homepage: config.homepage });
    if (site.config.navigation.length) site.config.navigation = config.navigation;
  }
  site.pages = site.pages.map((page) => {
    const translation = page.revisionId && translated<TranslatedPage>("page", page.revisionId, locale);
    if (!translation) {
      missing.set(page.id, page.revisionId && translationFailed({ kind: "page", id: page.revisionId, locale }) ? "failed" : "pending");
      return page;
    }
    return { ...page, title: translation.title, body: translation.body, layout: translation.layout };
  });
  const homePending: Missing | undefined = homeVisible && !config ?
    translationFailed({ kind: "site", id: site.id, locale }) ? "failed" : "pending" : undefined;
  return { site, missing, homePending };
}
