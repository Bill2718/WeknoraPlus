-- 企业发行版迁移 900002 回滚：ent_acl_entries
--
-- 警告：删除本表会丢失全部授权配置，且**不可重建**
-- （授权关系无上游备份来源）。回滚前必须导出授权清单：
--   \copy (SELECT * FROM ent_acl_entries WHERE deleted_at IS NULL) TO 'ent_acl_backup.csv' CSV HEADER
--
-- 回滚后 acl 包的授权判定将因表不存在而 fail-closed（全量拒绝），
-- 这是预期行为——不得以「临时放行」绕过。

DROP TABLE IF EXISTS ent_acl_entries;

DO $$ BEGIN
    RAISE NOTICE '[Enterprise Migration 900002] rollback complete';
END $$;
