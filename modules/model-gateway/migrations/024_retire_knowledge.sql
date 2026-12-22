-- 知识库模块（PageIndex 章节摘要与全站概括）已移除：删掉它的任务分配。历史调用和账单保留。
DELETE FROM task_assignments WHERE task_id='knowledge.summary';
