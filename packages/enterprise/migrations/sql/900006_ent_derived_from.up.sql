-- 企业发行版迁移 900006：ent_derived_from（派生关系）
--
-- 设计要点（见方案 7.2.6）：
--   1. 派生产物（chunk / 图谱实体 / 关系 / Wiki 页 / 摘要 / 合成内容）
--      的授权**不能靠「生成时记一下」**——解析任务可能部分失败导致关系丢失。
--      孤儿派生产物（无来源记录）必须 fail-closed（不可见）。
--   2. 主键 (derived_type, derived_id, source_type, source_id)：
--      一个派生产物可以有多个来源（wiki_page 由多篇文档合成、relation 有两个端点），
--      一个来源也可以有多个派生产物。天然的多对多。
--   3. tenant_id 不入主键：derived_id / source_id 是全局唯一 UUID，
--      入主键只会让主键变宽、降低缓存命中率。但**查询必须带 tenant_id**
--      以走分区索引并保证租户隔离。
--   4. 两个反向索引缺一不可：
--      - 按派生产物查来源：授权判定时校验（输出前复核 Revalidate）
--      - 按来源查派生产物：撤权 / 删除文档时清理派生内容

-- ---------------------------------------------------------------------------
-- 1) ent_derived_from
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS ent_derived_from (
    derived_type   VARCHAR(16) NOT NULL,
    derived_id     VARCHAR(36) NOT NULL,
    source_type    VARCHAR(16) NOT NULL,
    source_id      VARCHAR(36) NOT NULL,

    tenant_id      BIGINT      NOT NULL,

    -- 来源版本 ID（指向 ent_revisions.id）。'' = 未关联版本（一期常态）。
    source_version VARCHAR(36) NOT NULL DEFAULT '',

    -- 加工代次：同一派生产物被重新生成时递增。
    generation     BIGINT      NOT NULL DEFAULT 1,

    created_at     TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,

    PRIMARY KEY (derived_type, derived_id, source_type, source_id),

    CONSTRAINT chk_ent_df_derived_type CHECK (derived_type IN
        ('chunk','entity','relation','wiki_page','summary','synthesis')),
    CONSTRAINT chk_ent_df_source_type CHECK (source_type IN
        ('document','wiki_page','chunk')),
    CONSTRAINT chk_ent_df_generation CHECK (generation >= 1),
    -- 自引用防护：chunk 的来源是 document，不能是 chunk 自己。
    CONSTRAINT chk_ent_df_not_self
        CHECK (NOT (derived_type = source_type AND derived_id = source_id))
);

-- 按来源反查派生产物（撤权 / 删除文档时清理）。
CREATE INDEX IF NOT EXISTS idx_ent_df_source
    ON ent_derived_from (tenant_id, source_type, source_id);

-- 按派生产物查来源（授权判定与输出前复核）。
CREATE INDEX IF NOT EXISTS idx_ent_df_derived
    ON ent_derived_from (tenant_id, derived_type, derived_id);

-- 按来源版本反查（发布新版本后清理旧版本的派生产物）。
CREATE INDEX IF NOT EXISTS idx_ent_df_source_version
    ON ent_derived_from (tenant_id, source_version)
    WHERE source_version <> '';

-- ---------------------------------------------------------------------------
-- 2) 派生产物授权规则（文档化，防止实现者误解）
-- ---------------------------------------------------------------------------
-- | 派生产物  | 授权规则                                     | 风险 |
-- | chunk     | 继承来源文档 ACL                             | 低   |
-- | entity    | 继承来源文档 ACL                             | 中   |
-- | relation  | 两端任一节点无权 → 整条关系剔除（防推断）     | 中   |
-- | wiki_page | 多文档聚合 → 取交集                          | 中   |
-- | summary   | 等同于原文授权，不得降级（摘要可能泄露原文）  | 中   |
-- | synthesis | 每个依赖都要满足当前动作                     | 高   |
--
-- Wiki 取交集的代价：10 篇文档生成的页，用户只有 1 篇权限 → 整页不可见。
-- 缓解：生成时按共同受众分组 + 监控 wiki_visible_ratio。

DO $$ BEGIN
    RAISE NOTICE '[Enterprise Migration 900006] ent_derived_from ready';
END $$;
