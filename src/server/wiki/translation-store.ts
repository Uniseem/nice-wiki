import { originalLanguage, languageOptions, type Language } from "../../lib/languages";
import { db } from "../db";
import { createJob, event } from "../jobs";

export type TranslationTarget = { kind: "page" | "site"; id: string; locale: Language };
export const revisionKey = (kind: TranslationTarget["kind"], id: string) => kind + ":" + id;
const requestKey = (target: TranslationTarget) => revisionKey(target.kind, target.id) + ":" + target.locale;

export function enabledLanguages(): Language[] {
  const enabled = new Set(db().prepare("SELECT locale FROM translation_languages").all().map((row) => row.locale));
  return [originalLanguage, ...languageOptions.filter((locale) => enabled.has(locale))];
}

export function translated<T>(kind: TranslationTarget["kind"], id: string, locale: Language): T | undefined {
  const row = db().prepare("SELECT data FROM translations WHERE revision=? AND locale=?").get(revisionKey(kind, id), locale);
  return row ? JSON.parse(String(row.data)) as T : undefined;
}

export function translationFailed(target: TranslationTarget) {
  return Boolean(db().prepare("SELECT 1 FROM jobs WHERE kind='translate' AND request_key=? AND status='failed'").get(requestKey(target)));
}

export function translationIsCurrent({ kind, id, locale }: TranslationTarget) {
  if (!db().prepare("SELECT 1 FROM translation_languages WHERE locale=?").get(locale)) return false;
  return kind === "site" ? Boolean(db().prepare("SELECT 1 FROM site_state WHERE published_version_id=?").get(id)) :
    Boolean(db().prepare("SELECT 1 FROM site_version_pages p JOIN site_state s ON s.published_version_id=p.version_id WHERE p.revision_id=?").get(id));
}

function currentTargets() {
  const version = String(db().prepare("SELECT published_version_id FROM site_state WHERE id=1").get()!.published_version_id);
  const pages = db().prepare("SELECT revision_id FROM site_version_pages WHERE version_id=?").all(version);
  return [{ kind: "site" as const, id: version }, ...pages.map((row) => ({ kind: "page" as const, id: String(row.revision_id) }))];
}

export function queueTranslations(retryFailures = false) {
  const targets = currentTargets();
  for (const locale of enabledLanguages().slice(1)) {
    for (const item of targets) {
      const target = { ...item, locale };
      if (translated(item.kind, item.id, locale)) continue;
      const id = createJob("translate", target, requestKey(target));
      const result = db().prepare("UPDATE jobs SET status='queued',attempts=0,error=NULL,result=NULL,lease=NULL,expires=NULL,available=? " +
        "WHERE id=? AND (status='cancelled' OR (status='succeeded' AND json_extract(result,'$.skipped')=1) OR (? AND status='failed'))")
        .run(Date.now(), id, Number(retryFailures));
      if (result.changes) event(id, "retrying", {});
    }
  }
}

export function translationStatus() {
  const targets = currentTargets();
  const list = db().prepare("SELECT status,error FROM jobs WHERE kind='translate' AND request_key=?");
  return enabledLanguages().slice(1).map((locale) => {
    const result = { locale, ready: 0, total: targets.length, waiting: 0, failed: 0, error: "" };
    for (const target of targets) {
      if (translated(target.kind, target.id, locale)) result.ready++;
      else {
        const job = list.get(requestKey({ ...target, locale }));
        if (job?.status === "failed") {
          result.failed++;
          result.error ||= String(job.error || "");
        } else result.waiting++;
      }
    }
    return result;
  });
}
