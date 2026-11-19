import { spawn } from "node:child_process";
import { existsSync } from "node:fs";
import { delimiter, resolve } from "node:path";

const mode = process.argv[2] === "dev" ? "dev" : "start";
for (const name of [".env.local", ".env"]) {
  if (existsSync(name)) process.loadEnvFile(name);
}
const env = { ...process.env, NICE_WIKI_HOST: process.env.NICE_WIKI_HOST || "127.0.0.1",
  NEXT_TELEMETRY_DISABLED: "1", PATH: resolve(".local/bin") + delimiter + process.env.PATH };
const programs = [
  ["node_modules/next/dist/bin/next", mode, "--hostname", env.NICE_WIKI_HOST, "--port", env.PORT || "3000"],
  ["node_modules/tsx/dist/cli.mjs", "src/worker/main.ts"],
];
const children = programs.map(([file, ...args]) => spawn(process.execPath, [resolve(file), ...args], { env, stdio: "inherit" }));
let stopping = false;
function stop(signal, code) {
  if (stopping) return;
  stopping = true;
  process.exitCode = code;
  for (const child of children) if (child.exitCode === null && !child.signalCode) child.kill(signal);
}
for (const child of children) {
  child.on("exit", (code) => stop("SIGTERM", code ?? 1));
  child.on("error", () => stop("SIGTERM", 1));
}
for (const signal of ["SIGINT", "SIGTERM"]) process.on(signal, () => stop(signal, 0));
