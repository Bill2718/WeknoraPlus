package store

import (
	"context"
	"math"
)

// UserSubject exposes only the fields displayed by the document grant picker.
type UserSubject struct {
	ID       string
	Username string
}

// ListUserSubjects includes active members of the owner and of workspaces
// reached by this KB's live shares. The caller must authorize management first.
func (s *Store) ListUserSubjects(
	ctx context.Context, owner int64, kb, query string, page, size int,
) ([]UserSubject, bool, error) {
	if owner <= 0 || owner > math.MaxInt32 || kb == "" || len(query) > 200 ||
		page < 1 || page > 1000000 || size < 1 || size > 100 {
		return nil, false, ErrInvalid
	}

	// Mirror CheckTenantKBPermission: a share lapses when its source leaves
	// the organization. A workspace's representative is not its only member.
	workspaces := s.db.Table("kb_shares AS sh").
		Select("recipient.tenant_id").
		Joins("JOIN organizations o ON o.id = sh.organization_id AND o.deleted_at IS NULL").
		Joins("JOIN organization_tenant_members src ON src.organization_id = o.id AND src.tenant_id = sh.source_tenant_id").
		Joins("JOIN organization_tenant_members recipient ON recipient.organization_id = o.id").
		Where("sh.knowledge_base_id = ? AND sh.source_tenant_id = ? AND sh.deleted_at IS NULL", kb, owner).
		Where("sh.permission IN ('viewer','editor','admin') AND recipient.role IN ('viewer','editor','admin')")

	db := s.db.WithContext(ctx).Table("tenant_members AS tm").
		Select("u.id, u.username").
		Joins("JOIN tenants t ON t.id = tm.tenant_id AND t.deleted_at IS NULL AND t.status = 'active'").
		Joins("JOIN users u ON u.id = tm.user_id AND u.deleted_at IS NULL AND u.is_active").
		Where("(tm.tenant_id = ? OR tm.tenant_id IN (?))", owner, workspaces).
		Where("tm.status = 'active' AND tm.deleted_at IS NULL")
	if query != "" {
		db = db.Where("strpos(lower(u.email),lower(?)) > 0 OR strpos(lower(u.username),lower(?)) > 0", query, query)
	}

	// Deduplicate before paging, keeping the original membership ordering
	// when there is no share. One extra row avoids a separate count query.
	var users []UserSubject
	err := db.Group("u.id, u.username").Order("MIN(tm.joined_at), MIN(tm.id)").
		Offset((page - 1) * size).Limit(size + 1).Scan(&users).Error
	if err != nil {
		return nil, false, err
	}
	if len(users) > size {
		return users[:size], true, nil
	}
	return users, false, nil
}
