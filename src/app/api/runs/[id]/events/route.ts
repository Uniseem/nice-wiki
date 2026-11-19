import { db } from "@/server/db";
import { route } from "@/server/http";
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
          const { job, owner } = authorizeRun(request, id);
          const events = db().prepare("SELECT id,type,payload FROM run_events WHERE job_id=? AND id>? ORDER BY id LIMIT 80").all(id, cursor);
          for (const entry of events) {
            if (!owner && entry.type === "succeeded") authorizeRun(request, id);
            cursor = Number(entry.id);
            if (!owner && entry.type === "answer") continue;
            const data = JSON.parse(String(entry.payload));
            if (!owner && entry.type === "tool_result") delete data.items;
            controller.enqueue(encoder.encode("id: " + cursor + "\ndata: " +
              JSON.stringify({ type: entry.type, data }) + "\n\n"));
            lastWrite = Date.now();
          }
          if ((["failed", "succeeded", "cancelled"].includes(job.status) && events.length < 80) ||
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
    "Cache-Control": "no-store, no-transform", "X-Accel-Buffering": "no" } });
});
