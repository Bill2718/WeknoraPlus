//go:build enterprise

// Package store 是企业侧表（ent_*）的仓储层，也是 ACL 数据的**唯一写入口**。
//
// 设计要点：
//   - 任何绕过本包直接写 ent_acl_entries / ent_knowledge_meta 的代码都视为缺陷。
//     原因：acl_version 递增、派生物化重算与授权语义都耦合在写路径里，
//     旁路写入会让版本围栏静默失效（撤权不生效 = 越权）。
//   - 读路径（CountVisible / VisibleKnowledgeIDs）必须读主库，不接受只读副本：
//     撤权无窗口依赖「写后立即可读」。
//   - 读路径只用 LEFT JOIN 聚合，禁止相关子查询
//     （VP-3 实测：相关子查询 270ms / LEFT JOIN 聚合 11ms，差 24 倍）。
//   - 错误一律 fail-closed：任何异常都不得返回「全部可见」。
//
// 授权语义（与 acl.pgAuthorizer.authorizeCore 保持一致）：
//
//	visible = NOT has_deny AND (has_allow OR action.DefaultAllowed())
//
// 其中 has_deny / has_allow 是**该主体**在**文档有效授权集合**上的命中情况。
// 文档有效授权集合 = 文档自身显式条目 + 沿文件夹链继承下来的物化条目。
// 继承规则（评审 BR-01）：inherit_acl = false 只中断 allow 的向上继承，
// **不中断 deny**。
package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/Tencent/WeKnora/packages/enterprise/acl"
)

// 错误定义。全部遵循 fail-closed。
var (
	// ErrVisibleSetTooLarge 可见集合超过调用方给定的 limit。
	//
	// 必须报错，不得截断：截断会让调用方误以为「只有这些可见」，
	// 静默漏掉本应可见的文档（漏权），而漏权在检索路径上等价于
	// 「答案不完整」——用户无法察觉，比越权更隐蔽。
	ErrVisibleSetTooLarge = errors.New("store: visible set exceeds limit")

	// ErrInvalidEntry 授权条目字段非法。
	ErrInvalidEntry = errors.New("store: invalid acl entry")

	// ErrResourceNotFound 目标资源不存在。
	ErrResourceNotFound = errors.New("store: resource not found")

	// ErrInvalidRequest 请求参数非法（如 KBIDs 为空）。
	ErrInvalidRequest = errors.New("store: invalid request")
)

// EntKnowledgeMeta 是文档的企业侧表，与上游 knowledges 1:1。
// 不改上游 knowledges 任何列（架构决策 D-06）。
type EntKnowledgeMeta struct {
	KnowledgeID string `gorm:"column:knowledge_id;primaryKey;type:varchar(36)"`
	TenantID    int64  `gorm:"column:tenant_id;not null"`
	KBID        string `gorm:"column:kb_id;not null;type:varchar(36)"`

	// CreatorID 满足 FR-01。存量回填取所属 KB 的 creator_id；
	// 无法确定的置 '' 并置 ClaimPending，由管理员认领（OP-01）。
	CreatorID    string `gorm:"column:creator_id;type:varchar(36)"`
	ClaimPending bool   `gorm:"column:claim_pending;not null"`

	// ACLVersion 满足 FR-12。由应用层显式递增，不用数据库触发器
	// （触发器在 DELETE 时 NEW 为 NULL 会 panic，批量操作写放大）。
	ACLVersion uint64 `gorm:"column:acl_version;not null"`

	// InheritACL：false 时子资源须重新显式授权（PR-04）。
	InheritACL bool `gorm:"column:inherit_acl;not null"`

	// FolderID 指向 ent_folders.id，'' = 知识库根。
	FolderID string `gorm:"column:folder_id;type:varchar(36)"`

	// PublishedRevisionID / Generation：三期发布版本围栏。
	PublishedRevisionID string `gorm:"column:published_revision_id;type:varchar(36)"`
	Generation          uint64 `gorm:"column:generation;not null"`

	CreatedAt time.Time  `gorm:"column:created_at"`
	UpdatedAt time.Time  `gorm:"column:updated_at"`
	DeletedAt *time.Time `gorm:"column:deleted_at"`
}

// TableName 指定表名。
func (EntKnowledgeMeta) TableName() string { return "ent_knowledge_meta" }

// EntACLEntry 是 ACL 授权条目。
//
// 关键不变量：
//   - resource_type = 'knowledge' 且 inherited = TRUE 的行是**派生物**，
//     由 Recompute 生成，随时可被整体删除重建。
//   - 其余行是**授权源**（kb / folder / knowledge 显式条目），只能由
//     Grant / Revoke 修改，Recompute 绝不触碰。
type EntACLEntry struct {
	ID           uint64 `gorm:"column:id;primaryKey;autoIncrement"`
	TenantID     int64  `gorm:"column:tenant_id;not null"`
	KBID         string `gorm:"column:kb_id;not null;type:varchar(36)"`
	ResourceType string `gorm:"column:resource_type;not null;type:varchar(16)"`
	ResourceID   string `gorm:"column:resource_id;not null;type:varchar(36)"`
	SubjectType  string `gorm:"column:subject_type;not null;type:varchar(16)"`
	SubjectID    string `gorm:"column:subject_id;not null;type:varchar(64)"`
	// SubjectKey 是生成列（subject_type || ':' || subject_id），只读。
	SubjectKey string `gorm:"column:subject_key;->;type:varchar(96)"`
	Action     string `gorm:"column:action;not null;type:varchar(16)"`
	// Effect 取 "allow" / "deny"。deny 优先于 allow（PR-02）。
	Effect    string `gorm:"column:effect;not null;type:varchar(8)"`
	Inherited bool   `gorm:"column:inherited;not null"`
	CreatedBy string `gorm:"column:created_by;type:varchar(36)"`

	CreatedAt time.Time  `gorm:"column:created_at"`
	UpdatedAt time.Time  `gorm:"column:updated_at"`
	ExpiresAt *time.Time `gorm:"column:expires_at"`
	DeletedAt *time.Time `gorm:"column:deleted_at"`
}

// TableName 指定表名。
func (EntACLEntry) TableName() string { return "ent_acl_entries" }

// ACLStore 是 ACL 数据的唯一写入口，兼可见性解析器。
//
// 同时实现 acl.VisibilityResolver（读路径），编译期断言见 store.go 末尾。
type ACLStore interface {
	// —— 可见性解析（只读，必须读主库） ——
	// CountVisible 返回 (可见文档数, 目标范围文档总数)。
	// 口径是「文档数」，与 acl.VisibilityRequest.KnowledgeIDs 的语义层级一致。
	// 必须走 LEFT JOIN 聚合，不得使用相关子查询。
	CountVisible(
		ctx context.Context, actor acl.ActorIdentity, req acl.VisibilityRequest,
	) (visible, total int, err error)

	// VisibleKnowledgeIDs 物化可见文档 ID，按 knowledge_id 升序（稳定可复现）。
	//
	// limit 是硬上限：超出必须返回 ErrVisibleSetTooLarge，**不得截断**。
	VisibleKnowledgeIDs(
		ctx context.Context, actor acl.ActorIdentity, req acl.VisibilityRequest, limit int,
	) ([]string, error)

	// LookupEntries 返回资源上的全部有效 ACL 条目，供 Authorize 与诊断使用。
	LookupEntries(ctx context.Context, ref acl.Resource) ([]EntACLEntry, error)

	// —— 变更（唯一写入口，事务内递增 acl_version 并重算物化条目） ——
	// Grant 授予（或幂等恢复）一条授权条目，返回变更后的 acl_version 围栏。
	Grant(ctx context.Context, entry EntACLEntry) (uint64, error)
	// Revoke 软删除一条授权条目。
	Revoke(ctx context.Context, tenantID int64, entryID uint64) error
	// SetInheritACL 切换资源的继承开关，返回受影响并重算的文档数。
	SetInheritACL(ctx context.Context, ref acl.Resource, inherit bool) (affected int, err error)

	// —— 版本围栏 ——
	// CurrentFence 返回目标 KB 范围内 acl_version 的最大值。
	// 任一文档的授权变更都会推高围栏，调用方据此判定缓存是否失效。
	CurrentFence(ctx context.Context, tenantID int64, kbIDs []string) (uint64, error)

	// —— 主体权限列举（US-P3-02 我的权限） ——
	//
	// ListSubjectGrants 返回主体在指定 KB 范围内的有效授权。
	//
	// 安全约束（AC-64 / BR-22）：只返回**有权**资源，
	// 不以任何形式暴露无权资源的存在 —— 不返回无权资源计数或列表。
	// 调用方不得据此推断"还有 N 篇文档我无权访问"。
	//
	// 分页：cursor 为上一页最后一条的 (resource_type, resource_id)，
	// limit 硬上限 200（避免单次拉取过大）。
	ListSubjectGrants(
		ctx context.Context, tenantID int64, subjectKeys []string,
		kbIDs []string, cursor string, limit int,
	) (grants []SubjectGrant, nextCursor string, err error)

	// —— 迁移 ——
	// BackfillCreator 为存量文档补齐 ent_knowledge_meta 行（FR-01）。
	// 幂等、可分批、可中断后重跑。
	BackfillCreator(ctx context.Context, batchSize int) (processed int, err error)
}

// pgStore 是基于 PostgreSQL 的实现。
type pgStore struct {
	db *gorm.DB
}

// NewACLStore 构造仓储。db 必须是主库连接，不接受只读副本
// （撤权无窗口依赖读主库）。
func NewACLStore(db *gorm.DB) ACLStore {
	return &pgStore{db: db}
}

// 编译期断言：store 必须实现 acl.VisibilityResolver。
// 若 acl 包改了签名，这里会立刻编译失败，而不是运行时才发现不满足接口。
var _ acl.VisibilityResolver = (*pgStore)(nil)

// SubjectGrant 是主体对某个资源的有效授权（US-P3-02）。
//
// 只包含「有权」信息，不含任何「无权」暗示。
type SubjectGrant struct {
	// ResourceType 资源类型。
	ResourceType string `gorm:"column:resource_type"`
	// ResourceID 资源 ID。
	ResourceID string `gorm:"column:resource_id"`
	// KBID 所属知识库。
	KBID string `gorm:"column:kb_id"`
	// Action 动作。
	Action string `gorm:"column:action"`
	// Effect 效果（此处只返回 allow；deny 由授权判定处理）。
	Effect string `gorm:"column:effect"`
	// Source 授权来源：explicit / inherit / default。
	Source string `gorm:"column:source"`
	// InheritedFrom 继承来源（仅 Source = inherit 时有值）。
	InheritedFrom string `gorm:"column:"`
}

// MaxMyPermissionsLimit 是「我的权限」单页硬上限。
const MaxMyPermissionsLimit = 200

// DefaultMyPermissionsLimit 是默认页大小。
const DefaultMyPermissionsLimit = 50

// ListSubjectGrants 实现「我的权限」查询。
//
// 安全关键（AC-64 / BR-22）：
//   - 只返回存在 allow 条目的资源
//   - 不返回无权资源计数
//   - 不返回「总共有多少资源」这类可推断无权资源存在的信息
//   - 游标分页，不使用 offset（避免大偏移性能退化与总量泄露）
func (s *pgStore) ListSubjectGrants(
	ctx context.Context, tenantID int64, subjectKeys []string,
	kbIDs []string, cursor string, limit int,
) ([]SubjectGrant, string, error) {
	if len(subjectKeys) == 0 {
		// 无主体：返回空（不报错，避免暴露"该主体不存在"）
		return nil, "", nil
	}
	if limit <= 0 {
		limit = DefaultMyPermissionsLimit
	}
	if limit > MaxMyPermissionsLimit {
		limit = MaxMyPermissionsLimit
	}

	q := s.db.WithContext(ctx).Table("ent_acl_entries").
		Select("resource_type, resource_id, kb_id, action, effect").
		Where("tenant_id = ? AND deleted_at IS NULL", tenantID).
		Where("effect = 'allow'").
		Where("subject_key = ANY(?)", subjectKeys)

	if len(kbIDs) > 0 {
		q = q.Where("kb_id = ANY(?)", kbIDs)
	}

	// 游标分页：cursor 形如 "knowledge:doc-123"。
	if cursor != "" {
		parts := strings.SplitN(cursor, ":", 2)
		if len(parts) == 2 {
			q = q.Where(
				"(resource_type, resource_id) > (?, ?)", parts[0], parts[1],
			)
		}
	}

	// 多取 1 条用于判断是否有下一页（不返回总数）。
	var rows []SubjectGrant
	err := q.Order("resource_type ASC, resource_id ASC").
		Limit(limit + 1).
		Scan(&rows).Error
	if err != nil {
		return nil, "", err
	}

	var nextCursor string
	if len(rows) > limit {
		rows = rows[:limit]
		last := rows[len(rows)-1]
		nextCursor = last.ResourceType + ":" + last.ResourceID
	}

	// 标注来源（显式条目为 explicit；继承条目由应用层标记）。
	for i := range rows {
		rows[i].Source = "explicit"
	}

	return rows, nextCursor, nil
}
