//go:build enterprise

package acl

// ScopeMode 决定 AuthorizingEngine 如何把授权施加到检索上。
//
// 零值 ScopeModeInvalid 表示"尚未解析"：scope 编译只产出判定所需的输入，
// Mode 由 seam 层在解析可见性后写入。引擎遇到零值会现地解析，
// 解析失败一律 fail-closed（绝不退化为"不过滤"）。
//
// 任何超出 {All, None, Pushdown, PostFilter} 的取值都是 fail-closed 哨兵：
// dispatch 的 default 分支直接返回 ErrScopeUnresolved，不调用驱动。
type ScopeMode uint8

const (
	// ScopeModeInvalid 零值：尚未解析，由引擎现地解析可见性。
	ScopeModeInvalid ScopeMode = iota
	// ScopeModeAll 全授权：不加任何过滤，行为与改造前逐字节一致（FR-19 / AC-15）。
	ScopeModeAll
	// ScopeModeNone 无可见文档：不调用驱动，直接返回空（FR-10 / AC-03）。
	ScopeModeNone
	// ScopeModePushdown 正向下推：params.KnowledgeIDs = 可见集（D-01 主路径）。
	ScopeModePushdown
	// ScopeModePostFilter 兜底：扩大 TopK 后过滤（仅可见集 > MaxPushdownIDs）。
	ScopeModePostFilter
)

// String 返回模式的可读名称，用于审计与诊断。
func (m ScopeMode) String() string {
	switch m {
	case ScopeModeAll:
		return "all"
	case ScopeModeNone:
		return "none"
	case ScopeModePushdown:
		return "pushdown"
	case ScopeModePostFilter:
		return "post_filter"
	default:
		return "invalid"
	}
}

// MaxPushdownIDs 是正向下推 knowledge_id 列表的硬上限。
//
// 依据：Postgres IN 列表在 2000 参数内规划器稳定；ES terms 上限 65536；
// Milvus / Qdrant 均可承受。超过则退到 ScopeModePostFilter。
const MaxPushdownIDs = 2000

// MaxPostFilterTopK 是后置过滤路径的 TopK 硬上限默认值。
//
// 200 来自上游 postgres/repository.go:444-458 的 HNSW 效率边界注释：
// "a very large LIMIT forces HNSW to walk a near-exhaustive portion of the
// graph, often making it slower than a sequential scan"。
const MaxPostFilterTopK = 200

// ModeConfig 控制模式选择阈值。
type ModeConfig struct {
	// MaxPushdownIDs 为 0 时使用包级默认值 MaxPushdownIDs。
	MaxPushdownIDs int
	// MaxPostFilterTopK 为 0 时使用包级默认值 MaxPostFilterTopK。
	MaxPostFilterTopK int
}

// DefaultModeConfig 是生产默认值。
func DefaultModeConfig() ModeConfig {
	return ModeConfig{
		MaxPushdownIDs:    MaxPushdownIDs,
		MaxPostFilterTopK: MaxPostFilterTopK,
	}
}

// maxPushdown 返回生效的正向下推上限。
func (c ModeConfig) maxPushdown() int {
	if c.MaxPushdownIDs <= 0 {
		return MaxPushdownIDs
	}
	return c.MaxPushdownIDs
}

// maxPostFilterTopK 返回生效的后置过滤 TopK 上限。
func (c ModeConfig) maxPostFilterTopK() int {
	if c.MaxPostFilterTopK <= 0 {
		return MaxPostFilterTopK
	}
	return c.MaxPostFilterTopK
}

// DecideMode 依据聚合计数选择检索模式。
//
// 三态语义由计数直接判定，不依赖"排除集是否为空"这类推断，
// 因此不存在 v3.0 排除法把"全授权"误判为"无授权"的歧义。
//
// 关键分支说明：
//   - totalCount <= 0（空库）走 ScopeModeAll：交给上游驱动回答，
//     保持空库行为零变更，避免企业层改变上游既有语义。
//   - visibleCount <= 0 且 totalCount > 0 走 ScopeModeNone：
//     绝不调用驱动（VP-1-C 证实空 KnowledgeIDs 切片 = 不加条件 = 全库泄露）。
func DecideMode(visibleCount, totalCount int, cfg ModeConfig) ScopeMode {
	switch {
	case totalCount <= 0:
		return ScopeModeAll
	case visibleCount <= 0:
		return ScopeModeNone
	case visibleCount >= totalCount:
		return ScopeModeAll
	case visibleCount <= cfg.maxPushdown():
		return ScopeModePushdown
	default:
		return ScopeModePostFilter
	}
}
