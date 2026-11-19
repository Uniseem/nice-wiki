export class RequestError extends Error {
  constructor(message: string, readonly status: number) {
    super(message);
  }
}

export async function requestJSON<T = Record<string, unknown>>(url: string, init?: RequestInit): Promise<T> {
  const result = await fetch(url, { cache: "no-store", ...init });
  const data = await result.json().catch(() => ({}));
  if (!result.ok) throw new RequestError(data.error || "请求失败（" + result.status + "）", result.status);
  return data as T;
}

export function postJSON<T>(url: string, body: unknown, method = "POST", headers?: HeadersInit) {
  return requestJSON<T>(url, { method, headers: { "Content-Type": "application/json", ...headers }, body: JSON.stringify(body) });
}

export type RunState = { status: string; result: Record<string, unknown> | null; error: string | null };

export const endState = (status: string) => ["succeeded", "failed", "cancelled"].includes(status);
