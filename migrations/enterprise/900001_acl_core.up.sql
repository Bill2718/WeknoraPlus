-- 企业发行版迁移 900001：ACL 核心表
--
-- 设计要点（见 docs/企业级权限管理升级方案.md 7.2）：
--   1. 编号段 900001+，与上游 000143+ 隔离，避免上游升级时编号冲突
--   2. acl_entries 用关联表而非 JSON：支持唯一约束、索引与高效 JOIN
--      （issue #2024 建议"ACL 字段使用 JSON array 或规范化关联表，
--        避免用逗号字符串导致误匹配"）
--   3. kb_id 冗余列：授权决策是高频路径，省一次 JOIN（见 ADR-003 权衡）
--   4. acl_versions 独立表：版本围栏用于缓存失效与预览令牌校验

-- ---------------------------------------------------------------------------
-- 1) acl_entries：授权条目
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS acl_entries (
    id              BIGSERIAL    PRIMARY KEY,
    tenant_id       BIGINT       NOT NULL,
    kb_id           VARCHAR(36)  NOT NULL,   -- 冗余，避免授权查询 JOIN folders/knowledges
    -- 主体
    subject_type    VARCHAR(16)  NOT NULL,
    subject_id      VARCHAR(36)  NOT NULL DEFAULT '',
    -- 资源
    resource_type   VARCHAR(16)  NOT NULL,
    resource_id     VARCHAR(36)  NOT NULL,
    -- 授权
    action          VARCHAR(16)  NOT NULL,
    effect          VARCHAR(8)   NOT NULL DEFAULT 'allow',
    -- 审计
    created_by      VARCHAR(36)  NOT NULL DEFAULT '',
    created_at      TIMESTAMPTZ  NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at      TIMESTAMPTZ  NOT NULL DEFAULT CURRENT_TIMESTAMP,
    deleted_at      TIMESTAMPTZ  NULL,

    CONSTRAINT chk_acl_subject_type
        CHECK (subject_type IN ('user','group','department','tenant_all')),
    CONSTRAINT chk_acl_resource_type
        CHECK (resource_type IN ('kb','folder','knowledge')),
    CONSTRAINT chk_acl_action
        CHECK (action IN ('view','download','print','edit','manage','share','retrieve')),
    CONSTRAINT chk_acl_effect
        CHECK (effect IN ('allow','deny'))
);

-- 同一主体对同一资源的同一动作至多一条有效记录。
--
-- 关键：effect 必须包含在唯一索引中（v4.1 修正，评审 DR-01）。
-- 若不含 effect，则"同一主体同一动作同时存在 allow 与 deny"物理上无法表达，
-- 而 FR-04 / AC-17 要求该场景存在并判定 deny 生效。
-- 含 effect 后允许 allow+deny 并存，由应用层按"显式 Deny 优先"裁决。
CREATE UNIQUE INDEX IF NOT EXISTS idx_acl_unique
    ON acl_entries (tenant_id, subject_type, subject_id, resource_type, resource_id, action, effect)
    WHERE deleted_at IS NULL;

-- 按资源查询授权（授权决策主路径）
CREATE INDEX IF NOT EXISTS idx_acl_resource
    ON acl_entries (tenant_id, kb_id, resource_type, resource_id)
    WHERE deleted_at IS NULL;

-- 按主体查询授权（"我的权限"与用户组展开）
CREATE INDEX IF NOT EXISTS idx_acl_subject
    ON acl_entries (tenant_id, subject_type, subject_id)
    WHERE deleted_at IS NULL;

-- 按 KB 查询（编译授权范围时使用）
CREATE INDEX IF NOT EXISTS idx_acl_kb
    ON acl_entries (tenant_id, kb_id)
    WHERE deleted_at IS NULL;

-- ---------------------------------------------------------------------------
-- 2) acl_versions：授权版本围栏
-- ---------------------------------------------------------------------------
-- 采用应用层显式递增而非数据库触发器（见 ADR-003 与 7.2.5）：
--   - 触发器在 DELETE 时 NEW 为 NULL 会导致 panic
--   - 批量替换 200 条授权会产生 200 次触发器调用（写放大）
--   - 触发器的隐式行为增加调试难度
-- 防遗漏靠：所有 ACL 写操作必须经过 aclRepo + 集成测试断言版本递增。
CREATE TABLE IF NOT EXISTS acl_versions (
    tenant_id       BIGINT       NOT NULL,
    kb_id           VARCHAR(36)  NOT NULL,
    version         BIGINT       NOT NULL DEFAULT 1,
    updated_at      TIMESTAMPTZ  NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (tenant_id, kb_id)
);

-- ---------------------------------------------------------------------------
-- 3) knowledges 字段扩展：文档独立身份
-- ---------------------------------------------------------------------------
-- 缺口 2：Knowledge 结构体无 creator_id，文档权限完全继承 KB 创建者。
ALTER TABLE knowledges ADD COLUMN IF NOT EXISTS creator_id VARCHAR(36) NOT NULL DEFAULT '';

-- 文件夹实体引用（二期启用，一期仅建列以固定迁移顺序）
ALTER TABLE knowledges ADD COLUMN IF NOT EXISTS folder_id VARCHAR(36) NULL;

-- 密级（三期启用）
ALTER TABLE knowledges ADD COLUMN IF NOT EXISTS security_level VARCHAR(16) NULL;

CREATE INDEX IF NOT EXISTS idx_knowledges_creator
    ON knowledges (kb_id, creator_id);

CREATE INDEX IF NOT EXISTS idx_knowledges_folder_id
    ON knowledges (kb_id, folder_id)
    WHERE folder_id IS NOT NULL;

-- 存量回填：取所属 KB 的 creator_id。
-- 无法确定的（KB 无 creator_id）保持空字符串，由 BG 补责任人（OP-01）。
UPDATE knowledges k
SET creator_id = kb.creator_id
FROM knowledge_bases kb
WHERE k.knowledge_base_id = kb.id
  AND k.creator_id = ''
  AND kb.creator_id IS NOT NULL
  AND kb.creator_id <> '';

-- ---------------------------------------------------------------------------
-- 4) embeddings 索引：授权过滤依赖
-- ---------------------------------------------------------------------------
-- 已核实：embeddings 表有 is_enabled / knowledge_base_id / tag_id 索引，
-- 唯独没有 knowledge_id 索引。授权过滤必须按 knowledge_id 收窄。
--
-- 用复合索引而非单列：授权查询总是 kb_id 与 knowledge_id 同时出现。
-- 成本估算（200 万行）：约 2-5 分钟（CONCURRENTLY 不阻塞写）、
-- 索引空间约 150-200 MB（相对 4.1GB 裸向量可接受）。
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_embeddings_kb_knowledge
    ON embeddings (knowledge_base_id, knowledge_id);

DO $$ BEGIN
    RAISE NOTICE '[Enterprise Migration 900001] ACL core tables ready';
END $$;
