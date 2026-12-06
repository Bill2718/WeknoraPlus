-- 企业发行版迁移 900001 回滚：ent_knowledge_meta
--
-- 警告：删除本表会丢失全部文档级企业元数据（creator_id / acl_version /
-- folder_id / 发布版本）。回滚前必须确认：
--   1. 已无代码路径依赖 store.ACLStore（否则授权判定 fail-closed，全量拒绝）
--   2. 已导出 creator_id 归属清单（OP-01 认领结果不可重建）
--
-- 本回滚**不触碰上游 knowledges**（D-06：企业侧表回滚不得影响上游表结构）。

DROP TABLE IF EXISTS ent_knowledge_meta;

DO $$ BEGIN
    RAISE NOTICE '[Enterprise Migration 900001] rollback complete';
END $$;
