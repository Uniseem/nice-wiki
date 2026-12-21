"""nice-wiki 调用 PageIndex（VectifyAI/PageIndex，MIT）为一篇 Markdown 建章节树。

标准输入是一个 JSON 对象：
  {"markdown": "...", "summary": true, "summaryTokens": 200}
标准输出是 PageIndex md_to_tree 的结果 JSON。

模型调用由 PageIndex 内部的 LiteLLM 发出，地址和令牌由调用方通过 OPENAI_BASE_URL、
OPENAI_API_KEY 指向 nice-wiki 模型网关的本机兼容入口；这里不接触任何供应方密钥。
"""

import asyncio
import json
import os
import sys
import tempfile


def main() -> int:
    request = json.load(sys.stdin)
    markdown = request.get("markdown") or ""
    summary = bool(request.get("summary"))
    summary_tokens = int(request.get("summaryTokens") or 200)
    # 进程从空目录启动，避免 PageIndex 读到工作目录里的 .env。
    os.chdir(tempfile.gettempdir())
    from pageindex.page_index_md import md_to_tree

    with tempfile.NamedTemporaryFile("w", suffix=".md", encoding="utf-8", delete=False) as file:
        file.write(markdown)
        path = file.name
    try:
        # PageIndex 在建树过程中会往标准输出打印进度，结果单独写到真正的标准输出。
        real_stdout = sys.stdout
        sys.stdout = sys.stderr
        result = asyncio.run(md_to_tree(
            path,
            if_add_node_summary="yes" if summary else "no",
            summary_token_threshold=summary_tokens,
            if_add_node_text="yes",
            if_add_node_id="yes",
            model="openai/nice-wiki-knowledge",
        ))
        sys.stdout = real_stdout
    finally:
        os.unlink(path)
    json.dump(result, sys.stdout, ensure_ascii=False)
    return 0


if __name__ == "__main__":
    sys.exit(main())
