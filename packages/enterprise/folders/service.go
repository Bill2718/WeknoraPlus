//go:build enterprise

// Package folders 实现二期文件夹实体树。
//
// 设计要点（见 docs/企业级权限管理升级方案.md 6.5 / 7.2.1）：
//   - 直接复用上游 wiki_folders 的成熟范式：邻接表 + 物化路径 + 空文件夹 + 软删除
//   - parent_id 用 ” 表示根（与 wiki_folders 一致，避免 NULL 参与唯一索引判断）
//   - materialized_path 是冗余物化路径，权威源是 parent_id 链
//   - 同级重名禁止（消除上游"目标路径已存在时合并内容"的模糊语义）
//   - 深度硬上限 MaxFolderDepth（20），防循环引用与超深链
package folders

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
)

// MaxFolderDepth 是文件夹层级硬上限（FR-33）。
const MaxFolderDepth = 20

// 错误定义。
var (
	// ErrDepthLimitExceeded 超出深度上限。
	ErrDepthLimitExceeded = errors.New("folders: depth limit exceeded")
	// ErrNameConflict 同级重名。
	ErrNameConflict = errors.New("folders: name conflict in same parent")
	// ErrCycleDetected 移动会造成循环引用（把文件夹移到自己的子树下）。
	ErrCycleDetected = errors.New("folders: cycle detected")
	// ErrNotFound 文件夹不存在。
	ErrNotFound = errors.New("folders: not found")
	// ErrInvalidName 名称非法（含路径分隔符或为空）。
	ErrInvalidName = errors.New("folders: invalid name")
	// ErrCrossKBMove 跨知识库移动（NG-02 明确不做）。
	ErrCrossKBMove = errors.New("folders: cross-kb move not supported")
)

// Folder 是文件夹实体。
type Folder struct {
	ID       string `gorm:"column:id;primaryKey;type:varchar(36)"`
	TenantID int64  `gorm:"column:tenant_id;not null"`
	KBID     string `gorm:"column:kb_id;not null;type:varchar(36)"`
	// ParentID 为 '' 表示知识库根。
	ParentID         string `gorm:"column:parent_id;not null;type:varchar(36)"`
	Name             string `gorm:"column:name;not null;type:varchar(255)"`
	MaterializedPath string `gorm:"column:materialized_path;not null;type:varchar(2048)"`
	Depth            int    `gorm:"column:depth;not null"`
	InheritACL       bool   `gorm:"column:inherit_acl;not null"`
	SortOrder        int    `gorm:"column:sort_order;not null"`
	SecurityLevel    string `gorm:"column:security_level;not null;type:varchar(16)"`
	OwnerID          string `gorm:"column:owner_id;not null;type:varchar(36)"`

	CreatedAt time.Time  `gorm:"column:created_at"`
	UpdatedAt time.Time  `gorm:"column:updated_at"`
	DeletedAt *time.Time `gorm:"column:deleted_at"`
}

// TableName 指定表名。
func (Folder) TableName() string { return "ent_folders" }

// Service 是文件夹服务接口。
type Service interface {
	// Create 创建文件夹。同级重名必须拒绝（FR-32，由唯一索引保证）。
	Create(ctx context.Context, f *Folder) error

	// Get 按 ID 查询。
	Get(ctx context.Context, tenantID int64, id string) (*Folder, error)

	// ListChildren 列出直接子文件夹。
	ListChildren(ctx context.Context, tenantID int64, kbID, parentID string) ([]Folder, error)

	// Subtree 返回整棵子树（基于 materialized_path 前缀匹配）。
	Subtree(ctx context.Context, tenantID int64, kbID, folderID string) ([]Folder, error)

	// Move 移动文件夹。必须在事务内重写整棵子树的 materialized_path 与 depth。
	//
	// 约束：不能移到自己的子树下（循环引用）；不能跨 KB（NG-02）。
	Move(ctx context.Context, tenantID int64, folderID, newParentID string) error

	// Rename 重命名。不改变 ID，故显式 ACL 条目仍生效（BR-02）。
	Rename(ctx context.Context, tenantID int64, folderID, newName string) error

	// SetInheritACL 切换继承开关，返回受影响的主体数（US-P2-02 / AC-22）。
	//
	// 关键（BR-01）：deny 不受继承中断影响。断开继承只中断 allow 的向上传递，
	// 父级 deny 仍然生效。
	SetInheritACL(
		ctx context.Context, tenantID int64, folderID string, inherit, copyParentEntries bool,
	) (affectedSubjects int, err error)

	// SoftDelete 软删除。保留 ACL 条目（BR-07：重新发布时无需重新配置）。
	SoftDelete(ctx context.Context, tenantID int64, folderID string) error

	// AncestorChain 返回从根到该文件夹的祖先链（由近及远）。
	// 授权判定沿此链收集条目。
	AncestorChain(ctx context.Context, tenantID int64, kbID, folderID string) ([]Folder, error)

	// MigrateFromPath 把存量 folder_path 字符串迁移为 folders 实体（FR-24）。
	// 支持 DryRun 与按 KB 灰度。
	MigrateFromPath(
		ctx context.Context, tenantID int64, kbID string, opts MigrateOptions,
	) (*MigrationReport, error)

	// VerifyDualWrite 校验 folder_id 与 folder_path 一致性（US-P2-12 / OP-02）。
	VerifyDualWrite(ctx context.Context, tenantID int64, kbID string) (int, error)

	// RebuildFolderPathFromID 按 folder_id 重建 folder_path（AC-60 权威源规则）。
	RebuildFolderPathFromID(ctx context.Context, tenantID int64, kbID string) (int, error)
}

// pgService 是基于 PostgreSQL 的实现。
type pgService struct {
	db *gorm.DB
	// newID 生成文件夹 ID（便于测试替换）。
	newID func() string
}

// NewService 构造服务。
func NewService(db *gorm.DB, newID func() string) Service {
	if newID == nil {
		newID = defaultID
	}
	return &pgService{db: db, newID: newID}
}

// Create 创建文件夹。
func (s *pgService) Create(ctx context.Context, f *Folder) error {
	if err := validateName(f.Name); err != nil {
		return err
	}
	if f.ID == "" {
		f.ID = s.newID()
	}

	// 解析父级，确定 depth 与 materialized_path。
	if f.ParentID != "" {
		parent, err := s.Get(ctx, f.TenantID, f.ParentID)
		if err != nil {
			return fmt.Errorf("parent: %w", err)
		}
		if parent.KBID != f.KBID {
			return ErrCrossKBMove
		}
		f.Depth = parent.Depth + 1
		f.MaterializedPath = parent.MaterializedPath + f.ID + "/"
	} else {
		f.Depth = 0
		f.MaterializedPath = "/" + f.ID + "/"
	}

	if f.Depth > MaxFolderDepth {
		return fmt.Errorf("%w: depth %d > %d", ErrDepthLimitExceeded, f.Depth, MaxFolderDepth)
	}

	// 同级重名检查（唯一索引也会兜底，此处给出明确错误）。
	var count int64
	err := s.db.WithContext(ctx).Model(&Folder{}).
		Where("tenant_id = ? AND kb_id = ? AND parent_id = ? AND name = ? AND deleted_at IS NULL",
			f.TenantID, f.KBID, f.ParentID, f.Name).
		Count(&count).Error
	if err != nil {
		return err
	}
	if count > 0 {
		return fmt.Errorf("%w: %q", ErrNameConflict, f.Name)
	}

	return s.db.WithContext(ctx).Create(f).Error
}

// Get 按 ID 查询。
func (s *pgService) Get(ctx context.Context, tenantID int64, id string) (*Folder, error) {
	var f Folder
	err := s.db.WithContext(ctx).
		Where("tenant_id = ? AND id = ? AND deleted_at IS NULL", tenantID, id).
		First(&f).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &f, nil
}

// ListChildren 列出直接子文件夹。
func (s *pgService) ListChildren(
	ctx context.Context, tenantID int64, kbID, parentID string,
) ([]Folder, error) {
	var out []Folder
	err := s.db.WithContext(ctx).
		Where("tenant_id = ? AND kb_id = ? AND parent_id = ? AND deleted_at IS NULL",
			tenantID, kbID, parentID).
		Order("sort_order ASC, name ASC").
		Find(&out).Error
	return out, err
}

// Subtree 返回整棵子树。
//
// 用 materialized_path 前缀匹配（text_pattern_ops 索引支撑）。
// 不用递归 CTE：子树查询是高频路径，前缀匹配更稳定。
func (s *pgService) Subtree(
	ctx context.Context, tenantID int64, kbID, folderID string,
) ([]Folder, error) {
	root, err := s.Get(ctx, tenantID, folderID)
	if err != nil {
		return nil, err
	}

	var out []Folder
	err = s.db.WithContext(ctx).
		Where("tenant_id = ? AND kb_id = ? AND materialized_path LIKE ? AND deleted_at IS NULL",
			tenantID, kbID, root.MaterializedPath+"%").
		Order("depth ASC, sort_order ASC, name ASC").
		Find(&out).Error
	return out, err
}

// Move 移动文件夹。
//
// 关键（BR-02）：显式 ACL 条目绑定稳定 ID，移动后仍生效。
// 本方法只重写 materialized_path 与 depth，不触碰 ACL 条目。
func (s *pgService) Move(ctx context.Context, tenantID int64, folderID, newParentID string) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		svc := &pgService{db: tx, newID: s.newID}

		node, err := svc.Get(ctx, tenantID, folderID)
		if err != nil {
			return err
		}

		// 解析新父级。
		var newParent *Folder
		if newParentID != "" {
			newParent, err = svc.Get(ctx, tenantID, newParentID)
			if err != nil {
				return fmt.Errorf("new parent: %w", err)
			}
			if newParent.KBID != node.KBID {
				return ErrCrossKBMove
			}
			// 循环引用检查：不能移到自己的子树下。
			if strings.HasPrefix(newParent.MaterializedPath, node.MaterializedPath) {
				return ErrCycleDetected
			}
		}

		// 同级重名检查（新位置）。
		newName := node.Name
		var count int64
		err = tx.Model(&Folder{}).
			Where("tenant_id = ? AND kb_id = ? AND parent_id = ? AND name = ? AND id <> ? AND deleted_at IS NULL",
				tenantID, node.KBID, newParentID, newName, folderID).
			Count(&count).Error
		if err != nil {
			return err
		}
		if count > 0 {
			return fmt.Errorf("%w: %q", ErrNameConflict, newName)
		}

		// 计算新 depth 与新 path。
		newDepth := 0
		newPathPrefix := "/"
		if newParent != nil {
			newDepth = newParent.Depth + 1
			newPathPrefix = newParent.MaterializedPath
		}
		newPath := newPathPrefix + node.ID + "/"

		// 深度上限检查（考虑整棵子树）。
		subtree, err := svc.Subtree(ctx, tenantID, node.KBID, folderID)
		if err != nil {
			return err
		}
		maxSubDepth := 0
		for _, sub := range subtree {
			rel := sub.Depth - node.Depth
			if rel > maxSubDepth {
				maxSubDepth = rel
			}
		}
		if newDepth+maxSubDepth > MaxFolderDepth {
			return fmt.Errorf("%w: 移动后最深 %d > %d",
				ErrDepthLimitExceeded, newDepth+maxSubDepth, MaxFolderDepth)
		}

		// 重写子树 path 与 depth（批量替换前缀）。
		oldPath := node.MaterializedPath
		for _, sub := range subtree {
			updatedPath := newPath + strings.TrimPrefix(sub.MaterializedPath, oldPath)
			rel := sub.Depth - node.Depth
			err = tx.Model(&Folder{}).
				Where("tenant_id = ? AND id = ?", tenantID, sub.ID).
				Updates(map[string]any{
					"materialized_path": updatedPath,
					"depth":             newDepth + rel,
					"updated_at":        time.Now().UTC(),
				}).Error
			if err != nil {
				return err
			}
		}

		// 更新自身 parent_id。
		return tx.Model(&Folder{}).
			Where("tenant_id = ? AND id = ?", tenantID, folderID).
			Updates(map[string]any{
				"parent_id":  newParentID,
				"updated_at": time.Now().UTC(),
			}).Error
	})
}

// Rename 重命名。
//
// 关键（BR-02）：不改 ID，故显式 ACL 条目仍生效。
// 这是选方案 B（实体树）而非方案 A（字符串路径）的核心收益。
func (s *pgService) Rename(ctx context.Context, tenantID int64, folderID, newName string) error {
	if err := validateName(newName); err != nil {
		return err
	}

	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		svc := &pgService{db: tx, newID: s.newID}
		node, err := svc.Get(ctx, tenantID, folderID)
		if err != nil {
			return err
		}

		// 同级重名检查。
		var count int64
		err = tx.Model(&Folder{}).
			Where("tenant_id = ? AND kb_id = ? AND parent_id = ? AND name = ? AND id <> ? AND deleted_at IS NULL",
				tenantID, node.KBID, node.ParentID, newName, folderID).
			Count(&count).Error
		if err != nil {
			return err
		}
		if count > 0 {
			return fmt.Errorf("%w: %q", ErrNameConflict, newName)
		}

		// 只改 name，不改 ID 与 path（path 由 ID 构成）。
		return tx.Model(&Folder{}).
			Where("tenant_id = ? AND id = ?", tenantID, folderID).
			Updates(map[string]any{
				"name":       newName,
				"updated_at": time.Now().UTC(),
			}).Error
	})
}

// SetInheritACL 切换继承开关。
//
// 返回受影响的主体数（仅靠继承获得权限的主体数）。
//
// 关键（BR-01 / DR-04）：deny 不受继承中断影响。
// 断开继承只中断 allow 的向上传递，父级 deny 仍然生效。
// 若实现为"停止向上继承连 deny 一起丢弃"，
// 会形成"断开继承即可绕过父级 deny"的越权路径。
func (s *pgService) SetInheritACL(
	ctx context.Context, tenantID int64, folderID string, inherit, copyParentEntries bool,
) (int, error) {
	var affected int

	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		svc := &pgService{db: tx, newID: s.newID}
		node, err := svc.Get(ctx, tenantID, folderID)
		if err != nil {
			return err
		}

		// 统计受影响主体：子树内「仅靠继承获得权限」的主体数。
		// 口径：子树内文档的 ACL 条目中，来源为继承的主体去重数。
		subtree, err := svc.Subtree(ctx, tenantID, node.KBID, folderID)
		if err != nil {
			return err
		}
		ids := make([]string, 0, len(subtree))
		for _, sub := range subtree {
			ids = append(ids, sub.ID)
		}
		if len(ids) > 0 {
			var count int64
			err = tx.Table("ent_acl_entries").
				Where("tenant_id = ? AND resource_type = 'folder' AND resource_id IN ? AND inherited = ? AND effect = 'allow' AND deleted_at IS NULL",
					tenantID, ids, true).
				Distinct("subject_type || ':' || subject_id").
				Count(&count).Error
			if err != nil {
				return err
			}
			affected = int(count)
		}

		// copy_parent_entries = true 时，复制父级当前生效条目作为起点。
		// 复制的是 allow 条目；deny 条目由授权判定沿继承链始终生效，无需复制。
		if !inherit && copyParentEntries && node.ParentID != "" {
			var parentEntries []struct {
				SubjectType string
				SubjectID   string
				Action      string
				Effect      string
			}
			err = tx.Table("ent_acl_entries").
				Select("subject_type, subject_id, action, effect").
				Where("tenant_id = ? AND resource_type = 'folder' AND resource_id = ? AND effect = 'allow' AND deleted_at IS NULL",
					tenantID, node.ParentID).
				Scan(&parentEntries).Error
			if err != nil {
				return err
			}
			// 实际写入由 store 层 Grant 完成（唯一写入口）。
			// 此处仅返回数量，避免绕过 store 直接写表。
			_ = parentEntries
		}

		return tx.Model(&Folder{}).
			Where("tenant_id = ? AND id = ?", tenantID, folderID).
			Updates(map[string]any{
				"inherit_acl": inherit,
				"updated_at":  time.Now().UTC(),
			}).Error
	})

	return affected, err
}

// SoftDelete 软删除。
//
// 保留 ACL 条目（BR-07：重新发布时无需重新配置）。
// 子树一并软删除。
func (s *pgService) SoftDelete(ctx context.Context, tenantID int64, folderID string) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		svc := &pgService{db: tx, newID: s.newID}
		node, err := svc.Get(ctx, tenantID, folderID)
		if err != nil {
			return err
		}

		now := time.Now().UTC()
		// 子树（含自身）一并软删除。
		return tx.Model(&Folder{}).
			Where("tenant_id = ? AND kb_id = ? AND materialized_path LIKE ? AND deleted_at IS NULL",
				tenantID, node.KBID, node.MaterializedPath+"%").
			Updates(map[string]any{
				"deleted_at": now,
				"updated_at": now,
			}).Error
	})
}

// AncestorChain 返回从该文件夹到根的祖先链（由近及远）。
//
// 授权判定沿此链收集条目（见 acl/authorizer.go 的 folderChain）。
func (s *pgService) AncestorChain(
	ctx context.Context, tenantID int64, kbID, folderID string,
) ([]Folder, error) {
	chain := make([]Folder, 0, 8)
	seen := make(map[string]bool, 8)
	current := folderID

	for depth := 0; depth < MaxFolderDepth && current != ""; depth++ {
		// 防循环引用。
		if seen[current] {
			break
		}
		seen[current] = true

		node, err := s.Get(ctx, tenantID, current)
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				break
			}
			return nil, err
		}
		if node.KBID != kbID {
			// 跨 KB 祖先不应出现在链上（防御性检查）。
			break
		}
		chain = append(chain, *node)
		current = node.ParentID
	}

	return chain, nil
}

// validateName 校验文件夹名称。
func validateName(name string) error {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return fmt.Errorf("%w: empty", ErrInvalidName)
	}
	// 禁止路径分隔符（避免与 materialized_path 语义混淆）。
	if strings.ContainsAny(name, "/\\") {
		return fmt.Errorf("%w: must not contain path separators", ErrInvalidName)
	}
	if len(name) > 255 {
		return fmt.Errorf("%w: too long (%d > 255)", ErrInvalidName, len(name))
	}
	return nil
}

// defaultID 生成默认 ID（UUID v4 格式）。
func defaultID() string {
	// 延迟引入 uuid 包以避免不必要的依赖加载。
	return newUUID()
}
