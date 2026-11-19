import { z } from "zod";
import { languageOptions } from "@/lib/languages";
import { requireOwner } from "@/server/auth";
import { db, transaction } from "@/server/db";
import { jsonInput, route } from "@/server/http";
import { enabledLanguages, queueTranslations, translationStatus } from "@/server/wiki/translation-store";

const schema = z.object({ languages: z.array(z.enum(languageOptions)).max(languageOptions.length), retry: z.boolean().optional() });
const state = () => ({ languages: enabledLanguages().slice(1), status: translationStatus() });

export const GET = route((request) => {
  requireOwner(request);
  return Response.json(state(), { headers: { "Cache-Control": "no-store" } });
});

export const POST = route(async (request) => {
  requireOwner(request);
  const input = await jsonInput(request, schema);
  return Response.json(transaction(() => {
    const old = enabledLanguages().slice(1);
    db().prepare("DELETE FROM translation_languages").run();
    const write = db().prepare("INSERT INTO translation_languages VALUES(?)");
    for (const locale of new Set(input.languages)) write.run(locale);
    if (old.some((locale) => !input.languages.includes(locale as typeof input.languages[number]))) {
      db().prepare("UPDATE jobs SET status='cancelled',lease=NULL,expires=NULL WHERE kind='translate' AND status='queued' AND " +
        "json_extract(input,'$.locale') NOT IN (SELECT locale FROM translation_languages)").run();
    }
    queueTranslations(input.retry);
    return state();
  }));
});
