//go:build enterprise

package store

import (
	"context"
	"database/sql"
	"fmt"

	"gorm.io/gorm"
)

// initialFence 是无任何文档时的围栏初值。
//
// 取 1 而不是 0：0 在多数调用方语义里是「未初始化 / 无效」，
// 用 1 可以让「空库」与「已初始化但未变更」走同一条缓存路径。
const initialFence uint64 = 1

// CurrentFence 返回目标 KB 范围内 acl_version 的最大值。
//
// 围栏语义：任一文档的授权变更都会推高该值（Grant / Revoke / SetInheritACL
// 在同一事务内递增）。调用方据此判定缓存与预览令牌是否失效。
//
// 注意：acl_version 是**每文档**的（存在 ent_knowledge_meta 上），
// 围栏取 MAX —— 只要有一个文档变了，MAX 就可能变。
// 这是保守设计：宁可多失效一次缓存，不可漏失效（漏失效 = 撤权不生效）。
func (s *pgStore) CurrentFence(
	ctx context.Context, tenantID int64, kbIDs []string,
) (uint64, error) {
	if tenantID <= 0 {
		return 0, fmt.Errorf("%w: tenant id must be positive", ErrInvalidRequest)
	}
	if len(kbIDs) == 0 {
		return 0, fmt.Errorf("%w: empty kb ids", ErrInvalidRequest)
	}

	var v sql.NullInt64
	err := s.db.WithContext(ctx).Raw(
		`SELECT MAX(acl_version) FROM ent_knowledge_meta
		 WHERE tenant_id = ? AND kb_id = ANY(?) AND deleted_at IS NULL`,
		tenantID, kbIDs,
	).Scan(&v).Error
	if err != nil {
		return 0, fmt.Errorf("read fence: %w", err)
	}
	if !v.Valid {
		return initialFence, nil
	}
	return uint64(v.Int64), nil
}

// fenceInTx 在事务内读取单个 KB 的围栏。
func fenceInTx(
	ctx context.Context, tx *gorm.DB, tenantID int64, kbID string,
) (uint64, error) {
	var v sql.NullInt64
	err := tx.WithContext(ctx).Raw(
		`SELECT MAX(acl_version) FROM ent_knowledge_meta
		 WHERE tenant_id = ? AND kb_id = ? AND deleted_at IS NULL`,
		tenantID, kbID,
	).Scan(&v).Error
	if err != nil {
		return 0, fmt.Errorf("read fence in tx: %w", err)
	}
	if !v.Valid {
		return initialFence, nil
	}
	return uint64(v.Int64), nil
}
