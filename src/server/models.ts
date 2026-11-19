import { createOpenAICompatible } from "@ai-sdk/openai-compatible";
import { embedMany, generateText } from "ai";
import { z } from "zod";
import { modelKey } from "./config";
import { AppError } from "./http";

const baseURL = "https://openrouter.ai/api/v1";
export const chatModelId = process.env.NICE_WIKI_CHAT_MODEL || "openai/gpt-4.1-mini";
export const embeddingModelId = process.env.NICE_WIKI_EMBED_MODEL || "openai/text-embedding-3-small";

function key() {
  const value = modelKey();
  if (!value) throw new AppError(503, "请配置 OpenRouter 凭据");
  return value;
}

function provider() {
  return createOpenAICompatible({ name: "openrouter", apiKey: key(), baseURL });
}

export const chatModel = () => provider().chatModel(chatModelId);

export async function embedTexts(values: string[], signal?: AbortSignal) {
  const response = await embedMany({
    model: provider().embeddingModel(embeddingModelId),
    values,
    maxRetries: 1,
    maxParallelCalls: 1,
    abortSignal: signal,
  });
  if (response.embeddings.length !== values.length || response.embeddings.some(
    (entry) => !entry.length || entry.some((value) => !Number.isFinite(value)) ||
      entry.length !== response.embeddings[0].length,
  )) throw new AppError(502, "模型返回了无效向量");
  return response.embeddings;
}

export function vectorBytes(vector: number[]) {
  return Buffer.from(Float32Array.from(vector).buffer);
}

export async function generateJSON<S extends z.ZodType>(system: string, prompt: string, schema: S,
  signal?: AbortSignal, maxOutputTokens = 1800): Promise<z.infer<S>> {
  const result = await generateText({ model: chatModel(), system, prompt, maxOutputTokens,
    temperature: 0, abortSignal: signal, maxRetries: 1 });
  const raw = result.text.trim().replace(/^\x60{3}(?:json)?\s*/i, "").replace(/\s*\x60{3}$/, "");
  try {
    return schema.parse(JSON.parse(raw));
  } catch {
    throw new AppError(502, "模型返回的结构不符合要求");
  }
}

export async function transcribe(audio: Buffer, signal?: AbortSignal) {
  const result = await fetch(baseURL + "/audio/transcriptions", {
    method: "POST",
    headers: { Authorization: "Bearer " + key(), "Content-Type": "application/json" },
    body: JSON.stringify({
      model: process.env.NICE_WIKI_TRANSCRIBE_MODEL || "openai/whisper-large-v3-turbo",
      input_audio: { data: audio.toString("base64"), format: "wav" },
    }),
    signal: signal ? AbortSignal.any([signal, AbortSignal.timeout(90_000)]) : AbortSignal.timeout(90_000),
  });
  if (!result.ok) throw new AppError(502, "语音转写服务返回 " + result.status);
  return z.object({ text: z.string() }).parse(await result.json()).text;
}
