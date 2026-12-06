-- 企业发行版迁移 900005：ent_revisions（版本与发布状态机）
--
-- 设计要点（见方案三期发布版本围栏）：
--   1. 状态机：draft → in_review → published → superseded / archived。
--      状态迁移必须由 publish 服务在事务内完成，本表只承载状态与约束。
--   2. 关键约束：同一文档**至多一个 published 版本**。
--      用部分唯一索引在数据库层保证——应用层的「先查后改」在并发下必然失效。
--   3. generation 与 ent_knowledge_meta.generation 对应：
--      Publish 时原子递增 meta.generation 并把旧 published 版本置 superseded。
--   4. ent_knowledge_meta.published_revision_id 指向本表当前 published 行。

-- ---------------------------------------------------------------------------
-- 1) ent_revisions
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS ent_revisions (
    id           VARCHAR(36)  PRIMARY KEY,

    tenant_id    BIGINT       NOT NULL,
    kb_id        VARCHAR(36)  NOT NULL,
    knowledge_id VARCHAR(36)  NOT NULL,

    -- 加工代次，从 1 开始。
    generation   BIGINT       NOT NULL DEFAULT 1,

    -- draft / in_review / published / superseded / archived
    state        VARCHAR(16)  NOT NULL DEFAULT 'draft',

    -- 内容指纹，用于判断「内容是否真的变了」。
    content_hash VARCHAR(64)  NOT NULL DEFAULT '',

    created_by   VARCHAR(36)  NOT NULL DEFAULT '',

    created_at   TIMESTAMPTZ  NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at   TIMESTAMPTZ  NOT NULL DEFAULT CURRENT_TIMESTAMP,

    published_at  TIMESTAMPTZ NULL,
    superseded_at TIMESTAMPTZ NULL,

    deleted_at   TIMESTAMPTZ  NULL,

    CONSTRAINT chk_ent_rev_state
        CHECK (state IN ('draft','in_review','published','superseded','archived')),
    CONSTRAINT chk_ent_rev_generation
        CHECK (generation >= 1),
    -- published 必须有发布时间；非 published 不允许有发布时间（防状态错乱）。
    CONSTRAINT chk_ent_rev_published_at
        CHECK ((state = 'published') = (published_at IS NOT NULL)),
    -- superseded 必须有被取代时间。
    CONSTRAINT chk_ent_rev_superseded_at
        CHECK ((state = 'superseded') = (superseded_at IS NOT NULL))
);

-- 同一文档的代次不重复。
CREATE UNIQUE INDEX IF NOT EXISTS idx_ent_rev_generation
    ON ent_revisions (tenant_id, knowledge_id, generation)
    WHERE deleted_at IS NULL;

-- 关键约束：同一文档至多一个 published 版本（并发安全）。
CREATE UNIQUE INDEX IF NOT EXISTS idx_ent_rev_single_published
    ON ent_revisions (tenant_id, knowledge_id)
    WHERE state = 'published' AND deleted_at IS NULL;

-- 状态机推进与「待审列表」。
CREATE INDEX IF NOT EXISTS idx_ent_rev_state
    ON ent_revisions (tenant_id, kb_id, state)
    WHERE deleted_at IS NULL;

-- 按内容指纹去重 / 判断内容是否变化。
CREATE INDEX IF NOT EXISTS idx_ent_rev_content_hash
    ON ent_revisions (tenant_id, knowledge_id, content_hash)
    WHERE deleted_at IS NULL AND content_hash <> '';

DO $$ BEGIN
    RAISE NOTICE '[Enterprise Migration 900005] ent_revisions ready';
END $$;
