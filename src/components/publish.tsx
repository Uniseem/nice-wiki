"use client";

import { useState } from "react";
import { useRouter } from "next/navigation";
import { postJSON } from "./api";

export function Publish({ id, hash, stale }: { id: string; hash: string; stale: boolean }) {
  const router = useRouter();
  const [error, setError] = useState("");
  const [working, setWorking] = useState(false);
  return <div>
    {stale && <p className="error">站点已有新版本。请让 Agent 重新生成变更。</p>}
    {error && <p className="error" role="alert">{error}</p>}
    <button disabled={working || stale} onClick={async () => {
      setWorking(true);
      setError("");
      try {
        await postJSON("/api/admin/changes/" + id + "/publish", { hash });
        router.refresh();
      } catch (error) {
        setError(error instanceof Error ? error.message : "发布失败");
      } finally {
        setWorking(false);
      }
    }}>{working ? "正在发布…" : "确认并发布"}</button>
  </div>;
}
