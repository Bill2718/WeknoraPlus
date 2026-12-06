-- 企业发行版迁移 900003：ent_folders + ent_knowledge_folder_map
--
-- 设计要点（见方案 6.5 / 7.2.1 / 架构决策 D-06）：
--   1. 直接复用上游 wiki_folders 的成熟范式
--      （migrations/versioned/000037_wiki_and_indexing.up.sql:85-107，已上线验证）：
--      邻接表 + 物化路径 + 空文件夹支持 + 软删除 + 部分唯一索引。
--   2. parent_id 用 '' 表示根，与 wiki_folders 一致。
--      不用 NULL：NULL 参与唯一索引判断时语义模糊（NULL <> NULL），
--      会让「同级重名禁止」出现无法约束的空洞。
--   3. materialized_path 为冗余物化路径（形如 '/f-root/f-spec/'），
--      权威源是 parent_id 链。移动子树必须在事务内重写整棵子树的路径。
--   4. **不改上游 knowledges.folder_path**：保留双写过渡
--      （ent_knowledge_folder_map.legacy_path 与 knowledges.folder_path），
--      按 KB 灰度切换，切换完成后才停止双写。
--   5. 不建外键：folder_id = '' 表示根，外键无法表达；
--      且文件夹是软删除，外键会与软删除顺序冲突。引用完整性由 store 层保证。

-- ---------------------------------------------------------------------------
-- 1) ent_folders：文件夹实体
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS ent_folders (
    id                VARCHAR(36)   PRIMARY KEY,

    tenant_id         BIGINT        NOT NULL,
    kb_id             VARCHAR(36)   NOT NULL,

    -- '' = 知识库根（见设计要点 2）。
    parent_id         VARCHAR(36)   NOT NULL DEFAULT '',

    name              VARCHAR(255)  NOT NULL,

    -- 物化路径，仅用于廉价展示、子树前缀查询与排序；权威源是 parent_id 链。
    materialized_path VARCHAR(2048) NOT NULL DEFAULT '',

    depth             INT           NOT NULL DEFAULT 0,

    -- PR-04：false 时子资源须重新显式授权。
    -- 语义边界同 ent_knowledge_meta.inherit_acl：只中断 allow 的继承，不中断 deny。
    inherit_acl       BOOLEAN       NOT NULL DEFAULT TRUE,

    sort_order        INT           NOT NULL DEFAULT 0,

    -- 三期密级。'' = 未设置。
    security_level    VARCHAR(16)   NOT NULL DEFAULT '',

    owner_id          VARCHAR(36)   NOT NULL DEFAULT '',

    created_at        TIMESTAMPTZ   NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at        TIMESTAMPTZ   NOT NULL DEFAULT CURRENT_TIMESTAMP,
    deleted_at        TIMESTAMPTZ   NULL,

    CONSTRAINT chk_ent_folders_depth
        CHECK (depth >= 0 AND depth <= 20),
    CONSTRAINT chk_ent_folders_name_no_slash
        CHECK (position('/' in name) = 0),
    CONSTRAINT chk_ent_folders_name_not_blank
        CHECK (btrim(name) <> ''),
    CONSTRAINT chk_ent_folders_not_self_parent
        CHECK (id <> parent_id)
);

-- 同级重名禁止（仅对未删除记录）。
-- 消除上游「目标路径已存在时合并内容」的模糊语义（FR-32）。
-- 含 tenant_id：即使 kb_id 意外跨租户复用，也不会互相阻塞。
CREATE UNIQUE INDEX IF NOT EXISTS idx_ent_folders_sibling_name
    ON ent_folders (tenant_id, kb_id, parent_id, name)
    WHERE deleted_at IS NULL;

-- 子节点枚举（目录树展开）。
CREATE INDEX IF NOT EXISTS idx_ent_folders_parent
    ON ent_folders (tenant_id, kb_id, parent_id)
    WHERE deleted_at IS NULL;

-- 子树前缀查询：`materialized_path LIKE '/f-root/%'`。
-- varchar_pattern_ops 使 LIKE 前缀匹配可用索引（默认 collation 下不可）。
CREATE INDEX IF NOT EXISTS idx_ent_folders_path_prefix
    ON ent_folders (tenant_id, kb_id, materialized_path varchar_pattern_ops)
    WHERE deleted_at IS NULL;

-- 授权判定沿继承链向上回溯（folderChain），按 id 主键已覆盖；
-- 本索引服务「按 KB 批量编译范围」。
CREATE INDEX IF NOT EXISTS idx_ent_folders_tenant_kb
    ON ent_folders (tenant_id, kb_id)
    WHERE deleted_at IS NULL;

-- ---------------------------------------------------------------------------
-- 2) ent_knowledge_folder_map：文档 → 文件夹映射
-- ---------------------------------------------------------------------------
-- 与 ent_knowledge_meta.folder_id 并存：
--   - ent_knowledge_meta.folder_id 是**权威列**（授权判定热路径，避免多一次 JOIN）
--   - 本表是**迁移期映射表**，承载 legacy_path 双写与逐 KB 灰度回滚所需的对照关系
-- 二期切换完成后可废弃本表（保留 legacy_path 供回滚校验）。
CREATE TABLE IF NOT EXISTS ent_knowledge_folder_map (
    knowledge_id VARCHAR(36)   PRIMARY KEY,

    tenant_id    BIGINT        NOT NULL,
    kb_id        VARCHAR(36)   NOT NULL,

    -- '' = 知识库根。与 ent_folders.parent_id 语义一致。
    folder_id    VARCHAR(36)   NOT NULL DEFAULT '',

    -- 迁移期与上游 knowledges.folder_path 双写的镜像值。
    -- 用于校验「路径 → 实体」迁移是否无损（文档数、路径一致性）。
    legacy_path  VARCHAR(1024) NOT NULL DEFAULT '',

    -- 迁移状态：pending（待迁移）/ migrated（已切到实体）/ verified（已校验一致）
    migrate_state VARCHAR(16)  NOT NULL DEFAULT 'pending',

    created_at   TIMESTAMPTZ   NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at   TIMESTAMPTZ   NOT NULL DEFAULT CURRENT_TIMESTAMP,

    CONSTRAINT chk_ent_kfm_state
        CHECK (migrate_state IN ('pending','migrated','verified'))
);

-- 按文件夹枚举文档（目录树浏览）。
CREATE INDEX IF NOT EXISTS idx_ent_kfm_folder
    ON ent_knowledge_folder_map (tenant_id, kb_id, folder_id);

-- 逐 KB 灰度：按迁移状态筛选待处理文档。
CREATE INDEX IF NOT EXISTS idx_ent_kfm_state
    ON ent_knowledge_folder_map (tenant_id, kb_id, migrate_state)
    WHERE migrate_state <> 'verified';

-- 迁移校验：按 legacy_path 反查（校验路径一致性）。
CREATE INDEX IF NOT EXISTS idx_ent_kfm_legacy_path
    ON ent_knowledge_folder_map (tenant_id, kb_id, legacy_path)
    WHERE legacy_path <> '';

DO $$ BEGIN
    RAISE NOTICE '[Enterprise Migration 900003] ent_folders + ent_knowledge_folder_map ready';
END $$;
