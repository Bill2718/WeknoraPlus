//go:build enterprise

package store

import (
	"context"
	"database/sql"
	"fmt"

	"gorm.io/gorm"

	"github.com/Tencent/WeKnora/packages/enterprise/acl"
)

// sqlNamed 构造 gorm 命名参数。
// gorm 的 Raw 在 SQL 含 '@' 时会走 clause.NamedExpr，支持 @name 占位符。
func sqlNamed(name string, v any) any { return sql.Named(name, v) }

// validateEntry 校验授权条目。fail-closed：任何非法输入都拒绝，不做「尽力而为」。
func validateEntry(e *EntACLEntry) error {
	if e.TenantID <= 0 {
		return fmt.Errorf("%w: tenant id must be positive", ErrInvalidEntry)
	}
	if !acl.ResourceType(e.ResourceType).Valid() {
		return fmt.Errorf("%w: invalid resource type %q", ErrInvalidEntry, e.ResourceType)
	}
	if e.ResourceID == "" {
		return fmt.Errorf("%w: blank resource id", ErrInvalidEntry)
	}
	if !acl.SubjectType(e.SubjectType).Valid() {
		return fmt.Errorf("%w: invalid subject type %q", ErrInvalidEntry, e.SubjectType)
	}
	if !acl.Action(e.Action).Valid() {
		return fmt.Errorf("%w: invalid action %q", ErrInvalidEntry, e.Action)
	}
	if e.Effect == "" {
		e.Effect = string(acl.EffectAllow)
	}
	if e.Effect != string(acl.EffectAllow) && e.Effect != string(acl.EffectDeny) {
		return fmt.Errorf("%w: invalid effect %q", ErrInvalidEntry, e.Effect)
	}
	// tenant_all 没有具体主体 ID；其余主体类型必须有 ID。
	// 与 chk_ent_acl_subject_id 约束保持一致，避免把错误推迟到数据库层。
	if e.SubjectType == string(acl.SubjectTenantAll) {
		if e.SubjectID != "" {
			return fmt.Errorf("%w: tenant_all subject must have empty subject id", ErrInvalidEntry)
		}
	} else if e.SubjectID == "" {
		return fmt.Errorf("%w: subject %s requires subject id", ErrInvalidEntry, e.SubjectType)
	}
	// Grant 只能创建授权源。派生物由 Recompute 生成，手工写入会与
	// 重算结果冲突，产生「删不掉的幽灵授权」。
	e.Inherited = false
	return nil
}

// resolveKBID 补齐冗余的 kb_id。
func resolveKBID(ctx context.Context, tx *gorm.DB, e EntACLEntry) (string, error) {
	if e.KBID != "" {
		return e.KBID, nil
	}

	switch e.ResourceType {
	case "kb":
		// KB 级授权的冗余 kb_id 必须等于 resource_id（chk_ent_acl_kb_self）。
		return e.ResourceID, nil

	case "knowledge":
		var kbID sql.NullString
		if err := tx.WithContext(ctx).Raw(
			`SELECT kb_id FROM ent_knowledge_meta WHERE knowledge_id = @id AND tenant_id = @tenant`,
			sqlNamed("id", e.ResourceID), sqlNamed("tenant", e.TenantID),
		).Scan(&kbID).Error; err != nil {
			return "", fmt.Errorf("resolve kb for knowledge: %w", err)
		}
		if !kbID.Valid || kbID.String == "" {
			return "", fmt.Errorf("%w: knowledge %s", ErrResourceNotFound, e.ResourceID)
		}
		return kbID.String, nil

	case "folder":
		var kbID sql.NullString
		if err := tx.WithContext(ctx).Raw(
			`SELECT kb_id FROM ent_folders
			 WHERE id = @id AND tenant_id = @tenant AND deleted_at IS NULL`,
			sqlNamed("id", e.ResourceID), sqlNamed("tenant", e.TenantID),
		).Scan(&kbID).Error; err != nil {
			return "", fmt.Errorf("resolve kb for folder: %w", err)
		}
		if !kbID.Valid || kbID.String == "" {
			return "", fmt.Errorf("%w: folder %s", ErrResourceNotFound, e.ResourceID)
		}
		return kbID.String, nil

	default:
		return "", fmt.Errorf("%w: unknown resource type %q", ErrInvalidEntry, e.ResourceType)
	}
}

// grantSQL 幂等授予。
//
// 冲突目标是部分唯一索引 idx_ent_acl_unique（含 effect，支持 allow+deny 并存）。
// 已存在时更新元数据并**复活**（deleted_at = NULL），
// 使「撤销后再授予」无需先物理删除，审计痕迹得以保留。
const grantSQL = `
INSERT INTO ent_acl_entries
    (tenant_id, kb_id, resource_type, resource_id,
     subject_type, subject_id, action, effect, inherited, created_by, expires_at)
VALUES
    (@tenant, @kb, @rtype, @rid, @stype, @sid, @action, @effect, FALSE, @by, @expires)
ON CONFLICT (tenant_id, subject_type, subject_id, resource_type, resource_id, action, effect)
    WHERE deleted_at IS NULL
DO UPDATE SET
    kb_id      = EXCLUDED.kb_id,
    created_by = EXCLUDED.created_by,
    expires_at = EXCLUDED.expires_at,
    deleted_at = NULL,
    updated_at = CURRENT_TIMESTAMP
RETURNING id`

// Grant 授予（或幂等恢复）一条授权条目，返回变更后的 acl_version 围栏。
//
// 同一事务内完成：写入条目 → 重算派生物 → 递增 acl_version。
// 三者必须原子：只写条目不重算会让继承授权滞后；
// 只重算不递增会让缓存与预览令牌继续信任旧围栏（撤权不生效）。
func (s *pgStore) Grant(ctx context.Context, entry EntACLEntry) (uint64, error) {
	if err := validateEntry(&entry); err != nil {
		return 0, err
	}

	var fence uint64
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		kbID, err := resolveKBID(ctx, tx, entry)
		if err != nil {
			return err
		}
		entry.KBID = kbID

		var newID uint64
		if err := tx.WithContext(ctx).Raw(grantSQL,
			sqlNamed("tenant", entry.TenantID),
			sqlNamed("kb", entry.KBID),
			sqlNamed("rtype", entry.ResourceType),
			sqlNamed("rid", entry.ResourceID),
			sqlNamed("stype", entry.SubjectType),
			sqlNamed("sid", entry.SubjectID),
			sqlNamed("action", entry.Action),
			sqlNamed("effect", entry.Effect),
			sqlNamed("by", entry.CreatedBy),
			sqlNamed("expires", entry.ExpiresAt),
		).Scan(&newID).Error; err != nil {
			return fmt.Errorf("upsert acl entry: %w", err)
		}

		kids, err := affectedDocs(ctx, tx, entry.TenantID, entry.KBID,
			entry.ResourceType, entry.ResourceID)
		if err != nil {
			return err
		}

		// 文档级授权源不需要重算：读路径直接命中它。
		// kb / folder 级授权源必须重算，否则继承授权不会生效。
		if entry.ResourceType != "knowledge" {
			if err := recompute(ctx, tx, entry.TenantID, entry.KBID, kids); err != nil {
				return err
			}
		}

		if err := bumpVersion(ctx, tx, entry.TenantID, entry.KBID, kids); err != nil {
			return err
		}

		f, err := fenceInTx(ctx, tx, entry.TenantID, entry.KBID)
		if err != nil {
			return err
		}
		fence = f
		return nil
	})
	if err != nil {
		return 0, err
	}
	return fence, nil
}

// revokeSQL 软删除一条授权条目并返回其归属信息。
const revokeSQL = `
UPDATE ent_acl_entries
SET deleted_at = CURRENT_TIMESTAMP,
    updated_at = CURRENT_TIMESTAMP
WHERE id = @id AND tenant_id = @tenant AND deleted_at IS NULL
RETURNING kb_id, resource_type, resource_id, inherited`

// Revoke 软删除一条授权条目。
//
// 软删除而非物理删除：授权变更必须可审计（谁在什么时候撤销了什么）。
// 目标不存在时返回 ErrResourceNotFound——不静默成功，
// 否则调用方会误以为撤权已生效（fail-open）。
func (s *pgStore) Revoke(ctx context.Context, tenantID int64, entryID uint64) error {
	if tenantID <= 0 {
		return fmt.Errorf("%w: tenant id must be positive", ErrInvalidEntry)
	}
	if entryID == 0 {
		return fmt.Errorf("%w: entry id must be positive", ErrInvalidEntry)
	}

	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var rec struct {
			KBID         string `gorm:"column:kb_id"`
			ResourceType string `gorm:"column:resource_type"`
			ResourceID   string `gorm:"column:resource_id"`
			Inherited    bool   `gorm:"column:inherited"`
		}
		if err := tx.WithContext(ctx).Raw(revokeSQL,
			sqlNamed("id", entryID), sqlNamed("tenant", tenantID),
		).Scan(&rec).Error; err != nil {
			return fmt.Errorf("revoke acl entry: %w", err)
		}
		if rec.ResourceID == "" {
			return fmt.Errorf("%w: acl entry %d in tenant %d", ErrResourceNotFound, entryID, tenantID)
		}

		kids, err := affectedDocs(ctx, tx, tenantID, rec.KBID, rec.ResourceType, rec.ResourceID)
		if err != nil {
			return err
		}

		// 文档级授权源被撤销：读路径不再命中，无需重算。
		// 其余情况（kb / folder 授权源、文档级派生物）都必须重算。
		if rec.ResourceType != "knowledge" || rec.Inherited {
			if err := recompute(ctx, tx, tenantID, rec.KBID, kids); err != nil {
				return err
			}
		}

		return bumpVersion(ctx, tx, tenantID, rec.KBID, kids)
	})
}

// SetInheritACL 切换资源的继承开关，返回受影响并重算的文档数。
//
// 语义边界（评审 BR-01）：inherit_acl = false 只中断 allow 的向上继承，
// **不中断 deny**。重算逻辑在 materialize.go 的 chain CTE 中实现，
// 本方法只负责更新开关并触发重算。
func (s *pgStore) SetInheritACL(
	ctx context.Context, ref acl.Resource, inherit bool,
) (int, error) {
	if ref.TenantID <= 0 {
		return 0, fmt.Errorf("%w: tenant id must be positive", ErrInvalidRequest)
	}
	if ref.ID == "" {
		return 0, fmt.Errorf("%w: blank resource id", ErrInvalidRequest)
	}

	var affected int
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		switch ref.Type {
		case acl.ResourceKnowledge:
			var kbID sql.NullString
			if err := tx.WithContext(ctx).Raw(
				`UPDATE ent_knowledge_meta
				 SET inherit_acl = @inherit, updated_at = CURRENT_TIMESTAMP
				 WHERE knowledge_id = @id AND tenant_id = @tenant AND deleted_at IS NULL
				 RETURNING kb_id`,
				sqlNamed("inherit", inherit),
				sqlNamed("id", ref.ID),
				sqlNamed("tenant", ref.TenantID),
			).Scan(&kbID).Error; err != nil {
				return fmt.Errorf("set knowledge inherit_acl: %w", err)
			}
			if !kbID.Valid || kbID.String == "" {
				return fmt.Errorf("%w: knowledge %s", ErrResourceNotFound, ref.ID)
			}

			kids := []string{ref.ID}
			if err := recompute(ctx, tx, ref.TenantID, kbID.String, kids); err != nil {
				return err
			}
			if err := bumpVersion(ctx, tx, ref.TenantID, kbID.String, kids); err != nil {
				return err
			}
			affected = len(kids)
			return nil

		case acl.ResourceFolder:
			var kbID sql.NullString
			if err := tx.WithContext(ctx).Raw(
				`UPDATE ent_folders
				 SET inherit_acl = @inherit, updated_at = CURRENT_TIMESTAMP
				 WHERE id = @id AND tenant_id = @tenant AND deleted_at IS NULL
				 RETURNING kb_id`,
				sqlNamed("inherit", inherit),
				sqlNamed("id", ref.ID),
				sqlNamed("tenant", ref.TenantID),
			).Scan(&kbID).Error; err != nil {
				return fmt.Errorf("set folder inherit_acl: %w", err)
			}
			if !kbID.Valid || kbID.String == "" {
				return fmt.Errorf("%w: folder %s", ErrResourceNotFound, ref.ID)
			}

			kids, err := affectedDocs(ctx, tx, ref.TenantID, kbID.String, "folder", ref.ID)
			if err != nil {
				return err
			}
			if err := recompute(ctx, tx, ref.TenantID, kbID.String, kids); err != nil {
				return err
			}
			if err := bumpVersion(ctx, tx, ref.TenantID, kbID.String, kids); err != nil {
				return err
			}
			affected = len(kids)
			return nil

		default:
			// KB 级没有 inherit_acl 开关：KB 是继承链的终点，
			// 「KB 不被继承」没有意义。拒绝而不是静默忽略。
			return fmt.Errorf("%w: inherit_acl not supported on %s", ErrInvalidRequest, ref.Type)
		}
	})
	if err != nil {
		return 0, err
	}
	return affected, nil
}
