-- 企业发行版迁移 900006 回滚：ent_derived_from
--
-- 警告：删除本表后，全部派生产物（chunk / 图谱实体 / 关系 / Wiki 页 /
-- 摘要 / 合成内容）都会因「无来源记录」被判定为孤儿产物而 fail-closed，
-- 即检索与问答结果会被清空。这是预期行为——不得以「临时放行」绕过。
--
-- 回滚前建议先落盘派生产物清单，以便重建关系：
--   \copy (SELECT * FROM ent_derived_from) TO 'ent_derived_backup.csv' CSV HEADER

DROP TABLE IF EXISTS ent_derived_from;

DO $$ BEGIN
    RAISE NOTICE '[Enterprise Migration 900006] rollback complete';
END $$;
