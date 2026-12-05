-- 企业发行版迁移 900002 回滚
--
-- 警告：删除 folders 会丢失文件夹实体结构与继承关系。
-- 迁移前须确认 knowledges.folder_id 已清空（否则文档将失去归属）。

-- 安全检查：若仍有文档引用 folder_id，拒绝回滚
DO $$
DECLARE
    orphan_count BIGINT;
BEGIN
    SELECT COUNT(*) INTO orphan_count
    FROM knowledges
    WHERE folder_id IS NOT NULL AND deleted_at IS NULL;

    IF orphan_count > 0 THEN
        RAISE EXCEPTION
            '[Enterprise 900002] 回滚被拒绝：仍有 % 篇文档引用 folder_id。请先执行 scripts/migrate-folders.go --rollback 清空引用。',
            orphan_count;
    END IF;
END $$;

DROP TABLE IF EXISTS derived_from;
DROP TABLE IF EXISTS folders;

DO $$ BEGIN
    RAISE NOTICE '[Enterprise Migration 900002] rollback complete';
END $$;
