-- 后台只保留两个模型：问答模型（accurate 档位）和知识库模型（fast 档位）。
-- 知识库改用 PageIndex，不再需要视觉、向量、重排档位；删掉已下线任务的分配和这些档位。历史调用保留。
DELETE FROM task_assignments WHERE task_id NOT IN ('qa.translate-question','qa.answer','knowledge.summary','localization.document','localization.ui','localization.review','localization.suggest','content.slug','content.seo');
DELETE FROM profiles WHERE tier NOT IN ('fast','accurate');
-- 已接入模型的站点：知识库模型沿用后台快速档位，没有快速档位时先用准确档位的模型。
INSERT INTO profiles (profile_id, version, cost_class, tier, ordered_model_ids_json, maximum_cost_micro_usd, concurrency, daily_limit_cost_micro_usd, data_epoch, updated_at)
SELECT 'background-fast', 1, 'background', 'fast', ordered_model_ids_json, 0, concurrency, 0, data_epoch, updated_at
FROM profiles WHERE cost_class='background' AND tier='accurate'
AND NOT EXISTS (SELECT 1 FROM profiles WHERE cost_class='background' AND tier='fast')
AND NOT EXISTS (SELECT 1 FROM profiles WHERE profile_id='background-fast');
INSERT INTO task_assignments (task_id, tier, override_model_id, version, data_epoch, updated_at)
SELECT 'knowledge.summary', 'fast', NULL, 1, data_epoch, updated_at
FROM task_assignments WHERE task_id = 'qa.answer'
AND NOT EXISTS (SELECT 1 FROM task_assignments WHERE task_id='knowledge.summary');
