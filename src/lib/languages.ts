import { z } from "zod";

export const originalLanguage = "zh-Hans";
export const languageOptions = ["en", "de", "es", "ja", "zh-Hant", "ko", "fr", "pt", "ru", "it", "vi", "th", "id", "ar"] as const;
export const languageCode = z.enum([originalLanguage, ...languageOptions]);
export type Language = z.infer<typeof languageCode>;

export function languageName(code: Language, display: Language = code) {
  return new Intl.DisplayNames([display], { type: "language" }).of(code) ?? code;
}

export function languageURL(path: string, locale: Language) {
  const [base, hash] = path.split("#", 2);
  const [pathname, query] = base.split("?", 2);
  const params = new URLSearchParams(query);
  params.set("lang", locale);
  return pathname + "?" + params + (hash ? "#" + hash : "");
}
