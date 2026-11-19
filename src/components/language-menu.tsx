"use client";

import Link from "next/link";
import { useRouter } from "next/navigation";
import { languageName, languageURL, type Language } from "@/lib/languages";

export function LanguageMenu({ languages, locale, path }: { languages: Language[]; locale: Language; path: string }) {
  const router = useRouter();
  if (languages.length < 2) return null;
  return <details className="language-menu">
    <summary aria-label="语言 / Language">{languageName(locale)}</summary>
    <nav aria-label="语言 / Language">
      {languages.map((code) => <Link key={code} href={languageURL(path, code)} lang={code} hrefLang={code}
        aria-current={locale === code ? "true" : undefined} onClick={(event) => {
          if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
          document.cookie = "nice_wiki_language=" + code + "; Path=/; SameSite=Lax; Max-Age=31536000" +
            (location.protocol === "https:" ? "; Secure" : "");
          event.preventDefault();
          router.push(languageURL(location.pathname + location.search + location.hash, code));
        }}>{languageName(code)}</Link>)}
    </nav>
  </details>;
}
