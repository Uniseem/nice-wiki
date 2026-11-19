import { db } from "@/server/db";
import { route } from "@/server/http";
import { readJob } from "@/server/jobs";
import { authorizeRun } from "@/server/request-scope";

export const dynamic = "force-dynamic";

export const GET = route(async (request, context: { params: Promise<{ id: string }> }) => {
  const { id } = await context.params;
  authorizeRun(request, id);
  const raw = request.headers.get("last-event-id") || new URL(request.url).searchParams.get("after") || "0";
  let cursor = /^\d{1,15}$/.test(raw) ? Number(raw) : 0;
  const encoder = new TextEncoder();
  let timer: ReturnType<typeof setTimeout>;
  let closed = false;
  let end: () => void;
  const stream = new ReadableStream<Uint8Array>({
    start(controller) {
      end = () => {
        if (closed) return;
        clearTimeout(timer);
        closed = true;
        request.signal.removeEventListener("abort", end);
        controller.close();
      };
      request.signal.addEventListener("abort", end, { once: true });
      const started = Date.now();
      let lastWrite = started;
      function push() {
        if (closed) return;
        try {
          authorizeRun(request, id);
          const events = db().prepare("SELECT id,type,payload FROM run_events WHERE job_id=? AND id>? ORDER BY id LIMIT 80").all(id, cursor);
          for (const entry of events) {
            cursor = Number(entry.id);
            controller.enqueue(encoder.encode("id: " + cursor + "\ndata: " +
              JSON.stringify({ type: entry.type, data: JSON.parse(String(entry.payload)) }) + "\n\n"));
            lastWrite = Date.now();
          }
          const status = readJob(id)?.status;
          if ((status && ["failed", "succeeded", "cancelled"].includes(status) && events.length < 80) ||
            request.signal.aborted || Date.now() - started > 600_000) return end();
          if (Date.now() - lastWrite > 12_000) {
            lastWrite = Date.now();
            controller.enqueue(encoder.encode(": ping\n\n"));
          }
          timer = setTimeout(push, 280);
        } catch {
          end();
        }
      }
      push();
    },
    cancel() {
      clearTimeout(timer);
      closed = true;
      request.signal.removeEventListener("abort", end);
    },
  });
  return new Response(stream, { headers: { "Content-Type": "text/event-stream; charset=utf-8",
    "Cache-Control": "no-cache, no-transform", "X-Accel-Buffering": "no" } });
});
