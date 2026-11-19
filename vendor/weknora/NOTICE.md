# WeKnora 源码来源

上游为 Tencent/WeKnora 的提交 [53ce747b5ca4c5b1b8e001a3d93769fd331eada8](https://github.com/Tencent/WeKnora/tree/53ce747b5ca4c5b1b8e001a3d93769fd331eada8)。完整的上游声明见 [LICENSE](LICENSE)。

- 本目录下 \`docreader/\` 中的文件对应上游同名路径。本地启动与输出适配见 [scripts/parse_document.py](../../scripts/parse_document.py)。
- \`test/\` 中的样例来自上游 \`docreader/tests/\`。
- \`prompts/graph_extraction.yaml\` 来自上游 \`config/prompt_templates/graph_extraction.yaml\`。
- 分块、排序、图谱回读和引用逻辑的移植来源见 [WeKnora 复用清单](../../docs/weknora-reuse.md)。
