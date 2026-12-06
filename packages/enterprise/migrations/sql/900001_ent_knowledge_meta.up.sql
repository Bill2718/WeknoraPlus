-- 企业发行版迁移 900001：ent_knowledge_meta（文档企业侧表）
--
-- 权威副本位置：packages/enterprise/migrations/sql/
-- （go:embed 不能跨包，见架构决策 D-05；仓库根 migrations/enterprise/ 只保留 README 指向本目录）
--
-- 设计要点（见架构决策 D-06「企业表一律侧表」）：
--   1. 本表与上游 knowledges 1:1，knowledge_id 为主键。
--      **不执行任何 ALTER TABLE knowledges**——上游 knowledges 没有 creator_id
--      （见 migrations/versioned/000043_tenant_rbac.up.sql:82，只有 knowledge_bases.creator_id），
--      FR-01 若按字面实现需改上游表结构与 types.Knowledge 结构体，违反最小侵入。
--   2. acl_version 由**应用层显式递增**（见 7.2.5 / ADR-003）：
--      - 触发器在 DELETE 时 NEW 为 NULL 会 panic
--      - 批量替换 200 条授权会产生 200 次触发器调用（写放大）
--      - 隐式行为增加调试难度
--      防遗漏靠：所有 ACL 写操作必须经 packages/enterprise/store（唯一写入口）。
--   3. deleted_at 是**上游 knowledges.deleted_at 的镜像**，不是独立生命周期。
--      授权计数必须在侧表内完成（VP-3 实测：JOIN 上游表会引入额外 10 万行扫描），
--      因此软删除状态必须下沉到本表。由 store.BackfillCreator 首次回填，
--      之后由 seam 层在文档软删除/恢复时同步（见交付报告的集成要求）。
--   4. folder_id / published_revision_id / security 相关列在二期、三期启用，
--      一期仅建列以固定迁移顺序（避免后续迁移改动已上线表结构）。

-- ---------------------------------------------------------------------------
-- 1) ent_knowledge_meta
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS ent_knowledge_meta (
    knowledge_id          VARCHAR(36)  PRIMARY KEY,

    -- 租户与知识库：授权计数的分区键，CountVisible 的驱动列。
    tenant_id             BIGINT       NOT NULL,
    kb_id                 VARCHAR(36)  NOT NULL,

    -- FR-01 文档独立身份。存量回填取所属 KB 的 creator_id；
    -- 无法确定的置 '' 并置 claim_pending = TRUE，由管理员认领（OP-01）。
    creator_id            VARCHAR(36)  NOT NULL DEFAULT '',
    claim_pending         BOOLEAN      NOT NULL DEFAULT FALSE,

    -- FR-12 授权版本围栏。应用层显式递增，撤权/授权时同事务 +1。
    acl_version           BIGINT       NOT NULL DEFAULT 1,

    -- PR-04：false 时子资源须重新显式授权。
    -- 注意语义边界：inherit_acl = false 只中断 **allow** 的向上继承，
    -- **不中断 deny**（评审 BR-01）。本列不承载该判定逻辑，仅存储开关。
    inherit_acl           BOOLEAN      NOT NULL DEFAULT TRUE,

    -- 二期：指向 ent_folders.id。'' = 知识库根（与 ent_folders.parent_id 语义一致）。
    folder_id             VARCHAR(36)  NOT NULL DEFAULT '',

    -- 三期：发布版本围栏，指向 ent_revisions.id。
    published_revision_id VARCHAR(36)  NOT NULL DEFAULT '',

    -- 三期：加工代次，Publish 时原子递增。
    generation            BIGINT       NOT NULL DEFAULT 0,

    created_at            TIMESTAMPTZ  NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at            TIMESTAMPTZ  NOT NULL DEFAULT CURRENT_TIMESTAMP,

    -- 上游 knowledges.deleted_at 的镜像（见设计要点 3）。
    deleted_at            TIMESTAMPTZ  NULL,

    CONSTRAINT chk_ent_km_acl_version  CHECK (acl_version >= 1),
    CONSTRAINT chk_ent_km_generation   CHECK (generation >= 0),
    -- claim_pending = TRUE 时 creator_id 必须为空：两者语义互斥。
    CONSTRAINT chk_ent_km_claim        CHECK (NOT claim_pending OR creator_id = '')
);

-- ---------------------------------------------------------------------------
-- 2) 索引
-- ---------------------------------------------------------------------------
-- 授权计数主路径（VP-3 实测约束）：
--   CountVisible 必须走 LEFT JOIN 聚合，不允许相关子查询。
--   相关子查询方案实测 270ms（Seq Scan + 10 万次探测），LEFT JOIN 聚合 11ms。
--   本索引让 `WHERE tenant_id = ? AND kb_id = ANY(?) AND deleted_at IS NULL`
--   走 Index Only Scan：索引含 knowledge_id（JOIN 键）与 acl_version（围栏）。
CREATE INDEX IF NOT EXISTS idx_ent_km_scope
    ON ent_knowledge_meta (tenant_id, kb_id, knowledge_id, acl_version)
    WHERE deleted_at IS NULL;

-- 二期：文件夹子树内的文档枚举。
CREATE INDEX IF NOT EXISTS idx_ent_km_folder
    ON ent_knowledge_meta (tenant_id, kb_id, folder_id)
    WHERE deleted_at IS NULL AND folder_id <> '';

-- 「我的文档」列表与创建者维度的授权判定（FR-01）。
CREATE INDEX IF NOT EXISTS idx_ent_km_creator
    ON ent_knowledge_meta (tenant_id, creator_id, kb_id)
    WHERE deleted_at IS NULL AND creator_id <> '';

-- 存量回填的待认领清单（OP-01）。部分索引，认领完成后自动收缩为空。
CREATE INDEX IF NOT EXISTS idx_ent_km_claim_pending
    ON ent_knowledge_meta (tenant_id, kb_id)
    WHERE claim_pending = TRUE AND deleted_at IS NULL;

-- 三期：按发布版本反查文档。
CREATE INDEX IF NOT EXISTS idx_ent_km_published_revision
    ON ent_knowledge_meta (tenant_id, published_revision_id)
    WHERE deleted_at IS NULL AND published_revision_id <> '';

DO $$ BEGIN
    RAISE NOTICE '[Enterprise Migration 900001] ent_knowledge_meta ready';
END $$;
