import { randomUUID } from "node:crypto";
import { db, transaction } from "./db";
import { AppError } from "./http";

export type JobKind = "ingest" | "graph" | "ask" | "command" | "translate";
export type JobStatus = "queued" | "running" | "succeeded" | "failed" | "cancelled";
export type Job = {
  id: string;
  kind: JobKind;
  input: string;
  status: JobStatus;
  attempts: number;
  lease: string | null;
  result: string | null;
  error: string | null;
  created: number;
};

export type CommandRun = {
  id: string; instruction: string; status: JobStatus; error: string | null; created: number;
  summary: string | null; publishedId: string | null;
};

const leaseDuration = 45_000;
const attemptLimit = 3;

export function createJob(kind: JobKind, input: unknown, key?: string) {
  const id = randomUUID();
  const now = Date.now();
  const payload = JSON.stringify(input);
  const saved = db().prepare(`INSERT INTO jobs(id,kind,input,created,available,request_key) VALUES (?,?,?,?,?,?)
    ON CONFLICT(kind,request_key) DO NOTHING RETURNING id`).get(id, kind, payload, now, now, key ?? null);
  if (saved) return id;
  const existing = db().prepare("SELECT id,input FROM jobs WHERE kind=? AND request_key=?").get(kind, key!);
  if (existing?.input !== payload) throw new AppError(409, "请求标识已用于其他操作");
  return String(existing.id);
}

export function readJob(id: string) {
  return db().prepare("SELECT * FROM jobs WHERE id=?").get(id) as Job | undefined;
}

export function commandRuns(): CommandRun[] {
  return db().prepare("SELECT j.id,j.status,j.error,j.created,json_extract(j.input,'$.instruction') AS instruction," +
    "json_extract(c.ops,'$.summary') AS summary,c.published_id AS publishedId FROM jobs j " +
    "LEFT JOIN change_sets c ON c.job_id=j.id WHERE j.kind='command' " +
    "ORDER BY (j.status IN ('queued','running')) DESC,j.created DESC LIMIT 25").all()
    .map((row) => ({ ...row }) as CommandRun);
}

export function claimJob(translation = false) {
  return transaction(() => {
    const now = Date.now();
    const exhausted = db().prepare(`UPDATE jobs SET status='failed',error='任务已超过恢复次数',lease=NULL,expires=NULL
      WHERE (kind='translate')=? AND status='running' AND expires<=? AND attempts>=? RETURNING id,kind,input`).all(Number(translation), now, attemptLimit);
    for (const job of exhausted) {
      setSourceFailure(job as Pick<Job, "kind" | "input">, "任务已超过恢复次数");
      event(String(job.id), "failed", { error: "任务已超过恢复次数" });
    }
    const selected = db().prepare(`SELECT id FROM jobs WHERE (kind='translate')=? AND ((status='queued' AND available<=?) OR
      (status='running' AND expires<=? AND attempts<?))
      ORDER BY CASE kind WHEN 'ask' THEN 0 WHEN 'command' THEN 1 WHEN 'ingest' THEN 2 ELSE 3 END,created LIMIT 1`)
      .get(Number(translation), now, now, attemptLimit);
    if (!selected) return;
    const job = db().prepare(`UPDATE jobs SET status='running',attempts=attempts+1,lease=?,expires=?
      WHERE id=? RETURNING *`).get(randomUUID(), now + leaseDuration, selected.id!) as Job;
    event(job.id, "running", { attempt: job.attempts });
    return job;
  });
}

export function renewJob(job: Job) {
  return db().prepare(`UPDATE jobs SET expires=? WHERE id=? AND lease=? AND status='running' AND expires>?`)
    .run(Date.now() + leaseDuration, job.id, job.lease, Date.now()).changes === 1;
}

export function event(id: string, type: string, payload: unknown) {
  db().prepare("INSERT INTO run_events(job_id,type,payload) VALUES (?,?,?)").run(id, type, JSON.stringify(payload));
}

export function assertLease(job: Job) {
  if (!db().prepare(`SELECT 1 FROM jobs WHERE id=? AND lease=? AND status='running' AND expires>?`)
    .get(job.id, job.lease, Date.now())) throw new AppError(409, "任务执行权已失效");
}

export function jobEvent(job: Job, type: string, payload: unknown) {
  transaction(() => {
    assertLease(job);
    event(job.id, type, payload);
  });
}

export function completeJob(job: Job, write: () => unknown) {
  transaction(() => {
    assertLease(job);
    const result = write();
    db().prepare("UPDATE jobs SET status='succeeded',result=?,error=NULL,lease=NULL,expires=NULL WHERE id=?")
      .run(JSON.stringify(result ?? null), job.id);
    event(job.id, "succeeded", result ?? {});
  });
}

function setSourceFailure(job: Pick<Job, "kind" | "input">, message: string, cancelled = false) {
  if (job.kind !== "ingest" && job.kind !== "graph") return;
  const revision = String(JSON.parse(job.input).revisionId);
  if (job.kind === "ingest") {
    db().prepare("UPDATE source_revisions SET status=?,detail=? WHERE id=?")
      .run(cancelled ? "cancelled" : "failed", message, revision);
  } else {
    db().prepare("UPDATE source_revisions SET graph_status=? WHERE id=?")
      .run(cancelled ? "cancelled" : "failed", revision);
  }
}

export function failJob(job: Job, error: string, retry: boolean) {
  transaction(() => {
    assertLease(job);
    const shouldRetry = retry && job.attempts < attemptLimit;
    const backoff = job.kind === "translate" ? 10_000 * 3 ** (job.attempts - 1) : 1500 * job.attempts;
    db().prepare("UPDATE jobs SET status=?,error=?,available=?,lease=NULL,expires=NULL WHERE id=?")
      .run(shouldRetry ? "queued" : "failed", error, Date.now() + backoff, job.id);
    if (!shouldRetry) setSourceFailure(job, error);
    event(job.id, shouldRetry ? "retrying" : "failed", { error });
  });
}

export function cancelJob(id: string) {
  transaction(() => {
    const job = readJob(id);
    if (!job) throw new AppError(404, "任务不存在");
    const result = db().prepare("UPDATE jobs SET status='cancelled',lease=NULL,expires=NULL WHERE id=? AND status IN ('queued','running')").run(id);
    if (result.changes) {
      setSourceFailure(job, "任务已取消", true);
      event(id, "cancelled", {});
    }
  });
}
