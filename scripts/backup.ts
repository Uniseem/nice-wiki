import { createHash } from "node:crypto";
import { copyFile, mkdir, readFile, rename, rm, stat, writeFile } from "node:fs/promises";
import { basename, dirname, join, resolve } from "node:path";
import { backup, DatabaseSync } from "node:sqlite";
import { blobDirectory, dataDirectory } from "../src/server/config";
import { db } from "../src/server/db";

async function absent(path: string) {
  if (await stat(path).catch(() => null)) throw new Error("目标路径已存在：" + path);
}

async function writeSnapshot(destination: string, operation: (staging: string) => Promise<void>) {
  await absent(destination);
  await mkdir(dirname(destination), { recursive: true, mode: 0o700 });
  const staging = join(dirname(destination), "." + basename(destination) + "-" + process.pid);
  await mkdir(staging, { mode: 0o700 });
  try {
    await operation(staging);
    await absent(destination);
    await rename(staging, destination);
  } finally {
    await rm(staging, { recursive: true, force: true });
  }
}

function rows(snapshot: string) {
  const file = new DatabaseSync(snapshot, { readOnly: true, timeout: 5000 });
  try {
    if (file.prepare("PRAGMA quick_check").get()?.quick_check !== "ok") throw new Error("数据库快照校验失败");
    return file.prepare("SELECT hash,size FROM blobs ORDER BY hash").all()
      .map((row) => ({ hash: String(row.hash), size: Number(row.size) }));
  } finally {
    file.close();
  }
}

async function copyBlobs(from: string, to: string, objects: { hash: string; size: number }[]) {
  await mkdir(to, { mode: 0o700 });
  for (const { hash, size } of objects) {
    if (!/^[0-9a-f]{64}$/.test(hash)) throw new Error("快照含无效的文件引用");
    const directory = join(to, hash.slice(0, 2));
    const bytes = await readFile(join(from, hash.slice(0, 2), hash));
    if (bytes.length !== size || createHash("sha256").update(bytes).digest("hex") !== hash) {
      throw new Error("原始附件校验失败：" + hash);
    }
    await mkdir(directory, { recursive: true, mode: 0o700 });
    await writeFile(join(directory, hash), bytes, { mode: 0o600, flag: "wx" });
  }
}

const args = process.argv.slice(2);
const restore = args[0] === "--restore";
const supplied = args[restore ? 1 : 0];
if (!supplied) throw new Error("请提供快照目录");
const path = resolve(supplied);
if (restore) {
  const destination = dataDirectory;
  const snapshot = join(path, "wiki.sqlite");
  const objects = rows(snapshot);
  await writeSnapshot(destination, async (staging) => {
    await copyFile(snapshot, join(staging, "wiki.sqlite"));
    await copyBlobs(join(path, "blobs"), join(staging, "blobs"), objects);
  });
  console.log("已恢复快照到", destination, "附件", objects.length);
} else {
  await writeSnapshot(path, async (staging) => {
    const snapshot = join(staging, "wiki.sqlite");
    await backup(db(), snapshot, { rate: 64 });
    const objects = rows(snapshot);
    await copyBlobs(blobDirectory, join(staging, "blobs"), objects);
    await writeFile(join(staging, "manifest.json"), JSON.stringify({ format: 1, created: new Date().toISOString(),
      files: objects.length }, null, 2) + "\n", { mode: 0o600 });
    console.log("已校验的附件", objects.length);
  });
  console.log("已保存快照到", path);
}
