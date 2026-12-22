-- schemaVersion 10：问答改跑原生 pi。每个会话保存 pi 导出的会话记录（压缩过的就是压缩后的视图），下一轮原样恢复。
-- 旧的逐轮工具记录与 PageIndex 工具不兼容，旧会话从下一轮起重新开始 pi 会话。
ALTER TABLE conversations ADD COLUMN pi_session_json BLOB;
UPDATE messages SET agent_messages_json=NULL;
PRAGMA user_version=10;
