-- 企业发行版迁移 900005 回滚：ent_revisions
--
-- 警告：删除本表会丢失全部版本历史与发布状态。
-- 回滚前必须先把 ent_knowledge_meta.published_revision_id 清空，
-- 否则该列会留下指向不存在版本的悬空引用。
DO $$
DECLARE
    dangling_count BIGINT;
BEGIN
    SELECT COUNT(*) INTO dangling_count
    FROM ent_knowledge_meta
    WHERE published_revision_id <> '' AND deleted_at IS NULL;

    IF dangling_count > 0 THEN
        RAISE EXCEPTION
            '[Enterprise 900005] 回滚被拒绝：仍有 % 篇文档引用 published_revision_id。请先清空该列。',
            dangling_count;
    END IF;
END $$;

DROP TABLE IF EXISTS ent_revisions;

DO $$ BEGIN
    RAISE NOTICE '[Enterprise Migration 900005] rollback complete';
END $$;
