//go:build enterprise

package acl

import (
	"context"
	"errors"
)

// ErrVisibleSetTooLarge 可见集合超过调用方给定的 limit。
//
// 这是**控制流信号**而非故障：seam 层收到它必须退到 ScopeModePostFilter
// 兜底路径，而不是 fail-closed 拒绝检索。
//
// 为什么不能用"截断"表达：截断后的 ID 列表会让部分可见被误判为全授权，
// 直接造成越权。实现方必须返回本错误，不得静默截断。
//
// 契约归属：sentinel 定义在 acl（两侧共同依赖的契约包），
// store 层的同名错误必须 wrap 本错误，seam 层才能跨包识别。
var ErrVisibleSetTooLarge = errors.New("acl: visible set exceeds limit")

// VisibilityRequest 描述一次可见性解析的目标范围。
//
// 范围只能缩小，不能扩大：KBIDs 来自请求的知识库范围，
// KnowledgeIDs 是客户端显式收窄集（可选）。
type VisibilityRequest struct {
	// KBIDs 目标知识库范围。
	KBIDs []string
	// KnowledgeIDs 客户端收窄集（可选）。为空表示未收窄。
	KnowledgeIDs []string
	// Action 本次操作动作。检索路径固定为 ActionRetrieve。
	Action Action
}

// Visibility 是聚合计数与可见集。
//
// 两阶段编译的第一阶段产物：先用 (VisibleCount, TotalCount) 判定三态，
// 仅在 ScopeModePushdown 时才拉取 VisibleIDs（避免无谓的 ID 列表传输）。
type Visibility struct {
	// VisibleCount 主体在目标范围内可见的文档数。
	VisibleCount int
	// TotalCount 目标范围内的文档总数。
	TotalCount int
	// VisibleIDs 可见文档 ID 列表。仅在调用方显式请求时填充，
	// 且已按稳定顺序排序（保证下推结果可复现）。
	VisibleIDs []string
	// TooLarge 标记可见集超出 ID 列表上限（实现方返回了
	// ErrVisibleSetTooLarge）。此时 VisibleIDs 为空，调用方必须走
	// ScopeModePostFilter，不得按计数判定为 Pushdown——否则会把
	// "没拿到 ID 列表"误当成"交集为空"，静默丢召回。
	TooLarge bool
}

// VisibilityResolver 是聚合计数与可见集解析能力。
//
// 为什么独立于 Authorizer 接口：Authorizer 的 CompileScope 只需产出
// 比例（用于兜底路径的 TopK 补偿），而正向下推需要精确计数与 ID 列表。
// 把它拆成可选扩展接口，可以让尚未提供实现的环境平滑退到后置过滤，
// 而不是让整个授权链路无法装配。
//
// 实现方约束（数据工程师负责 store 层）：
//   - CountVisible 必须走 LEFT JOIN 而非相关子查询（VP-3：270ms → 11ms）
//   - 计数必须与 VisibleKnowledgeIDs 的判定口径一致，否则三态判定会漂移
//   - 任何错误都不得返回"全部可见"，调用方一律 fail-closed
type VisibilityResolver interface {
	// CountVisible 返回 (可见文档数, 目标范围文档总数)。
	//
	// 注意：口径是"文档数"而非"chunk 数"，与 params.KnowledgeIDs 的
	// 语义层级一致。
	CountVisible(ctx context.Context, actor ActorIdentity, req VisibilityRequest) (visible, total int, err error)

	// VisibleKnowledgeIDs 返回可见文档 ID 列表，按稳定顺序排序。
	//
	// limit 是硬上限：调用方在 visibleCount <= MaxPushdownIDs 时才会
	// 调用，因此 limit 通常等于 MaxPushdownIDs。实现方不得返回超过
	// limit 个 ID，也不得在超出时静默截断（应返回错误，由调用方
	// 退到后置过滤）。
	VisibleKnowledgeIDs(
		ctx context.Context, actor ActorIdentity, req VisibilityRequest, limit int,
	) ([]string, error)
}
