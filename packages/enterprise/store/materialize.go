//go:build enterprise

package store

import (
	"context"
	"fmt"

	"gorm.io/gorm"
)

// ---------------------------------------------------------------------------
// 派生物化（写路径）
//
// 为什么需要物化：
//   读路径（CountVisible / VisibleKnowledgeIDs）只允许 LEFT JOIN 文档级条目
//   （VP-3：相关子查询 270ms vs LEFT JOIN 11ms）。而授权的权威定义分布在
//   KB → 文件夹链 → 文档三层。若读路径沿文件夹链回溯，就必须对 10 万文档
//   做前缀匹配 JOIN，代价远超预算。
//   因此把「文档的有效授权集合」物化为 ent_acl_entries 中
//   resource_type = 'knowledge' AND inherited = TRUE 的行。
//
// 不变量（Recompute 依赖，破坏即产生越权）：
//   1. resource_type = 'knowledge' AND inherited = TRUE  → 派生物，可整体删除重建
//   2. 其余所有行                                       → 授权源，Recompute 绝不触碰
//   3. 派生物与授权源可能落在同一唯一索引键上（文档显式 allow + 文件夹继承 allow）。
//      冲突时以授权源为准（ON CONFLICT DO NOTHING），语义上等价且不丢信息。
//
// 继承语义（评审 BR-01，务必不要「优化」掉）：
//   inherit_acl = false 只中断 **allow** 的向上继承，**不中断 deny**。
//   若连 deny 一起丢弃，会形成「断开继承即可绕过父级 deny」的越权路径。
//   因此 chain CTE 始终遍历完整链（deny 需要），只用 allow_broken 标记
//   哪些节点的 allow 不再生效。
// ---------------------------------------------------------------------------

// maxChainDepth 是文件夹链回溯深度上限，与 acl.MaxFolderDepth 一致。
// 防止 parent_id 出现环时无限递归。
const maxChainDepth = 20

// recomputeSQL 重建指定文档集合的物化继承条目。
//
// 必须在事务内执行，且与 acl_version 递增同事务（否则撤权会有可见窗口）。
//
// 步骤：
//   1. 删除目标文档的全部派生物（inherited = TRUE）
//   2. 沿文件夹链 + KB 重建派生物，ON CONFLICT DO NOTHING 让授权源优先
//
// 参数（命名参数，gorm 的 clause.NamedExpr）：
//   @tenant   租户 ID
//   @kb       知识库 ID
//   @kids     目标文档 ID 数组
const recomputeSQL = `
WITH RECURSIVE chain AS (
    -- 锚点：文档直接所属的文件夹。
    -- allow_broken 初值来自文档自身的 inherit_acl：
    -- 文档断开继承时，连直接父文件夹的 allow 都不再生效（但 deny 仍生效）。
    SELECT m.knowledge_id,
           f.id          AS folder_id,
           f.parent_id   AS parent_id,
           f.inherit_acl AS inherit_acl,
           0             AS depth,
           (NOT m.inherit_acl) AS allow_broken
    FROM ent_knowledge_meta m
    JOIN ent_folders f
      ON f.id        = m.folder_id
     AND f.tenant_id = m.tenant_id
     AND f.kb_id     = m.kb_id
     AND f.deleted_at IS NULL
    WHERE m.tenant_id    = @tenant
      AND m.kb_id        = @kb
      AND m.deleted_at   IS NULL
      AND m.folder_id   <> ''
      AND m.knowledge_id = ANY(@kids)

    UNION ALL

    -- 递归：向上回溯到根。allow_broken 一旦为真就不再恢复。
    SELECT c.knowledge_id,
           f.id,
           f.parent_id,
           f.inherit_acl,
           c.depth + 1,
           c.allow_broken OR (NOT f.inherit_acl)
    FROM chain c
    JOIN ent_folders f
      ON f.id        = c.parent_id
     AND f.tenant_id = @tenant
     AND f.kb_id     = @kb
     AND f.deleted_at IS NULL
    WHERE c.parent_id <> ''
      AND c.depth < @maxdepth
),
broken AS (
    -- 该文档的继承链上是否存在中断点。
    SELECT DISTINCT knowledge_id FROM chain WHERE allow_broken = TRUE
)
INSERT INTO ent_acl_entries
    (tenant_id, kb_id, resource_type, resource_id,
     subject_type, subject_id, action, effect, inherited, created_by, expires_at)
SELECT DISTINCT
    @tenant, @kb, 'knowledge', src.knowledge_id,
    src.subject_type, src.subject_id, src.action, src.effect, TRUE, src.created_by, src.expires_at
FROM (
    -- 分支 1：文件夹链上的授权源条目。
    -- deny 始终传递；allow 仅在继承未中断时传递。
    SELECT c.knowledge_id,
           e.subject_type, e.subject_id, e.action, e.effect, e.created_by, e.expires_at
    FROM chain c
    JOIN ent_acl_entries e
      ON e.tenant_id     = @tenant
     AND e.resource_type = 'folder'
     AND e.resource_id   = c.folder_id
     AND e.inherited     = FALSE
     AND e.deleted_at    IS NULL
    WHERE e.effect = 'deny' OR c.allow_broken = FALSE

    UNION ALL

    -- 分支 2：KB 级授权源条目。
    -- deny 始终传递；allow 仅在链上无中断点时传递。
    SELECT m.knowledge_id,
           e.subject_type, e.subject_id, e.action, e.effect, e.created_by, e.expires_at
    FROM ent_knowledge_meta m
    JOIN ent_acl_entries e
      ON e.tenant_id     = m.tenant_id
     AND e.resource_type = 'kb'
     AND e.resource_id   = m.kb_id
     AND e.inherited     = FALSE
     AND e.deleted_at    IS NULL
    LEFT JOIN broken b ON b.knowledge_id = m.knowledge_id
    WHERE m.tenant_id     = @tenant
      AND m.kb_id         = @kb
      AND m.deleted_at    IS NULL
      AND m.knowledge_id  = ANY(@kids)
      AND (e.effect = 'deny' OR b.knowledge_id IS NULL)
) src
ON CONFLICT DO NOTHING`

// deleteDerivedSQL 删除目标文档的全部派生物。
const deleteDerivedSQL = `
DELETE FROM ent_acl_entries
WHERE tenant_id     = @tenant
  AND kb_id         = @kb
  AND resource_type = 'knowledge'
  AND inherited     = TRUE
  AND deleted_at    IS NULL
  AND resource_id   = ANY(@kids)`

// bumpVersionSQL 递增目标文档的 acl_version（版本围栏）。
const bumpVersionSQL = `
UPDATE ent_knowledge_meta
SET acl_version = acl_version + 1,
    updated_at  = CURRENT_TIMESTAMP
WHERE tenant_id     = @tenant
  AND kb_id         = @kb
  AND deleted_at    IS NULL
  AND knowledge_id  = ANY(@kids)`

// recompute 在当前事务内重建指定文档的物化继承条目。
func recompute(
	ctx context.Context, tx *gorm.DB, tenantID int64, kbID string, kids []string,
) error {
	if len(kids) == 0 {
		return nil
	}

	if err := tx.WithContext(ctx).Exec(deleteDerivedSQL,
		sqlNamed("tenant", tenantID),
		sqlNamed("kb", kbID),
		sqlNamed("kids", kids),
	).Error; err != nil {
		return fmt.Errorf("delete derived entries: %w", err)
	}

	if err := tx.WithContext(ctx).Exec(recomputeSQL,
		sqlNamed("tenant", tenantID),
		sqlNamed("kb", kbID),
		sqlNamed("kids", kids),
		sqlNamed("maxdepth", maxChainDepth),
	).Error; err != nil {
		return fmt.Errorf("rebuild derived entries: %w", err)
	}
	return nil
}

// bumpVersion 在当前事务内递增 acl_version。
func bumpVersion(
	ctx context.Context, tx *gorm.DB, tenantID int64, kbID string, kids []string,
) error {
	if len(kids) == 0 {
		return nil
	}
	return tx.WithContext(ctx).Exec(bumpVersionSQL,
		sqlNamed("tenant", tenantID),
		sqlNamed("kb", kbID),
		sqlNamed("kids", kids),
	).Error
}

// docsInFolderSubtreeSQL 返回文件夹子树内的全部文档 ID。
// 依赖 idx_ent_folders_path_prefix（varchar_pattern_ops）支持前缀匹配。
const docsInFolderSubtreeSQL = `
SELECT m.knowledge_id
FROM ent_knowledge_meta m
JOIN ent_folders f
  ON f.id        = m.folder_id
 AND f.tenant_id = m.tenant_id
 AND f.kb_id     = m.kb_id
 AND f.deleted_at IS NULL
WHERE m.tenant_id   = @tenant
  AND m.kb_id       = @kb
  AND m.deleted_at  IS NULL
  AND m.folder_id  <> ''
  AND (f.id = @folder OR f.materialized_path LIKE @prefix)`

// docsInKBSQL 返回 KB 内的全部文档 ID。
const docsInKBSQL = `
SELECT knowledge_id
FROM ent_knowledge_meta
WHERE tenant_id = @tenant AND kb_id = @kb AND deleted_at IS NULL`

// affectedDocs 计算某个资源变更所影响的文档 ID 集合。
//
//   - knowledge：仅该文档
//   - folder：该文件夹及其全部后代下的文档（materialized_path 前缀匹配）
//   - kb：KB 内全部文档
func affectedDocs(
	ctx context.Context, tx *gorm.DB, tenantID int64, kbID, resType, resID string,
) ([]string, error) {
	switch resType {
	case "knowledge":
		return []string{resID}, nil

	case "folder":
		var folder struct {
			MaterializedPath string `gorm:"column:materialized_path"`
		}
		if err := tx.WithContext(ctx).Raw(
			`SELECT materialized_path FROM ent_folders
			 WHERE id = @folder AND tenant_id = @tenant AND kb_id = @kb AND deleted_at IS NULL`,
			sqlNamed("folder", resID),
			sqlNamed("tenant", tenantID),
			sqlNamed("kb", kbID),
		).Scan(&folder).Error; err != nil {
			return nil, fmt.Errorf("load folder path: %w", err)
		}
		if folder.MaterializedPath == "" {
			// 文件夹不存在或已软删除：无文档受影响。
			// 不报错——撤销一个已删除文件夹上的授权是合法的幂等操作。
			return nil, nil
		}

		var ids []string
		if err := tx.WithContext(ctx).Raw(docsInFolderSubtreeSQL,
			sqlNamed("tenant", tenantID),
			sqlNamed("kb", kbID),
			sqlNamed("folder", resID),
			sqlNamed("prefix", folder.MaterializedPath+"%"),
		).Scan(&ids).Error; err != nil {
			return nil, fmt.Errorf("load subtree docs: %w", err)
		}
		return ids, nil

	case "kb":
		var ids []string
		if err := tx.WithContext(ctx).Raw(docsInKBSQL,
			sqlNamed("tenant", tenantID),
			sqlNamed("kb", kbID),
		).Scan(&ids).Error; err != nil {
			return nil, fmt.Errorf("load kb docs: %w", err)
		}
		return ids, nil

	default:
		return nil, fmt.Errorf("%w: unknown resource type %q", ErrInvalidEntry, resType)
	}
}
