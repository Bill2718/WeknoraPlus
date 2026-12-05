//go:build enterprise

// Package seam 是企业代码与上游之间的接缝层。
//
// 设计约束（见 docs/最小侵入架构设计.md）：
//   - 保持薄（< 1000 行），只做适配，不做业务逻辑
//   - 不修改上游任何文件的内部实现
//   - 通过装饰器与 context 传递能力，上游完全无感
package seam

import (
	"context"
	"fmt"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/Tencent/WeKnora/packages/enterprise/acl"
)

// scopeContextKey 是 ACLScope 在 context 中的键。
// 用未导出的结构体类型避免与其他包的键冲突。
type scopeContextKey struct{}

// internalPathContextKey 标记内部调用路径（白名单）。
type internalPathContextKey struct{}

// WithScope 将 ACLScope 注入 context。
// 由 ScopeInjector 在检索编排入口调用。
func WithScope(ctx context.Context, scope *acl.ACLScope) context.Context {
	return context.WithValue(ctx, scopeContextKey{}, scope)
}

// ScopeFromContext 从 context 取出 ACLScope。
// 返回 false 表示未注入 scope。
func ScopeFromContext(ctx context.Context) (*acl.ACLScope, bool) {
	s, ok := ctx.Value(scopeContextKey{}).(*acl.ACLScope)
	return s, ok
}

// WithInternalPath 标记当前调用为内部路径（白名单）。
//
// 内部路径指不携带用户授权上下文的系统操作：
// 索引重建、迁移工具、评估任务、定时巡检。
// 每次使用都会写审计（见 auditInternalBypass）。
func WithInternalPath(ctx context.Context, reason string) context.Context {
	return context.WithValue(ctx, internalPathContextKey{}, reason)
}

// InternalPathReason 返回内部路径的标记原因。
func InternalPathReason(ctx context.Context) (string, bool) {
	r, ok := ctx.Value(internalPathContextKey{}).(string)
	return r, ok
}

// AuthorizingEngine 包装上游 RetrieveEngineService，在 Retrieve 外层做授权过滤。
//
// 关键设计：嵌入上游接口后只需覆盖 Retrieve 一个方法，
// 其余 10 个方法（Index / BatchIndex / EstimateStorageSize / CopyIndices /
// DeleteByChunkIDList / DeleteBySourceIDList / DeleteByKnowledgeIDList /
// BatchUpdateChunkEnabledStatus / BatchUpdateChunkTagID / EngineType / Support）
// 自动继承上游实现——这是零侵入的核心。
type AuthorizingEngine struct {
	// 嵌入上游接口，继承全部方法。
	interfaces.RetrieveEngineService

	authorizer acl.Authorizer
	auditor    BypassAuditor
	maxTopK    int
}

// BypassAuditor 记录内部路径绕过与授权过滤事件。
type BypassAuditor interface {
	// AuditBypass 记录内部路径绕过。
	AuditBypass(ctx context.Context, reason string, engineType types.RetrieverEngineType)
	// AuditFiltered 记录被授权过滤掉的命中。
	// 注意：只记录策略判定结果，不记录被拦截内容的 ID 列表
	// （避免"为审计而越权访问内容本身"，见 12.1.1）。
	AuditFiltered(ctx context.Context, scope *acl.ACLScope, filteredCount int)
}

// NewAuthorizingEngine 构造装饰器。
// maxTopK 为 TopK 补偿上限，默认 200（与上游 HNSW 效率边界一致）。
func NewAuthorizingEngine(
	upstream interfaces.RetrieveEngineService,
	authorizer acl.Authorizer,
	auditor BypassAuditor,
	maxTopK int,
) *AuthorizingEngine {
	if maxTopK <= 0 {
		maxTopK = 200
	}
	return &AuthorizingEngine{
		RetrieveEngineService: upstream,
		authorizer:            authorizer,
		auditor:               auditor,
		maxTopK:               maxTopK,
	}
}

// Retrieve 执行授权检索。
//
// 流程：取 scope → fail-closed 校验 → TopK 补偿 → 委托上游检索
// → 授权过滤 → 截断回原始 TopK → 审计。
func (e *AuthorizingEngine) Retrieve(
	ctx context.Context, params types.RetrieveParams,
) ([]*types.RetrieveResult, error) {
	scope, hasScope := ScopeFromContext(ctx)

	// 无 scope 时：仅允许明确标记的内部路径，否则 fail-closed。
	if !hasScope {
		reason, isInternal := InternalPathReason(ctx)
		if !isInternal {
			return nil, acl.ErrMissingScope
		}
		if e.auditor != nil {
			e.auditor.AuditBypass(ctx, reason, e.RetrieveEngineService.EngineType())
		}
		return e.RetrieveEngineService.Retrieve(ctx, params)
	}

	// 观察模式：仅记录不拦截（灰度期）。
	if !scope.IsEnforcing() {
		results, err := e.RetrieveEngineService.Retrieve(ctx, params)
		if err != nil {
			return nil, err
		}
		if e.auditor != nil {
			e.auditor.AuditFiltered(ctx, scope, 0)
		}
		return results, nil
	}

	originalTopK := params.TopK

	// TopK 补偿：过滤会减少结果，需扩大候选池。
	params.TopK = e.expandTopK(originalTopK, scope.VisibleRatio)

	results, err := e.RetrieveEngineService.Retrieve(ctx, params)
	if err != nil {
		return nil, err
	}

	// 授权过滤：遍历嵌套结构，保留 Error 语义。
	authorized, filteredCount := e.filterResults(results, scope)

	if e.auditor != nil && filteredCount > 0 {
		e.auditor.AuditFiltered(ctx, scope, filteredCount)
	}

	return truncateResults(authorized, originalTopK), nil
}

// expandTopK 计算补偿后的 TopK。
//
// 补偿系数按可见率分档：可见率越低，需要的候选池越大。
// 上限 maxTopK（默认 200）来自上游 HNSW 效率边界：
// repository.go:444-458 注释明确 "a very large LIMIT forces HNSW to walk
// a near-exhaustive portion of the graph, often making it slower than a
// sequential scan"。
//
// 已知代价：极低可见率（<1%）下补偿仍可能不足（IA-05 须记录该边界）。
func (e *AuthorizingEngine) expandTopK(topK int, visibleRatio float64) int {
	factor := 2
	switch {
	case visibleRatio < 0.01:
		factor = 20
	case visibleRatio < 0.10:
		factor = 8
	case visibleRatio < 0.50:
		factor = 4
	}
	expanded := topK * factor
	if expanded > e.maxTopK {
		expanded = e.maxTopK
	}
	if expanded < topK {
		expanded = topK
	}
	return expanded
}

// filterResults 过滤检索结果。
//
// 关键：types.RetrieveResult 是嵌套结构（Results []*IndexWithScore），
// 需遍历内层；且必须保留 Error 字段语义——上游注释明确
// "a caller that reads the results must not ignore the error"。
func (e *AuthorizingEngine) filterResults(
	results []*types.RetrieveResult, scope *acl.ACLScope,
) ([]*types.RetrieveResult, int) {
	authorized := make([]*types.RetrieveResult, 0, len(results))
	filteredCount := 0

	for _, rr := range results {
		if rr == nil {
			continue
		}
		kept := make([]*types.IndexWithScore, 0, len(rr.Results))
		for _, idx := range rr.Results {
			if idx == nil {
				continue
			}
			decision, err := e.authorizer.Authorize(
				context.Background(), scope.Actor,
				acl.Resource{
					Type:     acl.ResourceKnowledge,
					ID:       idx.KnowledgeID,
					TenantID: scope.TargetTenantID,
					KBID:     idx.KnowledgeBaseID,
				},
				acl.ActionRetrieve,
			)
			// 授权判定异常时 fail-closed：剔除该命中。
			if err != nil || decision == nil || !decision.Allowed {
				filteredCount++
				continue
			}
			kept = append(kept, idx)
		}

		// 保留 Error 语义：即使全部过滤掉，部分失败信息也要向上传递。
		if len(kept) > 0 || rr.Error != nil {
			authorized = append(authorized, &types.RetrieveResult{
				Results:             kept,
				RetrieverEngineType: rr.RetrieverEngineType,
				RetrieverType:       rr.RetrieverType,
				Error:               rr.Error,
			})
		}
	}

	return authorized, filteredCount
}

// truncateResults 截断回原始 TopK。
//
// 注意：RRF 融合对 TopK 扩展敏感（上游用 rrfK+rank 计算），
// 扩大 TopK 会改变 rank 从而改变融合分数（IA-09 须验证排序稳定性）。
func truncateResults(results []*types.RetrieveResult, limit int) []*types.RetrieveResult {
	if limit <= 0 {
		return results
	}
	remaining := limit
	out := make([]*types.RetrieveResult, 0, len(results))
	for _, rr := range results {
		if remaining <= 0 {
			// 保留带 Error 的空结果，不静默丢弃。
			if rr.Error != nil {
				out = append(out, rr)
			}
			continue
		}
		if len(rr.Results) <= remaining {
			out = append(out, rr)
			remaining -= len(rr.Results)
			continue
		}
		out = append(out, &types.RetrieveResult{
			Results:             rr.Results[:remaining:remaining],
			RetrieverEngineType: rr.RetrieverEngineType,
			RetrieverType:       rr.RetrieverType,
			Error:               rr.Error,
		})
		remaining = 0
	}
	return out
}

// WrapEngineFactory 包装上游引擎工厂。
//
// 这是唯一的装配点：在 container/engine_factory.go 中包一层，
// 使全部 10 个检索驱动自动获得授权能力，无需修改任何驱动内部。
func WrapEngineFactory(
	upstream interfaces.EngineFactory,
	authorizer acl.Authorizer,
	auditor BypassAuditor,
	maxTopK int,
) interfaces.EngineFactory {
	return func(ctx context.Context, store types.VectorStore) (interfaces.RetrieveEngineService, error) {
		svc, err := upstream(ctx, store)
		if err != nil {
			return nil, fmt.Errorf("engine factory: %w", err)
		}
		return NewAuthorizingEngine(svc, authorizer, auditor, maxTopK), nil
	}
}
