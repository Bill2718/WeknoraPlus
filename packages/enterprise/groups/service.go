//go:build enterprise

// Package groups 实现二期用户组与成员关系。
//
// 设计要点（见 docs/企业级权限管理升级方案.md FR-25 / FR-26 / FR-27）：
//   - 支持一层嵌套（group 含 group），用闭包表物化传递关系
//   - 闭包 depth 硬上限 8（迁移 CHECK 约束），防止 IdP 异常数据导致递归失控
//   - source 区分 local（平台维护）与 idp（外部同步），idp 必须带 external_id
//   - 同步移除成员有阈值保护（EX-15 / AC-46）：超阈值整批中止，不执行任何移除
//   - 组被删除后引用它的 ACL 条目保留不清理（BR-04：审计连续性）
package groups

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// MaxNestingDepth 是组嵌套深度硬上限（与迁移 CHECK 约束一致）。
const MaxNestingDepth = 8

// Source 是用户组来源。
type Source string

const (
	// SourceLocal 平台本地维护。
	SourceLocal Source = "local"
	// SourceIDP 外部身份源同步（OIDC / 企微 / 飞书 / LDAP）。
	SourceIDP Source = "idp"
)

// MemberType 是组成员类型。
type MemberType string

const (
	// MemberUser 用户。
	MemberUser MemberType = "user"
	// MemberGroup 嵌套组。
	MemberGroup MemberType = "group"
)

// 错误定义。
var (
	// ErrNotFound 组不存在。
	ErrNotFound = errors.New("groups: not found")
	// ErrNameConflict 组名冲突。
	ErrNameConflict = errors.New("groups: name conflict")
	// ErrCycleDetected 嵌套会造成循环引用。
	ErrCycleDetected = errors.New("groups: cycle detected")
	// ErrDepthExceeded 嵌套深度超限。
	ErrDepthExceeded = errors.New("groups: nesting depth exceeded")
	// ErrExternalIDRequired idp 来源必须提供 external_id。
	ErrExternalIDRequired = errors.New("groups: idp source requires external_id")
	// ErrSyncAborted 同步移除成员数超阈值，整批中止（EX-15）。
	ErrSyncAborted = errors.New("groups: sync aborted due to removal threshold")
	// ErrMemberNotFound 成员关系不存在。
	ErrMemberNotFound = errors.New("groups: member not found")
)

// Group 是用户组。
type Group struct {
	ID          string     `gorm:"column:id;primaryKey;type:varchar(36)"`
	TenantID    int64      `gorm:"column:tenant_id;not null"`
	Name        string     `gorm:"column:name;not null;type:varchar(128)"`
	Description string     `gorm:"column:description;not null"`
	Source      Source     `gorm:"column:source;not null;type:varchar(16)"`
	ExternalID  string     `gorm:"column:external_id;not null;type:varchar(128)"`
	CreatedAt   time.Time  `gorm:"column:created_at"`
	UpdatedAt   time.Time  `gorm:"column:updated_at"`
	DeletedAt   *time.Time `gorm:"column:deleted_at"`
}

// TableName 指定表名。
func (Group) TableName() string { return "ent_groups" }

// Member 是组成员关系。
type Member struct {
	TenantID   int64      `gorm:"column:tenant_id;not null"`
	GroupID    string     `gorm:"column:group_id;not null;type:varchar(36)"`
	MemberType MemberType `gorm:"column:member_type;not null;type:varchar(16)"`
	MemberID   string     `gorm:"column:member_id;not null;type:varchar(64)"`
	CreatedAt  time.Time  `gorm:"column:created_at"`
	UpdatedAt  time.Time  `gorm:"column:updated_at"`
	DeletedAt  *time.Time `gorm:"column:deleted_at"`
}

// TableName 指定表名。
func (Member) TableName() string { return "ent_group_members" }

// closure 是闭包表行（内部使用）。
type closure struct {
	TenantID     int64  `gorm:"column:tenant_id;not null"`
	AncestorID   string `gorm:"column:ancestor_id;not null;type:varchar(36)"`
	DescendantID string `gorm:"column:descendant_id;not null;type:varchar(36)"`
	Depth        int    `gorm:"column:depth;not null"`
}

// TableName 指定表名。
func (closure) TableName() string { return "ent_group_closure" }

// SyncReport 是同步结果报告。
type SyncReport struct {
	// Added 新增成员数。
	Added int
	// Removed 移除成员数。
	Removed int
	// Aborted 是否因超阈值而中止。
	Aborted bool
	// AbortReason 中止原因。
	AbortReason string
}

// SyncOptions 是同步选项。
type SyncOptions struct {
	// MaxRemovalRatio 允许移除的成员比例上限（0~1）。
	//
	// 超出则整批中止，不执行任何移除（EX-15 / AC-46）。
	// 防止 IdP 配置错误导致大面积失权。
	MaxRemovalRatio float64
	// MaxRemovalCount 允许移除的绝对数量上限（0 表示不限制）。
	MaxRemovalCount int
	// DryRun 只计算不执行。
	DryRun bool
}

// Service 是用户组服务接口。
type Service interface {
	// Create 创建用户组。
	Create(ctx context.Context, g *Group) error

	// Get 按 ID 查询。
	Get(ctx context.Context, tenantID int64, id string) (*Group, error)

	// List 列出租户内全部组。
	List(ctx context.Context, tenantID int64) ([]Group, error)

	// AddMember 添加成员（user 或嵌套 group）。
	//
	// 嵌套组时会重算闭包，并检测循环引用与深度上限。
	AddMember(ctx context.Context, tenantID int64, groupID string, m MemberType, memberID string) error

	// RemoveMember 移除成员。
	RemoveMember(ctx context.Context, tenantID int64, groupID string, m MemberType, memberID string) error

	// Members 返回组的直接成员。
	Members(ctx context.Context, tenantID int64, groupID string) ([]Member, error)

	// ExpandUserGroups 展开用户所属的全部组 ID（含嵌套传递）。
	//
	// 授权判定用它构造 subjectKeys（见 acl 层的用户组展开）。
	ExpandUserGroups(ctx context.Context, tenantID int64, userID string) ([]string, error)

	// SyncMembers 从外部源同步成员关系。
	//
	// 关键（EX-15 / AC-46）：移除数超阈值时**整批中止，不执行任何移除**
	// （不是"移除 20 人后中止"）。
	SyncMembers(
		ctx context.Context, tenantID int64, groupID string, memberIDs []string, opts SyncOptions,
	) (*SyncReport, error)

	// SoftDelete 软删除组。
	//
	// 关键（BR-04）：引用该组的 ACL 条目**保留不清理**（审计连续性）。
	// 组解析失败即视为无权限（fail-closed）。
	SoftDelete(ctx context.Context, tenantID int64, groupID string) error

	// OrphanEntries 返回引用已删除组的 ACL 条目数（巡检用，M-04）。
	OrphanEntries(ctx context.Context, tenantID int64) (int, error)
}

// pgService 是基于 PostgreSQL 的实现。
type pgService struct {
	db    *gorm.DB
	newID func() string
}

// NewService 构造服务。
func NewService(db *gorm.DB) Service {
	return &pgService{db: db, newID: uuid.NewString}
}

// Create 创建用户组。
func (s *pgService) Create(ctx context.Context, g *Group) error {
	if g.Name == "" {
		return fmt.Errorf("%w: empty name", ErrNameConflict)
	}
	// 迁移 CHECK 约束：idp 来源必须带 external_id。
	if g.Source == SourceIDP && g.ExternalID == "" {
		return ErrExternalIDRequired
	}
	if g.ID == "" {
		g.ID = s.newID()
	}

	// 组名唯一检查。
	var count int64
	err := s.db.WithContext(ctx).Model(&Group{}).
		Where("tenant_id = ? AND name = ? AND deleted_at IS NULL", g.TenantID, g.Name).
		Count(&count).Error
	if err != nil {
		return err
	}
	if count > 0 {
		return fmt.Errorf("%w: %q", ErrNameConflict, g.Name)
	}

	return s.db.WithContext(ctx).Create(g).Error
}

// Get 按 ID 查询。
func (s *pgService) Get(ctx context.Context, tenantID int64, id string) (*Group, error) {
	var g Group
	err := s.db.WithContext(ctx).
		Where("tenant_id = ? AND id = ? AND deleted_at IS NULL", tenantID, id).
		First(&g).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &g, nil
}

// List 列出租户内全部组。
func (s *pgService) List(ctx context.Context, tenantID int64) ([]Group, error) {
	var out []Group
	err := s.db.WithContext(ctx).
		Where("tenant_id = ? AND deleted_at IS NULL", tenantID).
		Order("name ASC").
		Find(&out).Error
	return out, err
}

// AddMember 添加成员。
func (s *pgService) AddMember(
	ctx context.Context, tenantID int64, groupID string, m MemberType, memberID string,
) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 验证组存在。
		var g Group
		err := tx.Where("tenant_id = ? AND id = ? AND deleted_at IS NULL", tenantID, groupID).
			First(&g).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}

		now := time.Now().UTC()
		member := Member{
			TenantID:   tenantID,
			GroupID:    groupID,
			MemberType: m,
			MemberID:   memberID,
			CreatedAt:  now,
			UpdatedAt:  now,
		}
		// 幂等：已存在则恢复（清除 deleted_at）。
		err = tx.Where("tenant_id = ? AND group_id = ? AND member_type = ? AND member_id = ?",
			tenantID, groupID, m, memberID).
			Assign(map[string]any{"deleted_at": nil, "updated_at": now}).
			FirstOrCreate(&member).Error
		if err != nil {
			return err
		}

		// 嵌套组：重算闭包。
		if m == MemberGroup {
			return s.rebuildClosure(ctx, tx, tenantID, groupID, memberID)
		}
		return nil
	})
}

// rebuildClosure 重算嵌套闭包。
//
// 闭包表语义：(ancestor, descendant, depth)，depth=0 表示自身。
// 加入 groupID → memberID（memberID 是组）时：
//  1. 自身行 (G, G, 0) 与 (M, M, 0) 必须存在
//  2. 新增 (G, M, 1)
//  3. G 的所有祖先 → M 的所有后代（depth = 祖先到 G 的深度 + 1 + M 到后代的深度）
//
// 循环引用检测：若 memberID 已是 groupID 的祖先，则拒绝。
func (s *pgService) rebuildClosure(
	ctx context.Context, tx *gorm.DB, tenantID int64, groupID, memberID string,
) error {
	// 循环引用检测：memberID 是否已是 groupID 的祖先。
	var cycleCount int64
	err := tx.Model(&closure{}).
		Where("tenant_id = ? AND ancestor_id = ? AND descendant_id = ? AND depth > 0",
			tenantID, memberID, groupID).
		Count(&cycleCount).Error
	if err != nil {
		return err
	}
	if cycleCount > 0 {
		return ErrCycleDetected
	}

	// 自身行（幂等）。
	now := time.Now().UTC()
	for _, id := range []string{groupID, memberID} {
		err = tx.Where("tenant_id = ? AND ancestor_id = ? AND descendant_id = ?",
			tenantID, id, id).
			FirstOrCreate(&closure{
				TenantID: tenantID, AncestorID: id, DescendantID: id, Depth: 0,
			}).Error
		if err != nil {
			return err
		}
	}
	_ = now

	// 深度检查：memberID 的后代深度 + groupID 的祖先深度 + 1。
	var maxAncestorDepth, maxDescendantDepth int
	err = tx.Model(&closure{}).
		Where("tenant_id = ? AND descendant_id = ?", tenantID, groupID).
		Select("COALESCE(MAX(depth), 0)").
		Scan(&maxAncestorDepth).Error
	if err != nil {
		return err
	}
	err = tx.Model(&closure{}).
		Where("tenant_id = ? AND ancestor_id = ?", tenantID, memberID).
		Select("COALESCE(MAX(depth), 0)").
		Scan(&maxDescendantDepth).Error
	if err != nil {
		return err
	}

	if maxAncestorDepth+1+maxDescendantDepth > MaxNestingDepth {
		return fmt.Errorf("%w: %d > %d",
			ErrDepthExceeded, maxAncestorDepth+1+maxDescendantDepth, MaxNestingDepth)
	}

	// 插入传递闭包行：groupID 的祖先 × memberID 的后代。
	// 用 SQL 批量插入避免应用层递归。
	err = tx.Exec(`
		INSERT INTO ent_group_closure (tenant_id, ancestor_id, descendant_id, depth, created_at, updated_at)
		SELECT a.tenant_id, a.ancestor_id, d.descendant_id, a.depth + 1 + d.depth, ?, ?
		FROM ent_group_closure a
		CROSS JOIN ent_group_closure d
		WHERE a.tenant_id = ? AND a.descendant_id = ?
		  AND d.tenant_id = ? AND d.ancestor_id = ?
		ON CONFLICT (tenant_id, ancestor_id, descendant_id) DO NOTHING
	`, now, now, tenantID, groupID, tenantID, memberID).Error

	return err
}

// RemoveMember 移除成员。
func (s *pgService) RemoveMember(
	ctx context.Context, tenantID int64, groupID string, m MemberType, memberID string,
) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		now := time.Now().UTC()
		result := tx.Model(&Member{}).
			Where("tenant_id = ? AND group_id = ? AND member_type = ? AND member_id = ? AND deleted_at IS NULL",
				tenantID, groupID, m, memberID).
			Updates(map[string]any{"deleted_at": now, "updated_at": now})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return ErrMemberNotFound
		}

		// 嵌套组：清理相关闭包行。
		if m == MemberGroup {
			return tx.Where("tenant_id = ? AND ancestor_id = ? AND descendant_id = ? AND depth > 0",
				tenantID, groupID, memberID).
				Delete(&closure{}).Error
		}
		return nil
	})
}

// Members 返回组的直接成员。
func (s *pgService) Members(ctx context.Context, tenantID int64, groupID string) ([]Member, error) {
	var out []Member
	err := s.db.WithContext(ctx).
		Where("tenant_id = ? AND group_id = ? AND deleted_at IS NULL", tenantID, groupID).
		Order("member_type ASC, member_id ASC").
		Find(&out).Error
	return out, err
}

// ExpandUserGroups 展开用户所属的全部组（含嵌套传递）。
//
// 路径：user → 直接组（ent_group_members）
//
//	→ 闭包表展开嵌套（ent_group_closure 的 ancestor_id）
//
// 授权判定用它构造 subjectKeys（见 acl 层的用户组展开）。
func (s *pgService) ExpandUserGroups(
	ctx context.Context, tenantID int64, userID string,
) ([]string, error) {
	var groupIDs []string
	err := s.db.WithContext(ctx).Raw(`
		SELECT DISTINCT c.ancestor_id
		FROM ent_group_members m
		JOIN ent_group_closure c
		  ON c.tenant_id = m.tenant_id
		 AND c.descendant_id = m.group_id
		WHERE m.tenant_id = ?
		  AND m.member_type = 'user'
		  AND m.member_id = ?
		  AND m.deleted_at IS NULL
	`, tenantID, userID).Scan(&groupIDs).Error
	if err != nil {
		return nil, err
	}
	return groupIDs, nil
}

// SyncMembers 从外部源同步成员关系。
//
// 关键（EX-15 / AC-46）：移除数超阈值时**整批中止，不执行任何移除**。
// 不是"移除 20 人后中止" —— 部分执行会造成难以排查的中间状态。
func (s *pgService) SyncMembers(
	ctx context.Context, tenantID int64, groupID string, memberIDs []string, opts SyncOptions,
) (*SyncReport, error) {
	report := &SyncReport{}

	return report, s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 读取当前成员。
		var current []Member
		err := tx.Where("tenant_id = ? AND group_id = ? AND member_type = ? AND deleted_at IS NULL",
			tenantID, groupID, MemberUser).
			Find(&current).Error
		if err != nil {
			return err
		}

		currentSet := make(map[string]bool, len(current))
		for _, m := range current {
			currentSet[m.MemberID] = true
		}
		targetSet := make(map[string]bool, len(memberIDs))
		for _, id := range memberIDs {
			targetSet[id] = true
		}

		// 计算差异。
		var toAdd, toRemove []string
		for _, id := range memberIDs {
			if !currentSet[id] {
				toAdd = append(toAdd, id)
			}
		}
		for _, m := range current {
			if !targetSet[m.MemberID] {
				toRemove = append(toRemove, m.MemberID)
			}
		}

		report.Added = len(toAdd)
		report.Removed = len(toRemove)

		// 阈值保护：超阈值整批中止（EX-15）。
		if len(toRemove) > 0 && len(current) > 0 {
			ratio := float64(len(toRemove)) / float64(len(current))
			exceeded := false
			var reason string

			if opts.MaxRemovalRatio > 0 && ratio > opts.MaxRemovalRatio {
				exceeded = true
				reason = fmt.Sprintf("移除比例 %.1f%% 超过上限 %.1f%%",
					ratio*100, opts.MaxRemovalRatio*100)
			}
			if opts.MaxRemovalCount > 0 && len(toRemove) > opts.MaxRemovalCount {
				exceeded = true
				reason = fmt.Sprintf("移除数量 %d 超过上限 %d",
					len(toRemove), opts.MaxRemovalCount)
			}

			if exceeded {
				report.Aborted = true
				report.AbortReason = reason
				// 关键：返回错误触发事务回滚，**不执行任何移除**。
				return fmt.Errorf("%w: %s", ErrSyncAborted, reason)
			}
		}

		if opts.DryRun {
			return nil
		}

		now := time.Now().UTC()

		// 执行移除。
		if len(toRemove) > 0 {
			err = tx.Model(&Member{}).
				Where("tenant_id = ? AND group_id = ? AND member_type = ? AND member_id IN ?",
					tenantID, groupID, MemberUser, toRemove).
				Updates(map[string]any{"deleted_at": now, "updated_at": now}).Error
			if err != nil {
				return err
			}
		}

		// 执行新增（幂等恢复）。
		for _, id := range toAdd {
			member := Member{
				TenantID: tenantID, GroupID: groupID,
				MemberType: MemberUser, MemberID: id,
				CreatedAt: now, UpdatedAt: now,
			}
			err = tx.Where("tenant_id = ? AND group_id = ? AND member_type = ? AND member_id = ?",
				tenantID, groupID, MemberUser, id).
				Assign(map[string]any{"deleted_at": nil, "updated_at": now}).
				FirstOrCreate(&member).Error
			if err != nil {
				return err
			}
		}

		return nil
	})
}

// SoftDelete 软删除组。
//
// 关键（BR-04）：引用该组的 ACL 条目**保留不清理**（审计连续性）。
// 组解析失败即视为无权限（fail-closed）。
func (s *pgService) SoftDelete(ctx context.Context, tenantID int64, groupID string) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		now := time.Now().UTC()

		// 软删除组。
		result := tx.Model(&Group{}).
			Where("tenant_id = ? AND id = ? AND deleted_at IS NULL", tenantID, groupID).
			Updates(map[string]any{"deleted_at": now, "updated_at": now})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return ErrNotFound
		}

		// 软删除成员关系。
		err := tx.Model(&Member{}).
			Where("tenant_id = ? AND group_id = ? AND deleted_at IS NULL", tenantID, groupID).
			Updates(map[string]any{"deleted_at": now, "updated_at": now}).Error
		if err != nil {
			return err
		}

		// 清理闭包行（组不再存在，传递关系失效）。
		return tx.Where("tenant_id = ? AND (ancestor_id = ? OR descendant_id = ?)",
			tenantID, groupID, groupID).
			Delete(&closure{}).Error
	})
}

// OrphanEntries 返回引用已删除组的 ACL 条目数（巡检用，M-04）。
//
// BR-04：条目保留不清理，但需巡检告警。
func (s *pgService) OrphanEntries(ctx context.Context, tenantID int64) (int, error) {
	var count int64
	err := s.db.WithContext(ctx).Raw(`
		SELECT COUNT(*)
		FROM ent_acl_entries e
		WHERE e.tenant_id = ?
		  AND e.subject_type = 'group'
		  AND e.deleted_at IS NULL
		  AND NOT EXISTS (
		      SELECT 1 FROM ent_groups g
		      WHERE g.tenant_id = e.tenant_id
		        AND g.id = e.subject_id
		        AND g.deleted_at IS NULL
		  )
	`, tenantID).Scan(&count).Error
	return int(count), err
}
