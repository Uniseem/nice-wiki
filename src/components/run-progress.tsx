"use client";

import { useEffect, useState } from "react";
import { endState, requestJSON, type RunState } from "./api";

type Event = { type: string; data: Record<string, unknown> };

export function useRun(id: string, onEvent: (event: Event) => void) {
  const [eventHandler] = useState(() => ({ handle: onEvent }));
  useEffect(() => { eventHandler.handle = onEvent; }, [eventHandler, onEvent]);
  useEffect(() => {
    if (!id) return;
    const source = new EventSource("/api/runs/" + id + "/events");
    let active = true;
    source.onmessage = (message) => {
      const event = JSON.parse(message.data) as Event;
      if (endState(event.type)) source.close();
      eventHandler.handle(event);
    };
    source.onerror = () => {
      void requestJSON<RunState>("/api/runs/" + id).then((run) => {
        if (!active || !endState(run.status)) return;
        source.close();
        eventHandler.handle({ type: run.status, data: run.result ?? { error: run.error } });
      }).catch(() => undefined);
    };
    return () => { active = false; source.close(); };
  }, [id, eventHandler]);
}
