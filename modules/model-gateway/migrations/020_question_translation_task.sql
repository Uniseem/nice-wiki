-- 已接入问答的站点从准确档位开始使用提问翻译。
INSERT INTO task_assignments (task_id, tier, override_model_id, version, data_epoch, updated_at)
SELECT 'qa.translate-question', 'accurate', NULL, 1, data_epoch, updated_at
FROM task_assignments WHERE task_id = 'qa.answer';
