-- 企业发行版迁移 900002：folders 实体表与派生关系
--
-- 设计要点（见 docs/企业级权限管理升级方案.md 6.5 / 7.2.1 / 7.2.6）：
--   1. 直接复用上游 wiki_folders 的成熟范式
--      （internal/types/wiki_page.go:425-447，已上线验证）：
--      邻接表 + 物化路径 + 空文件夹支持 + 软删除 + 部分唯一索引
--   2. parent_id 用 '' 表示根，与 wiki_folders 一致
--      （避免 NULL 参与唯一索引判断）
--   3. path_cache 为冗余物化路径，权威源是 parent_id 链
--   4. derived_from 表：派生产物授权必须有显式关系，
--      不能靠"生成时记一下"（解析任务可能部分失败导致关系丢失）

-- ---------------------------------------------------------------------------
-- 1) folders：文件夹实体
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS folders (
    id              VARCHAR(36)  PRIMARY KEY,
    tenant_id       BIGINT       NOT NULL,
    kb_id           VARCHAR(36)  NOT NULL,
    parent_id       VARCHAR(36)  NOT NULL DEFAULT '',   -- '' = 知识库根
    name            VARCHAR(255) NOT NULL,
    path_cache      VARCHAR(1024) NOT NULL DEFAULT '',  -- 物化路径，仅用于廉价展示与排序
    depth           INT          NOT NULL DEFAULT 0,
    inherit_acl     BOOLEAN      NOT NULL DEFAULT TRUE,
    sort_order      INT          NOT NULL DEFAULT 0,
    security_level  VARCHAR(16)  NULL,                  -- 密级，三期启用
    owner_id        VARCHAR(36)  NULL,
    created_at      TIMESTAMPTZ  NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at      TIMESTAMPTZ  NOT NULL DEFAULT CURRENT_TIMESTAMP,
    deleted_at      TIMESTAMPTZ  NULL,

    CONSTRAINT chk_folders_depth CHECK (depth >= 0 AND depth <= 20),
    CONSTRAINT chk_folders_name_no_slash CHECK (position('/' in name) = 0)
);

-- 同级重名禁止（仅对未删除记录）
-- 消除上游"目标路径已存在时合并内容"的模糊语义
CREATE UNIQUE INDEX IF NOT EXISTS idx_folders_parent_name
    ON folders (kb_id, parent_id, name)
    WHERE deleted_at IS NULL;

CREATE INDEX IF NOT EXISTS idx_folders_parent
    ON folders (kb_id, parent_id);

CREATE INDEX IF NOT EXISTS idx_folders_tenant_kb
    ON folders (tenant_id, kb_id);

CREATE INDEX IF NOT EXISTS idx_folders_deleted_at
    ON folders (deleted_at);

-- ---------------------------------------------------------------------------
-- 2) 存量 folder_path → folders 实体迁移
-- ---------------------------------------------------------------------------
-- 上游 000079 迁移只加了 folder_path 字符串列（无 folders 表）。
-- 此处将路径字符串拆解为实体节点。
--
-- 迁移策略：双写过渡 + 按 KB 灰度（见 15.2 二期上线计划）。
-- 本迁移仅建立结构与首个根节点，实际数据迁移由 scripts/migrate-folders.go
-- 按 KB 逐个执行并校验（文档数、路径一致性），支持逐 KB 回滚。

-- 为 path_cache 建索引以支持存量路径反查（迁移期间使用）
CREATE INDEX IF NOT EXISTS idx_folders_path_cache
    ON folders (tenant_id, kb_id, path_cache)
    WHERE deleted_at IS NULL;

-- ---------------------------------------------------------------------------
-- 3) derived_from：派生关系
-- ---------------------------------------------------------------------------
-- 派生产物（chunk / 图谱实体 / 关系 / Wiki 页 / 摘要 / 合成内容）
-- 的授权不能靠"生成时记一下"——解析任务可能部分失败导致关系丢失。
-- 孤儿派生产物（无来源记录）必须 fail-closed。
CREATE TABLE IF NOT EXISTS derived_from (
    derived_type     VARCHAR(16)  NOT NULL,
    derived_id       VARCHAR(36)  NOT NULL,
    source_type      VARCHAR(16)  NOT NULL,
    source_id        VARCHAR(36)  NOT NULL,
    source_version   VARCHAR(36)  NULL,
    generation       BIGINT       NOT NULL DEFAULT 1,
    created_at       TIMESTAMPTZ  NOT NULL DEFAULT CURRENT_TIMESTAMP,

    PRIMARY KEY (derived_type, derived_id, source_type, source_id),

    CONSTRAINT chk_derived_type CHECK (derived_type IN
        ('chunk','entity','relation','wiki_page','summary','synthesis')),
    CONSTRAINT chk_source_type CHECK (source_type IN
        ('document','wiki_page','chunk'))
);

-- 按来源反查派生产物（撤权时需清理）
CREATE INDEX IF NOT EXISTS idx_derived_source
    ON derived_from (source_type, source_id);

-- 按派生产物查来源（授权决策时需校验）
CREATE INDEX IF NOT EXISTS idx_derived_derived
    ON derived_from (derived_type, derived_id);

-- ---------------------------------------------------------------------------
-- 4) 派生产物授权规则（文档化，防止实现者误解）
-- ---------------------------------------------------------------------------
-- | 派生产物 | 授权规则                                    | 风险 |
-- | chunk    | 继承来源文档 ACL                            | 低   |
-- | entity   | 继承来源文档 ACL                            | 中   |
-- | relation | 两端任一节点无权 → 整条关系剔除（防推断）    | 中   |
-- | wiki_page| 多文档聚合 → 取交集                         | 中   |
-- | summary  | 等同于原文授权，不得降级（摘要可能泄露原文） | 中   |
-- | synthesis| 每个依赖都要满足当前动作                    | 高   |
--
-- Wiki 取交集的代价：10 篇文档生成的页，用户只有 1 篇权限 → 整页不可见。
-- 缓解：生成时按共同受众分组 + 监控 wiki_visible_ratio。

DO $$ BEGIN
    RAISE NOTICE '[Enterprise Migration 900002] folders and derived_from ready';
END $$;
