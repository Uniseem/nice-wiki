import { setTimeout as wait } from "node:timers/promises";
import { runAsk, runCommand } from "../server/agents/run";
import { db } from "../server/db";
import { AppError, safeMessage } from "../server/http";
import { claimJob, failJob, renewJob, type Job } from "../server/jobs";
import { ingest } from "../server/knowledge/ingest";
import { buildGraph } from "../server/retrieval/graph";
import { runTranslation } from "../server/wiki/translate";

const shutdown = new AbortController();
for (const name of ["SIGINT", "SIGTERM"] as const) process.on(name, () => shutdown.abort());

const handlers = { ingest, graph: buildGraph, ask: runAsk, command: runCommand, translate: runTranslation } satisfies Record<Job["kind"], unknown>;

async function execute(job: Job) {
  const abort = new AbortController();
  const signal = AbortSignal.any([shutdown.signal, abort.signal]);
  const timer = setInterval(() => {
    try {
      if (!renewJob(job)) abort.abort();
    } catch {
      abort.abort();
    }
  }, 1000);
  try {
    await handlers[job.kind](job, signal);
  } catch (error) {
    if (signal.aborted) return;
    const detail = error instanceof AppError ? error.message :
      job.kind === "ingest" ? safeMessage(error) : "模型或处理服务暂时失败";
    try {
      failJob(job, detail, !(error instanceof AppError && error.status < 500));
    } catch { }
    console.error("任务执行失败", job.kind, job.id, error instanceof Error ? error.name : "Unknown");
  } finally {
    clearInterval(timer);
  }
}

db();
console.log("nice-wiki Worker 已启动");
async function work(translation: boolean) {
  while (!shutdown.signal.aborted) {
    try {
      const job = claimJob(translation);
      if (job) await execute(job);
      else await wait(280, undefined, { signal: shutdown.signal });
    } catch (error) {
      if (shutdown.signal.aborted) break;
      console.error("任务队列暂不可用", error instanceof Error ? error.name : "Unknown");
      await wait(1000);
    }
  }
}

await Promise.all([work(false), work(true), work(true)]);
