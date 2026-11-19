import { z } from "zod";
import { configuredOrigin } from "./config";

export class AppError extends Error {
  constructor(public readonly status: number, message: string) {
    super(message);
  }
}

export function safeMessage(error: unknown) {
  return error instanceof AppError ? error.message :
    error instanceof z.ZodError ? "输入格式不正确" : "处理失败，请重试或查看本机日志";
}

export function checkOrigin(request: Request) {
  const origin = request.headers.get("origin");
  const url = new URL(request.url);
  const host = request.headers.get("host");
  const allowed = configuredOrigin ? new URL(configuredOrigin).origin :
    host ? url.protocol + "//" + host.toLowerCase() : url.origin;
  if ((origin && origin !== allowed) || request.headers.get("sec-fetch-site") === "cross-site") {
    throw new AppError(403, "请求来源无效");
  }
}

export async function jsonInput<T extends z.ZodType>(request: Request, schema: T): Promise<z.infer<T>> {
  const text = await request.text();
  if (text.length > 2_000_000) throw new AppError(413, "请求过大");
  try {
    return schema.parse(JSON.parse(text));
  } catch {
    throw new AppError(400, "输入格式不正确");
  }
}

export function route<T extends unknown[]>(handler: (request: Request, ...args: T) => Response | Promise<Response>) {
  return async (request: Request, ...args: T) => {
    try {
      if (!["GET", "HEAD", "OPTIONS"].includes(request.method)) checkOrigin(request);
      return await handler(request, ...args);
    } catch (error) {
      if (!(error instanceof AppError || error instanceof z.ZodError)) {
        console.error("API 处理失败", error instanceof Error ? error.name : "Unknown");
      }
      return Response.json({ error: safeMessage(error) }, {
        status: error instanceof AppError ? error.status : error instanceof z.ZodError ? 400 : 500,
      });
    }
  };
}
