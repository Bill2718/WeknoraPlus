-- 企业发行版迁移 900002：ent_acl_entries（ACL 授权条目）
--
-- 设计要点（见方案 7.2 / 架构决策 D-06 / VP-3 实测）：
--   1. 关联表而非 JSON：支持唯一约束、索引与高效 JOIN
--      （issue #2024 建议「ACL 字段使用 JSON array 或规范化关联表，
--        避免用逗号字符串导致误匹配」）。
--   2. kb_id 冗余列：授权决策是高频路径，省一次 JOIN（ADR-003 权衡）。
--   3. subject_key 生成列：把 `subject_type || ':' || subject_id` 物化为 STORED 列。
--      上游 acl 包的匹配方式是 `(subject_type || ':' || subject_id) = ANY(?)`，
--      若不物化，表达式无法命中普通索引；物化后 `subject_key = ANY(?)` 可走索引。
--   4. 唯一索引**必须含 effect**（v4.1 修正，评审 DR-01）：
--      若不含 effect，「同一主体同一动作同时存在 allow 与 deny」物理上无法表达，
--      而 FR-04 / AC-17 要求该场景存在并判定 deny 生效。
--      含 effect 后允许 allow+deny 并存，由应用层按「显式 Deny 优先」裁决。
--   5. **本迁移不创建任何上游表索引**。原 900001 中的
--      `CREATE INDEX CONCURRENTLY ON embeddings (knowledge_base_id, knowledge_id)`
--      已移除：它修改上游表结构，是 rebase 冲突面；且授权过滤已在
--      ent_knowledge_meta 侧表内完成（VP-3 实测 11ms），不依赖该索引。
--      若检索侧后续需要，须经架构评审后作为独立迁移追加。

-- ---------------------------------------------------------------------------
-- 1) ent_acl_entries
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS ent_acl_entries (
    id            BIGSERIAL    PRIMARY KEY,

    tenant_id     BIGINT       NOT NULL,

    -- 冗余：资源所属知识库。resource_type = 'kb' 时必须等于 resource_id。
    -- 迁移期允许 ''（尚未归属任何 KB 的资源），由应用层补齐。
    kb_id         VARCHAR(36)  NOT NULL DEFAULT '',

    -- 资源
    resource_type VARCHAR(16)  NOT NULL,
    resource_id   VARCHAR(36)  NOT NULL,

    -- 主体
    subject_type  VARCHAR(16)  NOT NULL,
    -- 放宽到 64：部门 / 用户组 ID 可能长于 36（IdP 同步的外部 ID）。
    subject_id    VARCHAR(64)  NOT NULL DEFAULT '',

    -- 物化主体键，供 `subject_key = ANY(?)` 走索引（见设计要点 3）。
    subject_key   VARCHAR(96)  GENERATED ALWAYS AS (subject_type || ':' || subject_id) STORED,

    -- 授权
    action        VARCHAR(16)  NOT NULL,
    effect        VARCHAR(8)   NOT NULL DEFAULT 'allow',

    -- inherited = TRUE 表示由父级继承**物化**下来的副本（而非独立授权）。
    -- 物化副本的写入必须走 store 的重算路径，不得手工 INSERT。
    inherited     BOOLEAN      NOT NULL DEFAULT FALSE,

    -- 审计
    created_by    VARCHAR(36)  NOT NULL DEFAULT '',
    created_at    TIMESTAMPTZ  NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at    TIMESTAMPTZ  NOT NULL DEFAULT CURRENT_TIMESTAMP,

    -- 三期 ABAC 有效期。NULL = 永久有效。
    -- 注意：过期条目**不**从唯一索引中排除——重新授权前必须先 Revoke，
    -- 避免同一授权出现多条历史记录导致「哪条生效」的歧义。
    expires_at    TIMESTAMPTZ  NULL,

    -- 软删除。撤销授权 = 置 deleted_at，保留审计痕迹。
    deleted_at    TIMESTAMPTZ  NULL,

    CONSTRAINT chk_ent_acl_subject_type
        CHECK (subject_type IN ('user','group','department','tenant_all')),
    CONSTRAINT chk_ent_acl_resource_type
        CHECK (resource_type IN ('kb','folder','knowledge')),
    CONSTRAINT chk_ent_acl_action
        CHECK (action IN ('view','download','print','edit','manage','share','retrieve')),
    CONSTRAINT chk_ent_acl_effect
        CHECK (effect IN ('allow','deny')),
    -- tenant_all 主体没有具体 ID；其余主体类型必须有 ID。
    CONSTRAINT chk_ent_acl_subject_id
        CHECK ((subject_type = 'tenant_all' AND subject_id = '')
            OR (subject_type <> 'tenant_all' AND subject_id <> '')),
    -- KB 级授权的冗余 kb_id 必须自洽，否则按 KB 编译范围会漏条目。
    CONSTRAINT chk_ent_acl_kb_self
        CHECK (resource_type <> 'kb' OR kb_id = resource_id)
);

-- ---------------------------------------------------------------------------
-- 2) 索引
-- ---------------------------------------------------------------------------
-- 唯一性：同一主体对同一资源的同一动作，每种 effect 至多一条有效记录。
-- 含 effect 以支持 allow + deny 并存（AC-17）。
CREATE UNIQUE INDEX IF NOT EXISTS idx_ent_acl_unique
    ON ent_acl_entries
       (tenant_id, subject_type, subject_id, resource_type, resource_id, action, effect)
    WHERE deleted_at IS NULL;

-- 按资源查询授权（Authorize / LookupEntries 主路径）。
-- VP-3 约束要求存在 (tenant_id, resource_type, resource_id) 复合索引。
CREATE INDEX IF NOT EXISTS idx_ent_acl_resource
    ON ent_acl_entries (tenant_id, resource_type, resource_id)
    WHERE deleted_at IS NULL;

-- 按主体查询授权（「我的权限」与用户组展开）。
CREATE INDEX IF NOT EXISTS idx_ent_acl_subject
    ON ent_acl_entries (tenant_id, subject_type, subject_id)
    WHERE deleted_at IS NULL;

-- CountVisible 的覆盖索引：
--   子查询 `WHERE tenant_id = ? AND subject_key = ANY(?) AND resource_type = 'knowledge'
--            AND effect = ? AND action = ANY(?) AND deleted_at IS NULL`
--   需要 (tenant_id, subject_key) 前缀 + resource_id / effect / action 覆盖，
--   使其成为 Index Only Scan，避免回表读 10 万行。
CREATE INDEX IF NOT EXISTS idx_ent_acl_scope
    ON ent_acl_entries
       (tenant_id, subject_key, resource_type, effect, action, resource_id)
    WHERE deleted_at IS NULL;

-- 按 KB 编译授权范围。
CREATE INDEX IF NOT EXISTS idx_ent_acl_kb
    ON ent_acl_entries (tenant_id, kb_id)
    WHERE deleted_at IS NULL;

-- 过期条目清扫（定时任务）。部分索引，仅覆盖有过期时间的行。
CREATE INDEX IF NOT EXISTS idx_ent_acl_expires
    ON ent_acl_entries (expires_at)
    WHERE expires_at IS NOT NULL AND deleted_at IS NULL;

DO $$ BEGIN
    RAISE NOTICE '[Enterprise Migration 900002] ent_acl_entries ready';
END $$;
