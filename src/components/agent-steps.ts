export type AgentStep = {
  id: string;
  tool: string;
  status: "running" | "done" | "failed" | "cancelled";
  count?: number;
  elapsed?: number;
  items?: string[];
};

export const toolLabels: Record<string, string> = {
  rewrite_query: "理解当前问题", search_sources: "搜索原始资料", read_source: "回读原始资料",
  query_graph: "查询知识图谱", search_wiki: "搜索 Wiki", read_page: "阅读 Wiki 页面",
  compose_answer: "整理回答",
};

export function mergeStep(steps: AgentStep[], step: AgentStep) {
  return steps.some((entry) => entry.id === step.id)
    ? steps.map((entry) => entry.id === step.id ? { ...entry, ...step } : entry)
    : [...steps, step];
}

export function finishSteps(steps: AgentStep[], status: AgentStep["status"]) {
  return steps.map((step) => step.status === "running" ? { ...step, status } : step);
}
