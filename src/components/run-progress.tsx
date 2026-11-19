"use client";

import { useEffect, useState } from "react";
import { endState, RequestError, requestJSON, type RunState } from "./api";

type Event = { type: string; data: Record<string, unknown> };

export function progressText(type: string, data: Event["data"]) {
  if (type === "progress") return String(data.text ?? "");
  if (type === "running") return Number(data.attempt) > 1 ? "正在恢复任务" : "正在处理";
  if (type === "retrying") return "任务将自动重试";
  if (type === "reconnecting") return "正在重新连接";
  return "";
}

export function useRun(id: string, onEvent: (event: Event) => void) {
  const [eventHandler] = useState(() => ({ handle: onEvent }));
  useEffect(() => { eventHandler.handle = onEvent; }, [eventHandler, onEvent]);
  useEffect(() => {
    if (!id) return;
    const source = new EventSource("/api/runs/" + id + "/events");
    let active = true;
    let checking = false;
    let timer: ReturnType<typeof setTimeout> | undefined;
    function deliver(event: Event) {
      if (!active) return;
      if (endState(event.type)) {
        active = false;
        clearTimeout(timer);
        source.close();
      }
      eventHandler.handle(event);
    }
    source.onmessage = (message) => deliver(JSON.parse(message.data) as Event);
    function check() {
      if (!active || checking) return;
      checking = true;
      void requestJSON<RunState>("/api/runs/" + id).then((run) => {
        if (endState(run.status)) deliver({ type: run.status, data: run.result ?? { error: run.error } });
      }).catch((error: unknown) => {
        if (error instanceof RequestError && [401, 403, 404].includes(error.status)) {
          deliver({ type: "failed", data: { error: error.message } });
        } else deliver({ type: "reconnecting", data: {} });
      }).finally(() => {
        checking = false;
        if (active && source.readyState === EventSource.CLOSED) timer = setTimeout(check, 1800);
      });
    }
    source.onerror = check;
    return () => { active = false; clearTimeout(timer); source.close(); };
  }, [id, eventHandler]);
}
