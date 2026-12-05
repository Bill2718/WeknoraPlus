-- 企业发行版迁移 900001 回滚
--
-- 回滚顺序与创建顺序相反。注意：
--   1. 删除 acl_entries / acl_versions 会丢失全部授权配置，回滚前须确认
--   2. knowledges.creator_id 删除会丢失文档所有权信息
--   3. embeddings 索引删除不影响数据

DROP INDEX CONCURRENTLY IF EXISTS idx_embeddings_kb_knowledge;

DROP INDEX IF EXISTS idx_knowledges_folder_id;
DROP INDEX IF EXISTS idx_knowledges_creator;

ALTER TABLE knowledges DROP COLUMN IF EXISTS security_level;
ALTER TABLE knowledges DROP COLUMN IF EXISTS folder_id;
ALTER TABLE knowledges DROP COLUMN IF EXISTS creator_id;

DROP TABLE IF EXISTS acl_versions;
DROP TABLE IF EXISTS acl_entries;

DO $$ BEGIN
    RAISE NOTICE '[Enterprise Migration 900001] rollback complete';
END $$;
