-- 企业发行版迁移 900004 回滚：用户组、成员与闭包
--
-- 警告：删除 ent_groups 会使全部 subject_type = 'group' 的 ACL 条目
-- 指向不存在的主体，授权判定会因主体展开失败而 fail-closed。
-- 回滚前必须先撤销所有 group 主体的授权条目。
DO $$
DECLARE
    orphan_count BIGINT;
BEGIN
    SELECT COUNT(*) INTO orphan_count
    FROM ent_acl_entries
    WHERE subject_type = 'group' AND deleted_at IS NULL;

    IF orphan_count > 0 THEN
        RAISE EXCEPTION
            '[Enterprise 900004] 回滚被拒绝：仍有 % 条有效 ACL 条目以 group 为主体。请先撤销这些授权。',
            orphan_count;
    END IF;
END $$;

-- 顺序：闭包 → 成员 → 组（闭包与成员都引用组）。
DROP TABLE IF EXISTS ent_group_closure;
DROP TABLE IF EXISTS ent_group_members;
DROP TABLE IF EXISTS ent_groups;

DO $$ BEGIN
    RAISE NOTICE '[Enterprise Migration 900004] rollback complete';
END $$;
