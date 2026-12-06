-- 企业发行版迁移 900004：用户组、成员与嵌套闭包
--
-- 设计要点：
--   1. ent_groups 是企业自有实体，不复用上游 tenant_members / 角色体系：
--      上游角色是租户级三轴守卫（RBAC），用户组是 ACL 主体维度，两者语义不同。
--   2. 嵌套用**闭包表**（ent_group_closure）而非递归 CTE：
--      授权判定要把用户展开成全部祖先组，热路径不能承受递归查询。
--      闭包表让「用户 → 全部所属组」变成一次索引扫描。
--   3. 深度上限 8：当前策略只允许一层嵌套（见 acl.SubjectGroup 注释），
--      schema 放宽到 8 是为后续放开留余量；应用层须按策略校验实际层数。
--   4. source = 'idp' 的组由 IdP 同步，external_id 是同步幂等键；
--      本地组（source = 'local'）external_id 为空。

-- ---------------------------------------------------------------------------
-- 1) ent_groups：用户组
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS ent_groups (
    id          VARCHAR(36)  PRIMARY KEY,

    tenant_id   BIGINT       NOT NULL,

    name        VARCHAR(128) NOT NULL,
    description TEXT         NOT NULL DEFAULT '',

    -- local / idp
    source      VARCHAR(16)  NOT NULL DEFAULT 'local',
    external_id VARCHAR(128) NOT NULL DEFAULT '',

    created_at  TIMESTAMPTZ  NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at  TIMESTAMPTZ  NOT NULL DEFAULT CURRENT_TIMESTAMP,
    deleted_at  TIMESTAMPTZ  NULL,

    CONSTRAINT chk_ent_groups_source
        CHECK (source IN ('local','idp')),
    -- IdP 同步的组必须有外部 ID，否则同步无法幂等。
    CONSTRAINT chk_ent_groups_external_id
        CHECK ((source = 'idp' AND external_id <> '') OR source = 'local'),
    CONSTRAINT chk_ent_groups_name_not_blank
        CHECK (btrim(name) <> '')
);

-- 同租户内组名唯一。
CREATE UNIQUE INDEX IF NOT EXISTS idx_ent_groups_name
    ON ent_groups (tenant_id, name)
    WHERE deleted_at IS NULL;

-- IdP 同步幂等键。
CREATE UNIQUE INDEX IF NOT EXISTS idx_ent_groups_external
    ON ent_groups (tenant_id, source, external_id)
    WHERE deleted_at IS NULL AND external_id <> '';

-- ---------------------------------------------------------------------------
-- 2) ent_group_members：组成员（用户或子组）
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS ent_group_members (
    tenant_id   BIGINT       NOT NULL,
    group_id    VARCHAR(36)  NOT NULL,
    -- user / group（group 表示嵌套子组）
    member_type VARCHAR(16)  NOT NULL,
    member_id   VARCHAR(64)  NOT NULL,

    created_at  TIMESTAMPTZ  NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at  TIMESTAMPTZ  NOT NULL DEFAULT CURRENT_TIMESTAMP,
    deleted_at  TIMESTAMPTZ  NULL,

    PRIMARY KEY (tenant_id, group_id, member_type, member_id),

    CONSTRAINT chk_ent_gm_member_type
        CHECK (member_type IN ('user','group')),
    -- 自引用防护：组不能把自己作为成员（会造成闭包表自环）。
    CONSTRAINT chk_ent_gm_not_self
        CHECK (NOT (member_type = 'group' AND member_id = group_id))
);

-- 反查：某个用户 / 子组属于哪些组（授权展开的起点）。
CREATE INDEX IF NOT EXISTS idx_ent_gm_member
    ON ent_group_members (tenant_id, member_type, member_id)
    WHERE deleted_at IS NULL;

-- ---------------------------------------------------------------------------
-- 3) ent_group_closure：祖先-后代闭包
-- ---------------------------------------------------------------------------
-- 每一行表示「descendant_id 是 ancestor_id 的后代（含自身，depth = 0）」。
-- 写入必须与 ent_group_members 的变更在同一事务内完成，
-- 且必须由 store 层重算整条链——手工 INSERT 闭包行视为缺陷。
CREATE TABLE IF NOT EXISTS ent_group_closure (
    tenant_id     BIGINT       NOT NULL,
    ancestor_id   VARCHAR(36)  NOT NULL,
    descendant_id VARCHAR(36)  NOT NULL,

    -- 0 = 自身。硬上限 8（见设计要点 3）。
    depth         INT          NOT NULL DEFAULT 0,

    created_at    TIMESTAMPTZ  NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at    TIMESTAMPTZ  NOT NULL DEFAULT CURRENT_TIMESTAMP,

    PRIMARY KEY (tenant_id, ancestor_id, descendant_id),

    CONSTRAINT chk_ent_gc_depth
        CHECK (depth >= 0 AND depth <= 8),
    CONSTRAINT chk_ent_gc_self_depth
        CHECK ((ancestor_id = descendant_id) = (depth = 0))
);

-- 反向：某个组/用户的全部祖先（授权判定把主体展开成组列表时使用）。
CREATE INDEX IF NOT EXISTS idx_ent_gc_descendant
    ON ent_group_closure (tenant_id, descendant_id, ancestor_id);

DO $$ BEGIN
    RAISE NOTICE '[Enterprise Migration 900004] ent_groups / members / closure ready';
END $$;
