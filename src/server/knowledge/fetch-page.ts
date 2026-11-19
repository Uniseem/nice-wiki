import { lookup } from "node:dns/promises";
import { request as httpRequest } from "node:http";
import { request as httpsRequest } from "node:https";
import { BlockList, isIP } from "node:net";
import { AppError } from "../http";

const excluded = new BlockList();
for (const [address, prefix] of [
  ["0.0.0.0", 8], ["10.0.0.0", 8], ["100.64.0.0", 10], ["127.0.0.0", 8],
  ["169.254.0.0", 16], ["172.16.0.0", 12], ["192.0.0.0", 24], ["192.0.2.0", 24],
  ["192.168.0.0", 16], ["198.18.0.0", 15], ["198.51.100.0", 24], ["203.0.113.0", 24], ["224.0.0.0", 3],
] as const) excluded.addSubnet(address, prefix, "ipv4");
for (const [address, prefix] of [
  ["2001::", 32], ["2001:db8::", 32], ["2002::", 16],
] as const) excluded.addSubnet(address, prefix, "ipv6");
const globalV6 = new BlockList();
globalV6.addSubnet("2000::", 3, "ipv6");
const synthetic = new BlockList();
synthetic.addSubnet("198.18.0.0", 15, "ipv4");

async function resolvePageHost(hostname: string, signal: AbortSignal) {
  const addresses = await lookup(hostname, { all: true });
  if (process.env.NICE_WIKI_DOH_ON_FAKE_IP === "0" || isIP(hostname) || !addresses.length ||
    !addresses.every(({ address, family }) => family === 4 && synthetic.check(address))) return addresses;
  for (const [type, record, family] of [["A", 1, 4], ["AAAA", 28, 6]] as const) {
    const endpoint = new URL("https://1.1.1.1/dns-query");
    endpoint.search = new URLSearchParams({ name: hostname, type }).toString();
    const response = await fetch(endpoint, { headers: { accept: "application/dns-json" }, redirect: "error",
      signal: AbortSignal.any([signal, AbortSignal.timeout(4000)]) });
    if (!response.ok) break;
    const { Answer } = await response.json();
    const resolved = (Array.isArray(Answer) ? Answer : []).flatMap((row) =>
      row.type === record && typeof row.data === "string" && isIP(row.data) === family ? [{ address: row.data as string, family }] : []);
    if (resolved.length) return resolved;
  }
  return addresses;
}

export async function fetchPage(raw: string, signal: AbortSignal) {
  let current = new URL(raw);
  for (let hops = 0; hops < 5; hops++) {
    if (!["https:", "http:"].includes(current.protocol) || current.username || current.password ||
      (current.port && !["80", "443"].includes(current.port))) throw new AppError(400, "网址必须是公开的 HTTP 地址");
    const hostname = current.hostname.replace(/^\[|\]$/g, "");
    const addresses = await resolvePageHost(hostname, signal);
    if (!addresses.length || addresses.some(({ address, family }) => family === 4
      ? excluded.check(address)
      : excluded.check(address, "ipv6") || !globalV6.check(address, "ipv6"))) {
      throw new AppError(400, "网址未解析为公开地址");
    }
    const response = await getAddress(current, addresses[0].address, hostname, signal);
    const location = response.headers.location;
    if (response.status >= 300 && response.status < 400 && typeof location === "string") {
      current = new URL(location, current);
      continue;
    }
    if (response.status < 200 || response.status >= 300) throw new AppError(502, "网页返回 " + response.status);
    return { url: current.href, body: response.body, contentType: String(response.headers["content-type"] || "text/html") };
  }
  throw new AppError(400, "网页跳转次数过多");
}

function getAddress(url: URL, address: string, hostname: string, signal: AbortSignal) {
  return new Promise<{ status: number; headers: Record<string, unknown>; body: Buffer }>((resolve, reject) => {
    const secure = url.protocol === "https:";
    const call = (secure ? httpsRequest : httpRequest)({
      hostname: address, port: url.port || (secure ? 443 : 80), servername: hostname, path: url.pathname + url.search,
      agent: false, signal: AbortSignal.any([signal, AbortSignal.timeout(20_000)]),
      headers: { Host: url.host, Accept: "text/html, text/plain, application/xhtml+xml", "User-Agent": "nice-wiki/0.1" },
    }, (message) => {
      const status = message.statusCode || 500;
      if (status >= 300 && status < 400) {
        message.destroy();
        resolve({ status, headers: message.headers, body: Buffer.alloc(0) });
        return;
      }
      const parts: Buffer[] = [];
      let count = 0;
      message.on("data", (data: Buffer) => {
        count += data.length;
        if (count > 8 * 1024 * 1024) call.destroy(new AppError(413, "网页超过导入上限"));
        else parts.push(data);
      });
      message.on("error", reject);
      message.on("end", () => resolve({ status, headers: message.headers, body: Buffer.concat(parts) }));
    });
    call.on("error", reject);
    call.end();
  });
}
