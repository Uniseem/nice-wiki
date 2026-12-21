-- 知识库改用 PageIndex 后不再派发 knowledge.build / knowledge.extract；未结束的旧任务直接取消，不再等待领取或恢复。
DELETE FROM leases WHERE job_id IN (SELECT job_id FROM jobs WHERE owner='knowledge' AND type IN ('knowledge.build','knowledge.extract') AND state NOT IN ('succeeded','cancelled','dead-letter'));
DELETE FROM job_orphans WHERE job_id IN (SELECT job_id FROM jobs WHERE owner='knowledge' AND type IN ('knowledge.build','knowledge.extract') AND state NOT IN ('succeeded','cancelled','dead-letter'));
UPDATE jobs SET state='cancelled', cancel_requested=1, revision=revision+1, updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now')
WHERE owner='knowledge' AND type IN ('knowledge.build','knowledge.extract') AND state NOT IN ('succeeded','cancelled','dead-letter');
