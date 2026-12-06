-- 企业发行版迁移 900003 回滚：ent_folders + ent_knowledge_folder_map
--
-- 警告：删除 ent_folders 会丢失文件夹实体结构与继承关系，且**不可重建**
-- （实体 ID 是授权条目与文档归属的外键目标）。
--
-- 安全检查：若仍有有效授权条目指向 folder 资源，拒绝回滚——
-- 否则 ent_acl_entries 会留下指向不存在资源的孤儿条目，
-- 授权判定将静默丢失该层级的 allow/deny（fail-open 风险）。
DO $$
DECLARE
    orphan_count BIGINT;
BEGIN
    SELECT COUNT(*) INTO orphan_count
    FROM ent_acl_entries
    WHERE resource_type = 'folder' AND deleted_at IS NULL;

    IF orphan_count > 0 THEN
        RAISE EXCEPTION
            '[Enterprise 900003] 回滚被拒绝：仍有 % 条有效 ACL 条目指向 folder 资源。请先撤销这些授权。',
            orphan_count;
    END IF;
END $$;

DROP TABLE IF EXISTS ent_knowledge_folder_map;
DROP TABLE IF EXISTS ent_folders;

DO $$ BEGIN
    RAISE NOTICE '[Enterprise Migration 900003] rollback complete';
END $$;
