import { existsSync, readFileSync } from "node:fs";
import { join, resolve } from "node:path";

export const root = process.cwd();
export const dataDirectory = resolve(/* turbopackIgnore: true */ process.env.NICE_WIKI_DATA_DIR || join(root, ".data"));
export const databasePath = join(dataDirectory, "wiki.sqlite");
export const blobDirectory = join(dataDirectory, "blobs");
export const python = process.env.NICE_WIKI_PYTHON ||
  (existsSync(join(root, ".venv/bin/python")) ? join(root, ".venv/bin/python") : "python3");
export const maxUpload = 40 * 1024 * 1024;
export const configuredOrigin = process.env.NICE_WIKI_ORIGIN;
export const bindHost = process.env.NICE_WIKI_HOST || "127.0.0.1";
export const publicReading = process.env.NICE_WIKI_PUBLIC_READING === "1";
export const publicAsk = process.env.NICE_WIKI_PUBLIC_ASK === "1";

export function modelKey() {
  if (process.env.OPENROUTER_API_KEY?.trim()) return process.env.OPENROUTER_API_KEY.trim();
  const path = resolve(/* turbopackIgnore: true */ process.env.NICE_WIKI_KEY_FILE || join(root, "openrouter-key.txt"));
  return existsSync(/* turbopackIgnore: true */ path) ? readFileSync(/* turbopackIgnore: true */ path, "utf8").trim() : "";
}
