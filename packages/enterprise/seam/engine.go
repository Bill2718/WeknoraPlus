//go:build enterprise

// Package seam 是企业代码与上游之间的接缝层。
//
// 设计约束（见 docs/最小侵入架构设计.md 与 docs/架构实现方案-梁承宇.md）：
//   - 保持薄（< 1200 行），只做适配，不做业务逻辑
//   - 不修改上游任何文件的内部实现
//   - 通过装饰器与 context 传递能力，上游完全无感
//   - 只依赖上游的公开接口（internal/types、internal/types/interfaces），
//     不 import internal/application/**——这是控制 rebase 冲突面的物理边界
package seam

import (
	"context"
	"errors"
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
	cfg        acl.ModeConfig
	injector   ScopeInjector
}

// AuthorizingEngineService 是 AuthorizingEngine 的导出别名。
//
// 存在理由：seam/registry.go 的 wrapIdempotent 需要一个稳定的具体类型名
// 做重复包装检测，而 AuthorizingEngine 这个名字在设计文档里指的是
// "装饰后的引擎"这一角色。别名让两者指向同一类型，断言不会分裂。
type AuthorizingEngineService = AuthorizingEngine

// BypassAuditor 记录内部路径绕过与授权过滤事件。
type BypassAuditor interface {
	// AuditBypass 记录内部路径绕过。
	AuditBypass(ctx context.Context, reason string, engineType types.RetrieverEngineType)
	// AuditFiltered 记录被授权过滤掉的命中。
	// 注意：只记录策略判定结果，不记录被拦截内容的 ID 列表
	// （避免"为审计而越权访问内容本身"，见 12.1.1）。
	AuditFiltered(ctx context.Context, scope *acl.ACLScope, filteredCount int)
}

// EngineOption 配置 AuthorizingEngine 的可选能力。
type EngineOption func(*AuthorizingEngine)

// WithModeConfig 覆盖模式选择阈值（正向下推上限 / 后置过滤 TopK 上限）。
func WithModeConfig(cfg acl.ModeConfig) EngineOption {
	return func(e *AuthorizingEngine) { e.cfg = cfg }
}

// WithInjector 注入 ScopeInjector，使引擎能在 Retrieve 内惰性解析 scope
// （D-02：决策点放在检索边界，覆盖全部 7 个访问入口）。
//
// 未注入时引擎只认 ctx 中已有的 scope（WithScope），这保持了既有调用方
// 与测试的兼容；注入后，ctx 中无 scope 时会走 injector 惰性解析。
func WithInjector(inj ScopeInjector) EngineOption {
	return func(e *AuthorizingEngine) { e.injector = inj }
}

// NewAuthorizingEngine 构造装饰器。
// maxTopK 为后置过滤兜底路径的 TopK 补偿上限，默认 200
// （与上游 HNSW 效率边界一致）。
func NewAuthorizingEngine(
	upstream interfaces.RetrieveEngineService,
	authorizer acl.Authorizer,
	auditor BypassAuditor,
	maxTopK int,
	opts ...EngineOption,
) *AuthorizingEngine {
	if maxTopK <= 0 {
		maxTopK = acl.MaxPostFilterTopK
	}
	e := &AuthorizingEngine{
		RetrieveEngineService: upstream,
		authorizer:            authorizer,
		auditor:               auditor,
		maxTopK:               maxTopK,
		cfg:                   acl.DefaultModeConfig(),
	}
	for _, o := range opts {
		o(e)
	}
	return e
}

// NewAuthorizingEngineService 是 NewAuthorizingEngine 的别名，
// 与设计文档 §3.3 的命名保持一致。
func NewAuthorizingEngineService(
	upstream interfaces.RetrieveEngineService,
	authorizer acl.Authorizer,
	auditor BypassAuditor,
	maxTopK int,
	opts ...EngineOption,
) *AuthorizingEngineService {
	return NewAuthorizingEngine(upstream, authorizer, auditor, maxTopK, opts...)
}

// Retrieve 执行授权检索。
//
// 主路径是正向下推（D-01）：把可见文档 ID 写进 params.KnowledgeIDs。
// 全部 10 个驱动都把 KnowledgeIDs 实现为与 KnowledgeBaseIDs 的 AND 过滤，
// 因此过滤发生在 WHERE 内、LIMIT 之前——不存在 BM25 截断、RRF rank 漂移、
// HNSW 大 LIMIT 退化与极低可见率召回不足。
//
// 流程：
//  1. 取 scope（ctx 已有 → 直接用；否则经 injector 惰性解析）
//  2. 无 scope 且非内部路径 → fail-closed
//  3. 观察模式 → 透传
//  4. 解析可见性（聚合计数）→ 判定三态
//  5. 按模式分派：All 透传 / None 短路 / Pushdown 下推 / PostFilter 兜底
//  6. 输出前复核（Revalidate）
//
// 失败语义：任何授权环节出错都返回 error，绝不降级放行（FR-09 / AC-04）。
func (e *AuthorizingEngine) Retrieve(
	ctx context.Context, params types.RetrieveParams,
) ([]*types.RetrieveResult, error) {
	scope, hasScope := ScopeFromContext(ctx)

	if !hasScope {
		// 优先尝试惰性解析（D-02）。injector 内部会做内部路径白名单判定。
		if e.injector != nil {
			resolved, err := e.injector.Resolve(ctx, acl.ScopeRequest{
				KBIDs:        params.KnowledgeBaseIDs,
				KnowledgeIDs: params.KnowledgeIDs,
				TagIDs:       params.TagIDs,
				Action:       acl.ActionRetrieve,
			})
			if err != nil {
				return nil, err
			}
			scope, hasScope = resolved, resolved != nil
		}
	}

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

	// scope 已带 Mode（由 injector 解析可见性后写入）→ 直接分派。
	if scope.Mode != acl.ScopeModeInvalid {
		return e.dispatch(ctx, params, scope)
	}

	// scope 未带 Mode：现地解析可见性。
	return e.resolveAndDispatch(ctx, params, scope)
}

// resolveAndDispatch 解析聚合计数与可见集，判定三态后分派。
func (e *AuthorizingEngine) resolveAndDispatch(
	ctx context.Context, params types.RetrieveParams, scope *acl.ACLScope,
) ([]*types.RetrieveResult, error) {
	resolver, ok := e.authorizer.(acl.VisibilityResolver)
	if !ok {
		// 环境未提供可见性解析能力：退到后置过滤兜底路径。
		// 后置过滤是安全的（逐条 Authorize），只是有 D-01 列出的四项代价。
		return e.retrieveWithPostFilter(ctx, params, scope)
	}

	vis, err := e.resolveVisibility(ctx, resolver, scope, params)
	if err != nil {
		// fail-closed：可见性算不出来就不检索（FM-01）。
		return nil, err
	}
	mode := acl.DecideMode(vis.VisibleCount, vis.TotalCount, e.cfg)
	if vis.TooLarge {
		// 实现方明确告知可见集超出下推上限：强制兜底。
		// 不能按计数判定，否则会把"没拿到 ID 列表"误当成"交集为空"。
		mode = acl.ScopeModePostFilter
	}
	resolved := *scope
	resolved.Mode = mode
	resolved.VisibleCount = vis.VisibleCount
	resolved.TotalCount = vis.TotalCount
	resolved.VisibleIDs = vis.VisibleIDs

	return e.dispatch(ctx, params, &resolved)
}

// resolveVisibility 解析聚合计数；仅在需要下推时才拉取 ID 列表。
//
// 两阶段编译：第一阶段只取计数（一次聚合 SQL），第二阶段仅在
// ScopeModePushdown 时拉取 ID 列表。全授权 / 无可见两种状态
// 完全不产生 ID 列表传输。
//
// 同一请求内走 ScopeHolder 的 sync.Once：一次问答并发触发 4 次 Retrieve
// （关键词路 / 向量路 / 图谱路 / 上下文扩展）只解析一次可见性。
func (e *AuthorizingEngine) resolveVisibility(
	ctx context.Context,
	resolver acl.VisibilityResolver,
	scope *acl.ACLScope,
	params types.RetrieveParams,
) (*acl.Visibility, error) {
	resolve := func() (*acl.Visibility, error) {
		return e.resolveVisibilityOnce(ctx, resolver, scope, params)
	}
	if holder, ok := ScopeHolderFromContext(ctx); ok {
		return holder.Visibility(resolve)
	}
	return resolve()
}

// resolveVisibilityOnce 执行一次可见性解析。
func (e *AuthorizingEngine) resolveVisibilityOnce(
	ctx context.Context,
	resolver acl.VisibilityResolver,
	scope *acl.ACLScope,
	params types.RetrieveParams,
) (*acl.Visibility, error) {
	req := acl.VisibilityRequest{
		KBIDs:        scope.TargetKBIDs,
		KnowledgeIDs: params.KnowledgeIDs,
		Action:       acl.ActionRetrieve,
	}
	if len(req.KBIDs) == 0 {
		req.KBIDs = params.KnowledgeBaseIDs
	}

	visible, total, err := resolver.CountVisible(ctx, scope.Actor, req)
	if err != nil {
		return nil, fmt.Errorf("%w: count visible: %v", acl.ErrVisibilityUnavailable, err)
	}

	vis := &acl.Visibility{VisibleCount: visible, TotalCount: total}

	// 只有判定为 Pushdown 才需要 ID 列表。
	if acl.DecideMode(visible, total, e.cfg) != acl.ScopeModePushdown {
		return vis, nil
	}

	ids, err := resolver.VisibleKnowledgeIDs(ctx, scope.Actor, req, e.cfg.MaxPushdownIDs)
	if err != nil {
		// 可见集超出上限是控制流信号：退到后置过滤兜底，不是故障。
		// 兜底路径此时可见率必然较高（> 50%），TopK 补偿损失有界。
		if errors.Is(err, acl.ErrVisibleSetTooLarge) {
			return &acl.Visibility{
				VisibleCount: visible,
				TotalCount:   total,
				TooLarge:     true,
			}, nil
		}
		return nil, fmt.Errorf("%w: list visible ids: %v", acl.ErrVisibilityUnavailable, err)
	}
	// 计数与 ID 列表口径必须一致。不一致说明并发撤权或实现漂移，
	// 此时 fail-closed，绝不猜（猜错方向就是越权）。
	if len(ids) != visible {
		return nil, fmt.Errorf(
			"%w: count/id mismatch (visible=%d ids=%d)", acl.ErrVisibilityUnavailable, visible, len(ids))
	}
	vis.VisibleIDs = ids
	return vis, nil
}

// dispatch 按 scope.Mode 分派检索。
func (e *AuthorizingEngine) dispatch(
	ctx context.Context, params types.RetrieveParams, scope *acl.ACLScope,
) ([]*types.RetrieveResult, error) {
	switch scope.Mode {
	case acl.ScopeModeAll:
		// 全授权：不加任何过滤，行为与改造前逐字节一致（FR-19 / AC-15）。
		return e.delegate(ctx, params, scope)

	case acl.ScopeModeNone:
		// 无可见文档：不调用驱动。
		// 避免退化为全库查询（FR-10 / AC-03），同时消除"结果变少"这一侧信道。
		// VP-1-C 已实测证实：空 KnowledgeIDs 切片 = 不加条件 = 全库泄露，
		// 因此这里必须短路，绝不能把空切片交给驱动。
		if e.auditor != nil {
			e.auditor.AuditFiltered(ctx, scope, 0)
		}
		return nil, nil

	case acl.ScopeModePushdown:
		narrowed := params
		narrowed.KnowledgeIDs = intersectKnowledgeIDs(params.KnowledgeIDs, scope.VisibleIDs)
		if len(narrowed.KnowledgeIDs) == 0 {
			// 交集为空：客户端收窄集与授权可见集无重叠。
			// 必须返回空，绝不能退化为"不过滤"（VP-1-C）。
			if e.auditor != nil {
				e.auditor.AuditFiltered(ctx, scope, 0)
			}
			return nil, nil
		}
		return e.delegate(ctx, narrowed, scope)

	case acl.ScopeModePostFilter:
		return e.retrieveWithPostFilter(ctx, params, scope)

	default:
		// 含 ScopeModeInvalid：fail-closed 哨兵。
		return nil, acl.ErrScopeUnresolved
	}
}

// delegate 调用上游驱动并做输出前复核。
func (e *AuthorizingEngine) delegate(
	ctx context.Context, params types.RetrieveParams, scope *acl.ACLScope,
) ([]*types.RetrieveResult, error) {
	results, err := e.RetrieveEngineService.Retrieve(ctx, params)
	if err != nil {
		return nil, err
	}
	return e.revalidate(ctx, scope, results)
}

// revalidate 在结果交付前复核版本围栏与并发撤权（FR-08）。
//
// 复核失败一律 fail-closed：返回 error，不放行任何命中。
// 依赖列表只取已授权命中的来源文档，避免为被拒内容触发额外查询。
func (e *AuthorizingEngine) revalidate(
	ctx context.Context, scope *acl.ACLScope, results []*types.RetrieveResult,
) ([]*types.RetrieveResult, error) {
	deps := deriveDependencies(results)
	if err := e.authorizer.Revalidate(ctx, scope, deps); err != nil {
		return nil, fmt.Errorf("revalidate: %w", err)
	}
	return results, nil
}

// maxRevalidateDeps 是单次复核的依赖条数上限。
// 超过时只复核前 N 条：复核的目的是发现并发撤权，抽样已足以触发版本围栏
// 校验（Revalidate 第一步就是版本围栏比对），不需要为全部命中付查询成本。
const maxRevalidateDeps = 200

// deriveDependencies 从检索结果提取派生产物依赖。
func deriveDependencies(results []*types.RetrieveResult) []acl.Dependency {
	deps := make([]acl.Dependency, 0, 8)
	seen := make(map[string]struct{}, 8)
	for _, rr := range results {
		if rr == nil {
			continue
		}
		for _, idx := range rr.Results {
			if idx == nil || idx.KnowledgeID == "" {
				continue
			}
			if _, dup := seen[idx.KnowledgeID]; dup {
				continue
			}
			seen[idx.KnowledgeID] = struct{}{}
			deps = append(deps, acl.Dependency{
				DerivedType: "chunk",
				DerivedID:   idx.ChunkID,
				SourceType:  "document",
				SourceID:    idx.KnowledgeID,
			})
			if len(deps) >= maxRevalidateDeps {
				return deps
			}
		}
	}
	return deps
}

// retrieveWithPostFilter 是大可见集兜底路径（可见集 > MaxPushdownIDs）。
//
// 此时可见率必然较高（> 50% 才会走到这里），TopK 补偿损失有界。
// 已知代价（IA-05 / IA-09 / IA-10）：
//   - BM25 路径 LIMIT TopK 先截断再过滤
//   - RRF 融合用 rrfK+rank 计算，扩大 TopK 会改变 rank → 排序漂移
//   - TopK 补偿上限 200，极低可见率仍可能召回不足
func (e *AuthorizingEngine) retrieveWithPostFilter(
	ctx context.Context, params types.RetrieveParams, scope *acl.ACLScope,
) ([]*types.RetrieveResult, error) {
	originalTopK := params.TopK

	// TopK 补偿：过滤会减少结果，需扩大候选池。
	params.TopK = e.expandTopK(originalTopK, scope.VisibleRatio)

	results, err := e.RetrieveEngineService.Retrieve(ctx, params)
	if err != nil {
		return nil, err
	}

	// 授权过滤：遍历嵌套结构，保留 Error 语义。
	authorized, filteredCount := e.filterResults(ctx, results, scope)

	if e.auditor != nil && filteredCount > 0 {
		e.auditor.AuditFiltered(ctx, scope, filteredCount)
	}

	out := truncateResults(authorized, originalTopK)
	return e.revalidate(ctx, scope, out)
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
// 正向下推路径不存在该问题，本函数只服务于兜底路径。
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
	ctx context.Context, results []*types.RetrieveResult, scope *acl.ACLScope,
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
				ctx, scope.Actor,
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

// intersectKnowledgeIDs 计算客户端收窄集与授权可见集的交集。
//
// 客户端只能缩小范围，不能扩大（6.4.3）。
// clientIDs 为空表示客户端未收窄，此时返回全部 visibleIDs。
//
// 安全关键：交集为空必须返回空切片，绝不能退化为"不过滤"。
// VP-1-C 实测证实上游驱动对空 KnowledgeIDs 切片不加任何 WHERE 条件，
// 返回全库结果——因此调用方必须在 len == 0 时短路，不得传给驱动。
func intersectKnowledgeIDs(clientIDs, visibleIDs []string) []string {
	if len(clientIDs) == 0 {
		out := make([]string, len(visibleIDs))
		copy(out, visibleIDs)
		return out
	}
	visible := make(map[string]struct{}, len(visibleIDs))
	for _, id := range visibleIDs {
		visible[id] = struct{}{}
	}
	out := make([]string, 0, len(clientIDs))
	seen := make(map[string]struct{}, len(clientIDs))
	for _, id := range clientIDs {
		if _, ok := visible[id]; !ok {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

// WrapEngineFactory 包装上游引擎工厂。
//
// 保留原因：设计文档 §3.3 曾用它做装配点，D-03 改为装饰注册表后它不再是
// 主路径（装饰注册表一次覆盖三条引擎创建路径）。此处保留供只需要包装
// 单条工厂路径的场景使用。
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
