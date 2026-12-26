#!/usr/bin/env python3
"""本机假供应方（只用于本地联调，不花钱、不连外网）：OpenAI 兼容 chat / embeddings / rerank，以及 OpenRouter 的 Decisions 接口（/alpha/decisions），
默认监听 127.0.0.1:9911（NW_FAKE_PORT 可改）。用法：python3 scripts/dev_fake_provider.py；再用 scripts/dev_ai_setup.py 把它配进模型接入。"""
import hashlib, json, sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

DIM = 8

def vec(text):
    h = hashlib.sha256(text.encode()).digest()
    v = [(b - 128) / 128 for b in h[:DIM]]
    n = sum(x * x for x in v) ** 0.5 or 1
    return [x / n for x in v]

import re, uuid
def tr(text):
    if re.search(r"<i\d+>", text):
        return re.sub(r"(<i\d+>)(.*?)(</i\d+>)", lambda m: m.group(1) + "(EN) " + m.group(2) + m.group(3), text)
    return "(EN) " + text

def reply_text(messages, last):
    system = " ".join(m["content"] for m in messages if m["role"] == "system" and isinstance(m["content"], str))
    if '"items"' in system and "chunkId" in system:
        try:
            batch = json.loads(last)
            ids = [c.get("chunkId") or c.get("id") for c in (batch if isinstance(batch, list) else batch.get("chunks", batch.get("items", [])))]
            return json.dumps({"items": [{"chunkId": i, "prefix": "（假背景）"} for i in ids]}, ensure_ascii=False)
        except Exception as e:
            return "{}"
    if "URL 路径名" in system:
        return "fake-" + hashlib.sha256(last.encode()).hexdigest()[:6]
    if "搜索摘要" in system:
        try:
            return "（假摘要）" + json.loads(last)["title"]
        except Exception:
            return ""
    if "任务：翻译访客提问" in system:
        question = json.loads(last)["question"]
        if "语言代码 zh-Hans" in system:
            question = {
                "What does this page cover?": "这一页讲了什么？",
                "And what about its limits?": "那它有哪些限制？",
            }.get(question, question)
        return json.dumps({"question": question}, ensure_ascii=False)
    if "任务：翻译推荐问答" in system:
        language = re.search(r"目标语言为 ([A-Za-z0-9-]+)", system).group(1)
        payload = json.loads(last)
        return json.dumps({k: f"({language}) {v}" if v else "" for k, v in payload.items()}, ensure_ascii=False)
    if "任务：为文档站挑出访客最可能问的问题" in system:
        try:
            payload = json.loads(last)
            return json.dumps({"items": [{"question": title + "怎么用？", "source": title} for title in payload["documents"][:payload["count"]]]}, ensure_ascii=False)
        except Exception:
            return "{}"
    if "从下一条消息的文档资料提炼导航卡片" in system:
        try:
            title = json.loads(last)["title"]
            return json.dumps({"title": title, "summary": title, "topics": [title], "questions": []}, ensure_ascii=False)
        except Exception:
            return "{}"
    if "into English for an internal classifier" in system:
        return "(EN) " + last
    if "分析资料边界内的问题" in system:
        try:
            q = json.loads(last)["question"]
            return json.dumps({"canonicalQuestion": q, "englishQuestion": "(EN) " + q, "complete": True, "cacheEligible": True, "resolvedReferences": True, "subqueries": [q], "classification": "simple", "risk": "normal", "currentPageDependent": False, "privateContextDependent": False}, ensure_ascii=False)
        except Exception:
            return "{}"
    if "界面用语" in system:
        try:
            payload = json.loads(last)
            return json.dumps({"items": [{"key": i["key"], "value": "[UI] " + i["value"]} for i in payload["items"]]}, ensure_ascii=False)
        except Exception:
            return "{}"
    if '"segments"' in system:
        payload = json.loads(last)
        return json.dumps({"units": [{"unitId": unit["unitId"], "segments": [tr(text) for text in unit["segments"]]} for unit in payload["units"]]}, ensure_ascii=False)
    if "targetText" in system:
        try:
            payload = json.loads(last)
            return json.dumps({"units": [{"unitId": u["unitId"], "targetText": tr(u["text"])} for u in payload["units"]]}, ensure_ascii=False)
        except Exception:
            return "{}"
    return "（假回答）" + last[:200]

def reply_agent(body):
    """确定性的只读工具联调（适配原生 pi 沙盒的 ls/find/grep/read 工具）：
    先列目录、读 README.md、再读命中文档，提取 <!-- cite:citation.<id> --> 后带引用回答；多轮追问沿用历史引用。"""
    messages = body.get("messages", [])
    tool_msgs = [m for m in messages if m.get("role") == "tool"]
    user_msgs = [m for m in messages if m.get("role") == "user"]
    all_tool_text = "\n".join(
        m.get("content", "") if isinstance(m.get("content"), str) else json.dumps(m.get("content"), ensure_ascii=False)
        for m in tool_msgs
    )
    cites = re.findall(r"<!--\s*cite:(citation\.[0-9a-fA-F]+)\s*-->", all_tool_text)
    if body.get("tool_choice") == "none" or (len(user_msgs) >= 2 and cites):
        if cites:
            return f"（假回答）基于已读文档，补充说明如下 [[{cites[0]}]]。", []
        return "（假回答）本次没有取得可引用的正文。", []
    if not tool_msgs:
        return "", [{"id": "call-fake-" + uuid.uuid4().hex, "type": "function", "function": {"name": "ls", "arguments": json.dumps({"path": "."})}}]
    if len(tool_msgs) == 1:
        return "", [{"id": "call-fake-" + uuid.uuid4().hex, "type": "function", "function": {"name": "read", "arguments": json.dumps({"path": "README.md"})}}]
    if len(tool_msgs) == 2 and not cites:
        last_tool = str(tool_msgs[-1].get("content", ""))
        matched = re.search(r"\(([^)]+\.md)\)", last_tool)
        if matched:
            return "", [{"id": "call-fake-" + uuid.uuid4().hex, "type": "function", "function": {"name": "read", "arguments": json.dumps({"path": matched.group(1)})}}]
    if cites:
        return f"（假回答）根据已发布文档内容作答 [[{cites[0]}]]。", []
    return "（假回答）文档目录里没有找到可引用的正文。", []

def decide(body):
    """假决策：单选题选在状态里出现次数最多的选项（都没出现就选保守选项或第一个）；是非题默认 0.9，状态里带 fake-no 时 0.1；打分题取第一级。"""
    state = json.dumps(body.get("state"), ensure_ascii=False).lower()
    answers = {}
    for qid, q in body.get("questions", {}).items():
        if q["type"] == "noul":
            answers[qid] = {"type": "noul", "noul": 0.1 if "fake-no" in state else 0.9}
        elif q["type"] == "choice":
            options = list(q["criteria"].keys())
            # 选项都没在状态里出现时，优先选“正常 / 文档问题 / 复杂”这类保守选项，测试时在问题里写选项名就能选中它。
            safe = [o for o in ("normal", "docs", "complex") if o in options]
            pick = max(options, key=lambda o: (state.count(o.lower()), o in safe, -options.index(o)))
            answers[qid] = {"type": "choice", "choice": pick, "confidence": 0.8, "probabilities": {o: (0.9 if o == pick else round(0.1 / max(1, len(options) - 1), 4)) for o in options}}
        else:
            levels = q["criteria"]
            answers[qid] = {"type": "score", "score": 0.0, "confidence": 0.8, "legend": {str(i): l for i, l in enumerate(levels)}, "probabilities": {str(i): (1.0 if i == 0 else 0.0) for i in range(len(levels))}}
    return {"id": "gen-dec-fake-" + uuid.uuid4().hex, "model": body.get("model", "fake") + "-fake", "provider": "Fake", "answers": answers, "usage": {"input_tokens": len(state) // 4 + 1, "output_tokens": len(answers)}}

class H(BaseHTTPRequestHandler):
    def log_message(self, fmt, *a):
        sys.stderr.write("%s %s\n" % (self.command, self.path))

    def reply(self, code, obj):
        raw = json.dumps(obj).encode()
        self.send_response(code); self.send_header("Content-Type", "application/json"); self.send_header("Content-Length", str(len(raw))); self.end_headers(); self.wfile.write(raw)

    def do_GET(self):
        if self.path.endswith("/models"):
            return self.reply(200, {"object": "list", "data": [{"id": "fake-chatm", "object": "model"}]})
        return self.reply(404, {"error": "not found"})

    def do_POST(self):
        try:
            self._post()
        except Exception:
            import traceback; traceback.print_exc(); sys.stderr.flush()
            raise

    def _post(self):
        body = json.loads(self.rfile.read(int(self.headers.get("Content-Length", "0"))) or b"{}")
        if self.path.endswith("/alpha/decisions"):
            return self.reply(200, decide(body))
        if self.path.endswith("/embeddings"):
            inputs = body["input"] if isinstance(body["input"], list) else [body["input"]]
            data = [{"object": "embedding", "index": i, "embedding": vec(t)} for i, t in enumerate(inputs)]
            return self.reply(200, {"object": "list", "data": data, "model": body.get("model", "fake"), "usage": {"prompt_tokens": sum(len(t) for t in inputs) // 4 + 1, "total_tokens": sum(len(t) for t in inputs) // 4 + 1}})
        if self.path.endswith("/chat/completions"):
            messages = body.get("messages", [])
            last = messages[-1]["content"] if messages else ""
            if isinstance(last, list):
                last = " ".join(p.get("text", "") for p in last)
            text, calls = reply_agent(body) if body.get("tools") else (reply_text(messages, last), [])
            response_id = "fake-" + uuid.uuid4().hex
            if body.get("stream"):
                self.send_response(200); self.send_header("Content-Type", "text/event-stream"); self.end_headers()
                for index, call in enumerate(calls):
                    arguments = call["function"]["arguments"]
                    middle = max(1, len(arguments) // 2)
                    for part, piece in enumerate((arguments[:middle], arguments[middle:])):
                        delta = {"index": index, "function": {"arguments": piece}}
                        if part == 0:
                            delta.update(id=call["id"], type="function")
                            delta["function"]["name"] = call["function"]["name"]
                        self.wfile.write(("data: " + json.dumps({"id": response_id, "choices": [{"index": 0, "delta": {"tool_calls": [delta]}}]}) + "\n\n").encode()); self.wfile.flush()
                for piece in [text[i:i + 8] for i in range(0, len(text), 8)]:
                    self.wfile.write(("data: " + json.dumps({"id": response_id, "object": "chat.completion.chunk", "choices": [{"index": 0, "delta": {"content": piece}}]}) + "\n\n").encode()); self.wfile.flush()
                self.wfile.write(("data: " + json.dumps({"id": response_id, "object": "chat.completion.chunk", "choices": [{"index": 0, "delta": {}, "finish_reason": "tool_calls" if calls else "stop"}], "usage": {"prompt_tokens": 50, "completion_tokens": 20, "total_tokens": 70}}) + "\n\ndata: [DONE]\n\n").encode()); return
            message = {"role": "assistant", "content": text}
            if calls: message["tool_calls"] = calls
            return self.reply(200, {"id": response_id, "object": "chat.completion", "model": body.get("model", "fake"), "choices": [{"index": 0, "message": message, "finish_reason": "tool_calls" if calls else "stop"}], "usage": {"prompt_tokens": 50, "completion_tokens": 20, "total_tokens": 70}})
        if self.path.endswith("/rerank"):
            docs = body.get("documents", [])
            return self.reply(200, {"results": [{"index": i, "relevance_score": 1 - i / (len(docs) + 1)} for i in range(len(docs))]})
        self.reply(404, {"error": "not found"})

import os
if __name__ == "__main__":
    ThreadingHTTPServer(("127.0.0.1", int(os.environ.get("NW_FAKE_PORT", "9911"))), H).serve_forever()
