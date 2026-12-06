//go:build enterprise

// Package acl 实现企业级文档/目录级访问控制策略。
//
// 设计要点（见 docs/最小侵入架构设计.md）：
//   - 本包是上游 internal/application/access 的第四个策略提供者，
//     遵守其既定约定：不依赖 Gin、授权快照不可变、操作级授权、fail-closed。
//   - 授权决策基于数据库内正向授权（WITH allowed AS ... + JOIN），
//     不使用"排除集"（排除集为空无法区分"全授权"与"无授权"）。
package acl

import (
	"context"
	"errors"
	"time"
)

// Action 表示主体对资源可执行的操作。
// 高阶动作不自动蕴含低阶动作的授权变更。
type Action string

const (
	// ActionView 在线预览（渲染态，不可保存原件）。
	ActionView Action = "view"
	// ActionDownload 下载原始文件。默认关闭，须显式授权。
	ActionDownload Action = "download"
	// ActionPrint 打印 / 导出 PDF。默认关闭，须显式授权。
	ActionPrint Action = "print"
	// ActionEdit 编辑元数据、标签、重解析、移动。
	ActionEdit Action = "edit"
	// ActionManage 管理该资源的 ACL、删除。
	ActionManage Action = "manage"
	// ActionShare 生成外发链接。默认仅 Admin+。
	ActionShare Action = "share"
	// ActionRetrieve 在 RAG 检索中召回该文档内容。
	// 与 ActionView 分离：问答传播路径独立授权（见 RK-23）。
	ActionRetrieve Action = "retrieve"
)

// Valid 报告动作是否属于公开接口允许的白名单。
func (a Action) Valid() bool {
	switch a {
	case ActionView, ActionDownload, ActionPrint, ActionEdit,
		ActionManage, ActionShare, ActionRetrieve:
		return true
	}
	return false
}

// DefaultAllowed 报告该动作在无显式授权条目时的默认行为。
//
// download / print / share 默认关闭是本次改造的关键安全默认值；
// view / edit / retrieve 沿用 KB 级权限（保证存量数据零行为变更）。
func (a Action) DefaultAllowed() bool {
	switch a {
	case ActionView, ActionEdit, ActionRetrieve:
		return true
	}
	return false
}

// RequiresPrerequisite 报告该动作依赖的前置动作。
// 授予 download 但主体无 view 时返回 ACL_PREREQUISITE_NOT_MET。
func (a Action) RequiresPrerequisite() (Action, bool) {
	switch a {
	case ActionDownload, ActionPrint, ActionShare, ActionEdit, ActionManage:
		return ActionView, true
	}
	return "", false
}

// SubjectType 表示 ACL 的授权对象类型。
type SubjectType string

const (
	// SubjectUser 单个用户。
	SubjectUser SubjectType = "user"
	// SubjectGroup 用户组（支持一层嵌套）。
	SubjectGroup SubjectType = "group"
	// SubjectDepartment 部门（由 IdP 同步）。
	SubjectDepartment SubjectType = "department"
	// SubjectTenantAll 租户全员。
	SubjectTenantAll SubjectType = "tenant_all"
)

// Valid 报告主体类型是否合法。
func (s SubjectType) Valid() bool {
	switch s {
	case SubjectUser, SubjectGroup, SubjectDepartment, SubjectTenantAll:
		return true
	}
	return false
}

// ResourceType 表示 ACL 的作用对象类型。
type ResourceType string

const (
	// ResourceKB 知识库。
	ResourceKB ResourceType = "kb"
	// ResourceFolder 文件夹。
	ResourceFolder ResourceType = "folder"
	// ResourceKnowledge 文档。
	ResourceKnowledge ResourceType = "knowledge"
)

// Valid 报告资源类型是否合法。
func (r ResourceType) Valid() bool {
	switch r {
	case ResourceKB, ResourceFolder, ResourceKnowledge:
		return true
	}
	return false
}

// Effect 表示授权效果。显式 Deny 优先于 Allow。
type Effect string

const (
	// EffectAllow 允许。
	EffectAllow Effect = "allow"
	// EffectDeny 拒绝。一票否决。
	EffectDeny Effect = "deny"
)

// ActorIdentity 表示执行主体。
// 与上游 types.Caller 的区别：本结构是 ACL 决策的输入，
// 由 ScopeInjector 从上游 Caller 派生。
type ActorIdentity struct {
	// TenantID 主体所属租户。
	TenantID int64
	// UserID 用户 ID。
	UserID string
	// GroupIDs 展开后的用户组 ID 列表（含嵌套展开结果）。
	GroupIDs []string
	// DepartmentIDs 展开后的部门 ID 列表。
	DepartmentIDs []string
	// IsSystemAdmin 是否系统管理员。
	// 注意：系统管理员不自动获得文档内容访问权（PR-05）。
	IsSystemAdmin bool
}

// CallerIdentity 表示真实调用人。
// 共享场景下（Agent 委托、IM 渠道）Actor 与 RealCaller 可能不同。
type CallerIdentity struct {
	// TenantID 调用方租户。
	TenantID int64
	// UserID 调用方用户。
	UserID string
	// Channel 调用渠道：web / api / mcp / agent / im / embed / cli。
	Channel string
	// APIKeyID 若经 API Key 调用，记录其 ID 用于审计。
	APIKeyID string
}

// PolicyState 表示策略层的可用状态。
type PolicyState int

const (
	// PolicyStateUnknown 未初始化。
	PolicyStateUnknown PolicyState = iota
	// PolicyStateEnforcing 强制模式：决策生效。
	PolicyStateEnforcing
	// PolicyStateObserving 观察模式：仅记录不拦截（灰度期使用）。
	// 上线 2 周后须移除或默认切到 Enforcing（见 RK-16）。
	PolicyStateObserving
)

// ACLScope 是服务内部结构，不可由客户端构造。
// 一次请求内不可变（遵守上游"授权快照不可变"约定）。
type ACLScope struct {
	// Actor 执行主体。
	Actor ActorIdentity
	// RealCaller 真实调用人。
	RealCaller CallerIdentity
	// TargetTenantID 目标租户（跨租户共享场景下与 Actor.TenantID 不同）。
	TargetTenantID int64
	// TargetKBIDs 请求的知识库范围。请求提供的范围只能缩小，不能扩大。
	TargetKBIDs []string
	// ResourceRelation 数据库内授权关系表达式的标识。
	// 由 CompileAuthorizedScope 解析，用于检索 SQL 的 JOIN/EXISTS。
	ResourceRelation string
	// VersionFence 授权版本围栏。撤权时递增，用于缓存失效与令牌校验。
	VersionFence uint64
	// PolicyState 策略状态。
	PolicyState PolicyState
	// VisibleRatio 该主体在目标 KB 内的可见文档比例（0~1）。
	// 仅用于后置过滤兜底路径的 TopK 补偿系数计算；
	// 正向下推路径不依赖它（改用 VisibleCount / TotalCount 精确判定）。
	VisibleRatio float64
	// Mode 决定检索行为。零值 ScopeModeInvalid 即拒绝（fail-closed 哨兵）。
	//
	// 由 seam 层在解析可见性后写入；未写入时引擎按 ScopeModeInvalid 处理。
	Mode ScopeMode
	// VisibleIDs 仅在 Mode == ScopeModePushdown 时非空，且已按稳定顺序排序。
	VisibleIDs []string
	// VisibleCount / TotalCount 是聚合计数，三态判定的唯一依据。
	VisibleCount int
	TotalCount   int
	// CompiledAt scope 编译时刻，用于调试与审计。
	CompiledAt time.Time
}

// IsEnforcing 报告是否处于强制模式。
func (s *ACLScope) IsEnforcing() bool {
	return s != nil && s.PolicyState == PolicyStateEnforcing
}

// 错误定义。全部遵循 fail-closed：任何异常均拒绝，不降级放行。
var (
	// ErrMissingScope 调用未携带 ACLScope 且不在内部路径白名单内。
	ErrMissingScope = errors.New("acl: missing scope on non-internal path")
	// ErrScopeInvalid scope 结构非法。
	ErrScopeInvalid = errors.New("acl: invalid scope")
	// ErrPolicyUnavailable 策略层不可用（如 DB 连接耗尽）。
	// 调用方必须拒绝请求，不得降级放行（FM-01）。
	ErrPolicyUnavailable = errors.New("acl: policy unavailable")
	// ErrVersionConflict 乐观锁版本冲突。
	ErrVersionConflict = errors.New("acl: version conflict")
	// ErrPrerequisiteNotMet 授予的动作缺少前置动作授权。
	ErrPrerequisiteNotMet = errors.New("acl: prerequisite action not granted")
	// ErrEntryLimitExceeded 授权条目数超过软上限。
	ErrEntryLimitExceeded = errors.New("acl: entry limit exceeded")
	// ErrSubjectNotFound 授权对象不存在。
	ErrSubjectNotFound = errors.New("acl: subject not found")
	// ErrScopeUnresolved scope 未解析或 Mode 为零值（fail-closed 哨兵）。
	ErrScopeUnresolved = errors.New("acl: scope unresolved")
	// ErrMissingCaller 调用链上没有可识别的调用主体。
	ErrMissingCaller = errors.New("acl: missing caller identity")
	// ErrVisibilityUnavailable 可见性解析能力不可用或解析失败。
	// 调用方必须拒绝检索，不得降级为"不过滤"（VP-1-C：空切片 = 全库泄露）。
	ErrVisibilityUnavailable = errors.New("acl: visibility unavailable")
)

// Decision 表示单次授权判定的结果，含可解释的决策链路。
type Decision struct {
	// Allowed 是否允许。
	Allowed bool
	// Source 判定来源：explicit / inherit / default / role_cap / deny。
	Source string
	// From 授权来源资源标识（如 "folder:f-2"）。
	From string
	// Effect 生效的授权效果。
	Effect Effect
	// Reason 判定理由（用于用户可解释性，见 RK-10）。
	Reason string
	// PolicyVersion 判定时的策略版本。
	PolicyVersion uint64
}

// TraceStep 表示决策链路中的一步。
type TraceStep struct {
	// Step 步骤序号。
	Step int
	// Layer 判定层：L1（角色上限）/ L2（ACL）/ L3（ABAC）/ min（取最小值）。
	Layer string
	// Result 该步结果。
	Result string
	// Detail 该步详情。
	Detail string
}

// Authorizer 是 ACL 授权决策接口。
// 实现必须不依赖 Gin（遵守上游 access 包约定）。
type Authorizer interface {
	// Authorize 判定主体对资源的单次动作授权。
	// 资源不存在时返回 NotFound（隐匿资源，避免通过 403 推断存在性）。
	Authorize(ctx context.Context, actor ActorIdentity, res Resource, action Action) (*Decision, error)

	// CompileScope 编译检索/批量操作所需的授权范围。
	// 这是检索前授权的核心：保证无权候选不进入重排、提示词和引用。
	CompileScope(ctx context.Context, actor ActorIdentity, req ScopeRequest) (*ACLScope, error)

	// Revalidate 输出前复核：处理并发撤权、版本切换和中间产物。
	// 检索前授权 + 输出前复核共同构成双阶段校验（见 ADR-006）。
	Revalidate(ctx context.Context, scope *ACLScope, deps []Dependency) error

	// Trace 返回决策链路，用于权限诊断（API-08）。
	Trace(ctx context.Context, actor ActorIdentity, res Resource, action Action) ([]TraceStep, *Decision, error)
}

// Resource 标识一个 ACL 作用对象。
type Resource struct {
	// Type 资源类型。
	Type ResourceType
	// ID 资源 ID。
	ID string
	// TenantID 资源所属租户。
	TenantID int64
	// KBID 资源所属知识库（folder / knowledge 必填）。
	KBID string
}

// ScopeRequest 表示 scope 编译请求。
// 请求提供的范围只能缩小，不能扩大（防止越权扩张）。
type ScopeRequest struct {
	// KBIDs 请求的知识库范围。
	KBIDs []string
	// KnowledgeIDs 限定的文档范围（可选）。
	KnowledgeIDs []string
	// FolderIDs 限定的文件夹范围（可选）。
	FolderIDs []string
	// TagIDs 限定的标签范围（可选）。
	TagIDs []string
	// Action 本次操作动作。
	Action Action
	// Channel 调用渠道。
	Channel string
}

// Dependency 表示派生产物对来源资源的依赖。
// 跨文档合成内容的每个依赖都要满足当前访问动作（见 7.2.6）。
type Dependency struct {
	// DerivedType 派生产物类型：chunk / entity / relation / wiki_page / summary / synthesis。
	DerivedType string
	// DerivedID 派生产物 ID。
	DerivedID string
	// SourceType 来源类型：document / wiki_page / chunk。
	SourceType string
	// SourceID 来源 ID。
	SourceID string
	// SourceVersion 来源版本 ID。
	SourceVersion string
	// Generation 加工代次。
	Generation int64
}

// Entry 表示一条 ACL 授权条目。
type Entry struct {
	// SubjectType 主体类型。
	SubjectType SubjectType
	// SubjectID 主体 ID。tenant_all 时为空。
	SubjectID string
	// ResourceType 资源类型。
	ResourceType ResourceType
	// ResourceID 资源 ID。
	ResourceID string
	// Action 动作。
	Action Action
	// Effect 授权效果。
	Effect Effect
}

// MaxEntriesPerResource 是单资源 ACL 条目的软上限。
// 超限时返回 ErrEntryLimitExceeded，引导改用用户组（PR-06 / RK-11）。
const MaxEntriesPerResource = 200

// MaxFolderDepth 是文件夹层级硬上限。
const MaxFolderDepth = 20

// nowUTC 返回当前 UTC 时间（独立函数便于测试替换）。
func nowUTC() time.Time { return time.Now().UTC() }
