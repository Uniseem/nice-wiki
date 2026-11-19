import { hash, verify } from "@node-rs/argon2";
import { createHash, randomBytes, timingSafeEqual } from "node:crypto";
import { bindHost, configuredOrigin } from "./config";
import { db, transaction } from "./db";
import { AppError } from "./http";

export const sessionCookie = "nice_wiki_session";
const sessionLength = 14 * 24 * 60 * 60;

export const secureHash = (value: string) => createHash("sha256").update(value).digest("hex");

export const isInitialized = () => Boolean(db().prepare("SELECT id FROM owner").get());

export function setupTokenRequired() {
  return Boolean(process.env.NICE_WIKI_SETUP_TOKEN) ||
    !["localhost", "127.0.0.1", "::1"].includes(bindHost) ||
    Boolean(configuredOrigin && !["localhost", "127.0.0.1", "[::1]"].includes(new URL(configuredOrigin).hostname));
}

function issueSession() {
  const token = randomBytes(32).toString("base64url");
  db().prepare("INSERT INTO sessions VALUES (?,?)").run(secureHash(token), Date.now() + sessionLength * 1000);
  return token;
}

export async function setup(password: string, token: string) {
  if (isInitialized()) throw new AppError(409, "站点已经初始化");
  if (setupTokenRequired()) {
    const expected = process.env.NICE_WIKI_SETUP_TOKEN;
    if (!expected || !timingSafeEqual(Buffer.from(secureHash(expected)), Buffer.from(secureHash(token)))) {
      throw new AppError(403, "初始化凭证无效");
    }
  }
  const digest = await hash(password, { memoryCost: 19456, timeCost: 2, parallelism: 1 });
  return transaction(() => {
    if (isInitialized()) throw new AppError(409, "站点已经初始化");
    db().prepare("INSERT INTO owner VALUES (1,?)").run(digest);
    return issueSession();
  });
}

export async function login(password: string) {
  const owner = db().prepare("SELECT password_hash FROM owner").get();
  if (!owner) throw new AppError(409, "请先初始化站点");
  transaction(() => {
    const now = Date.now();
    db().prepare("DELETE FROM login_attempts WHERE at < ?").run(now - 60_000);
    if (Number(db().prepare("SELECT count(*) AS count FROM login_attempts").get()!.count) >= 12) {
      throw new AppError(429, "尝试过多，请稍后再试");
    }
    db().prepare("INSERT INTO login_attempts VALUES (?)").run(now);
  });
  if (!await verify(String(owner.password_hash), password)) throw new AppError(401, "密码错误");
  return transaction(() => {
    db().exec("DELETE FROM login_attempts");
    db().prepare("DELETE FROM sessions WHERE expires <= ?").run(Date.now());
    return issueSession();
  });
}

export function sessionToken(request: Request) {
  return request.headers.get("cookie")?.match(/(?:^|;\s*)nice_wiki_session=([A-Za-z0-9_-]+)/)?.[1];
}

export function hasSession(token?: string) {
  return Boolean(token && db().prepare("SELECT 1 FROM sessions WHERE hash=? AND expires>?")
    .get(secureHash(token), Date.now()));
}

export function requireOwner(request: Request) {
  if (!hasSession(sessionToken(request))) throw new AppError(401, "请先登录");
}

export function revokeSession(token?: string) {
  if (token) db().prepare("DELETE FROM sessions WHERE hash=?").run(secureHash(token));
}

export function cookieHeader(request: Request, token?: string) {
  const secure = new URL(configuredOrigin || request.url).protocol === "https:";
  return sessionCookie + "=" + (token ?? "") + "; Path=/; HttpOnly; SameSite=Strict; Max-Age=" +
    (token ? sessionLength : 0) + (secure ? "; Secure" : "");
}
