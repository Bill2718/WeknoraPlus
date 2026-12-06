//go:build enterprise

// D-01 正向下推的三态语义与安全边界测试。
//
// 覆盖：
//   - 三态判定（全授权 / 无可见 / 部分可见）由聚合计数决定
//   - 空交集绝不退化为"不过滤"（VP-1-C 的直接防线）
//   - 下推不改变 TopK（无 RRF rank 漂移）
//   - 可见性解析失败一律 fail-closed
//   - 计数与 ID 列表口径不一致时 fail-closed
package seam

import (
	"context"
	"errors"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/Tencent/WeKnora/packages/enterprise/acl"
)

// --- 带可见性解析能力的授权器桩 ---

// pushdownAuthorizer 实现 acl.Authorizer + acl.VisibilityResolver。
type pushdownAuthorizer struct {
	stubAuthorizer
	visible    int
	total      int
	visibleIDs []string
	countErr   error
	listErr    error
	listCalls  int
	countCalls int
	// listMismatch 模拟计数与 ID 列表口径漂移。
	listMismatch bool
}

func (p *pushdownAuthorizer) CountVisible(
	_ context.Context, _ acl.ActorIdentity, _ acl.VisibilityRequest,
) (int, int, error) {
	p.countCalls++
	if p.countErr != nil {
		return 0, 0, p.countErr
	}
	return p.visible, p.total, nil
}

func (p *pushdownAuthorizer) VisibleKnowledgeIDs(
	_ context.Context, _ acl.ActorIdentity, _ acl.VisibilityRequest, limit int,
) ([]string, error) {
	p.listCalls++
	if p.listErr != nil {
		return nil, p.listErr
	}
	ids := p.visibleIDs
	if p.listMismatch {
		// 故意少返回一个，制造口径漂移。
		if len(ids) > 0 {
			ids = ids[:len(ids)-1]
		}
	}
	if limit > 0 && len(ids) > limit {
		return nil, errors.New("visible id list exceeds limit")
	}
	return ids, nil
}

// 编译期断言：桩必须同时满足两个接口。
var (
	_ acl.Authorizer         = (*pushdownAuthorizer)(nil)
	_ acl.VisibilityResolver = (*pushdownAuthorizer)(nil)
)

// newPushdownEngine 构造走正向下推路径的引擎。
func newPushdownEngine(
	upstream interfaces.RetrieveEngineService, az *pushdownAuthorizer,
) *AuthorizingEngine {
	return NewAuthorizingEngine(upstream, az, &stubAuditor{}, 200)
}

// --- 三态语义 ---

// 三态-全授权：visible == total → 不设置 KnowledgeIDs，原样透传（FR-19 / AC-15）。
func TestPushdown_AllAuthorized_PassesThroughUnchanged(t *testing.T) {
	upstream := &stubEngine{results: []*types.RetrieveResult{mkResult("doc-1", "doc-2", "doc-3")}}
	az := &pushdownAuthorizer{visible: 3, total: 3, visibleIDs: []string{"doc-1", "doc-2", "doc-3"}}
	eng := newPushdownEngine(upstream, az)

	ctx := WithScope(context.Background(), enforcingScope(1.0))
	out, err := eng.Retrieve(ctx, types.RetrieveParams{TopK: 10, KnowledgeBaseIDs: []string{"kb-1"}})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := collectKnowledgeIDs(out); len(got) != 3 {
		t.Errorf("全授权应原样返回 3 条，实际 %v", got)
	}
	// 关键：全授权不得设置 KnowledgeIDs，否则行为与改造前不逐字节一致。
	if len(upstream.lastParams.KnowledgeIDs) != 0 {
		t.Errorf("全授权必须不设置 KnowledgeIDs，实际 %v", upstream.lastParams.KnowledgeIDs)
	}
	// 全授权不应拉取 ID 列表（两阶段编译的第二阶段不触发）。
	if az.listCalls != 0 {
		t.Errorf("全授权不应拉取 ID 列表，实际调用 %d 次", az.listCalls)
	}
	// TopK 不得被扩大（无 RRF rank 漂移）。
	if upstream.lastParams.TopK != 10 {
		t.Errorf("正向下推不得改变 TopK，实际 %d", upstream.lastParams.TopK)
	}
}

// 三态-无可见：visible == 0 && total > 0 → 不调用驱动，直接返回空（FR-10 / AC-03）。
func TestPushdown_NoneVisible_DoesNotCallDriver(t *testing.T) {
	upstream := &stubEngine{results: []*types.RetrieveResult{mkResult("doc-1", "doc-2")}}
	az := &pushdownAuthorizer{visible: 0, total: 5}
	eng := newPushdownEngine(upstream, az)

	ctx := WithScope(context.Background(), enforcingScope(0.0))
	out, err := eng.Retrieve(ctx, types.RetrieveParams{TopK: 10})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := collectKnowledgeIDs(out); len(got) != 0 {
		t.Errorf("无可见必须返回空，实际 %v", got)
	}
	// 安全关键：不得调用驱动。VP-1-C 证实空 KnowledgeIDs = 全库泄露。
	if upstream.calls != 0 {
		t.Errorf("无可见必须不调用驱动，实际调用 %d 次", upstream.calls)
	}
}

// 三态-空库：total == 0 走全授权分支，交给驱动回答（保持空库行为零变更）。
func TestPushdown_EmptyLibrary_BehavesAsAll(t *testing.T) {
	upstream := &stubEngine{results: []*types.RetrieveResult{}}
	az := &pushdownAuthorizer{visible: 0, total: 0}
	eng := newPushdownEngine(upstream, az)

	ctx := WithScope(context.Background(), enforcingScope(1.0))
	_, err := eng.Retrieve(ctx, types.RetrieveParams{TopK: 10})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if upstream.calls != 1 {
		t.Errorf("空库应交给驱动回答（调用 1 次），实际 %d 次", upstream.calls)
	}
	if len(upstream.lastParams.KnowledgeIDs) != 0 {
		t.Errorf("空库不得设置 KnowledgeIDs，实际 %v", upstream.lastParams.KnowledgeIDs)
	}
}

// 三态-部分可见：0 < visible < total → params.KnowledgeIDs = 可见集。
func TestPushdown_Partial_PushesVisibleIDs(t *testing.T) {
	upstream := &stubEngine{results: []*types.RetrieveResult{mkResult("doc-1", "doc-2")}}
	az := &pushdownAuthorizer{visible: 2, total: 5, visibleIDs: []string{"doc-1", "doc-2"}}
	eng := newPushdownEngine(upstream, az)

	ctx := WithScope(context.Background(), enforcingScope(0.4))
	_, err := eng.Retrieve(ctx, types.RetrieveParams{TopK: 10, KnowledgeBaseIDs: []string{"kb-1"}})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	got := upstream.lastParams.KnowledgeIDs
	if len(got) != 2 || got[0] != "doc-1" || got[1] != "doc-2" {
		t.Errorf("部分可见应下推可见集，实际 %v", got)
	}
	// 下推路径不扩大 TopK —— 这是它相对后置过滤的核心优势。
	if upstream.lastParams.TopK != 10 {
		t.Errorf("下推不得改变 TopK，实际 %d", upstream.lastParams.TopK)
	}
	// KnowledgeBaseIDs 必须保留（AND 语义依赖它）。
	if len(upstream.lastParams.KnowledgeBaseIDs) != 1 {
		t.Errorf("必须保留 KnowledgeBaseIDs，实际 %v", upstream.lastParams.KnowledgeBaseIDs)
	}
}

// 部分可见 + 客户端收窄：取交集。
func TestPushdown_Partial_IntersectsClientNarrowing(t *testing.T) {
	upstream := &stubEngine{results: []*types.RetrieveResult{mkResult("doc-1")}}
	az := &pushdownAuthorizer{visible: 3, total: 5, visibleIDs: []string{"doc-1", "doc-2", "doc-3"}}
	eng := newPushdownEngine(upstream, az)

	ctx := WithScope(context.Background(), enforcingScope(0.6))
	_, err := eng.Retrieve(ctx, types.RetrieveParams{
		TopK:         10,
		KnowledgeIDs: []string{"doc-2", "doc-3", "doc-9"},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	got := upstream.lastParams.KnowledgeIDs
	if len(got) != 2 || got[0] != "doc-2" || got[1] != "doc-3" {
		t.Errorf("应取交集 {doc-2,doc-3}，实际 %v", got)
	}
}

// --- 安全关键：空交集不得退化为"不过滤" ---

// 空交集必须返回空结果且不调用驱动。
//
// VP-1-C 实测：上游驱动对空 KnowledgeIDs 切片不加 WHERE 条件 → 返回全库。
// 因此"交集为空"绝不能传给驱动。
func TestPushdown_EmptyIntersection_NeverLeaksWholeLibrary(t *testing.T) {
	upstream := &stubEngine{results: []*types.RetrieveResult{mkResult("doc-1", "doc-2", "doc-3")}}
	az := &pushdownAuthorizer{visible: 2, total: 5, visibleIDs: []string{"doc-1", "doc-2"}}
	eng := newPushdownEngine(upstream, az)

	ctx := WithScope(context.Background(), enforcingScope(0.4))
	out, err := eng.Retrieve(ctx, types.RetrieveParams{
		TopK:         10,
		KnowledgeIDs: []string{"doc-8", "doc-9"}, // 与可见集无重叠
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := collectKnowledgeIDs(out); len(got) != 0 {
		t.Errorf("空交集必须返回空，实际泄露 %v", got)
	}
	if upstream.calls != 0 {
		t.Errorf("空交集必须不调用驱动，实际调用 %d 次（会退化为全库查询）", upstream.calls)
	}
}

// intersectKnowledgeIDs 的直接单元测试：任何输入组合都不得返回"无过滤"语义。
func TestIntersectKnowledgeIDs(t *testing.T) {
	cases := []struct {
		name      string
		client    []string
		visible   []string
		want      []string
		wantEmpty bool
	}{
		{"客户端未收窄", nil, []string{"a", "b"}, []string{"a", "b"}, false},
		{"客户端收窄有交集", []string{"b", "c"}, []string{"a", "b"}, []string{"b"}, false},
		{"客户端收窄无交集", []string{"c"}, []string{"a", "b"}, nil, true},
		{"可见集为空", []string{"a"}, nil, nil, true},
		{"两者皆空", nil, nil, nil, true},
		{"客户端有重复", []string{"a", "a", "b"}, []string{"a", "b"}, []string{"a", "b"}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := intersectKnowledgeIDs(c.client, c.visible)
			if c.wantEmpty {
				if len(got) != 0 {
					t.Fatalf("必须返回空切片，实际 %v", got)
				}
				return
			}
			if len(got) != len(c.want) {
				t.Fatalf("want %v, got %v", c.want, got)
			}
			for i := range got {
				if got[i] != c.want[i] {
					t.Fatalf("want %v, got %v", c.want, got)
				}
			}
		})
	}
}

// 客户端收窄集不得扩大授权范围。
func TestIntersectKnowledgeIDs_ClientCannotWiden(t *testing.T) {
	got := intersectKnowledgeIDs([]string{"a", "b", "c", "d"}, []string{"a"})
	if len(got) != 1 || got[0] != "a" {
		t.Errorf("客户端只能缩小范围，实际 %v", got)
	}
}

// --- fail-closed ---

// 可见性计数失败 → fail-closed，不检索。
func TestPushdown_CountErrorFailClosed(t *testing.T) {
	upstream := &stubEngine{results: []*types.RetrieveResult{mkResult("doc-1")}}
	az := &pushdownAuthorizer{countErr: errors.New("db down")}
	eng := newPushdownEngine(upstream, az)

	ctx := WithScope(context.Background(), enforcingScope(0.5))
	out, err := eng.Retrieve(ctx, types.RetrieveParams{TopK: 10})
	if err == nil {
		t.Fatal("可见性解析失败必须返回 error")
	}
	if !errors.Is(err, acl.ErrVisibilityUnavailable) {
		t.Errorf("应包装 ErrVisibilityUnavailable，实际 %v", err)
	}
	if upstream.calls != 0 {
		t.Errorf("fail-closed 时不得调用驱动，实际 %d 次", upstream.calls)
	}
	if len(out) != 0 {
		t.Errorf("fail-closed 不得返回任何结果，实际 %v", out)
	}
}

// 可见 ID 列表拉取失败 → fail-closed。
func TestPushdown_ListErrorFailClosed(t *testing.T) {
	upstream := &stubEngine{results: []*types.RetrieveResult{mkResult("doc-1")}}
	az := &pushdownAuthorizer{visible: 2, total: 5, listErr: errors.New("db down")}
	eng := newPushdownEngine(upstream, az)

	ctx := WithScope(context.Background(), enforcingScope(0.4))
	if _, err := eng.Retrieve(ctx, types.RetrieveParams{TopK: 10}); err == nil {
		t.Fatal("ID 列表拉取失败必须返回 error")
	}
	if upstream.calls != 0 {
		t.Errorf("fail-closed 时不得调用驱动，实际 %d 次", upstream.calls)
	}
}

// 计数与 ID 列表口径不一致 → fail-closed（并发撤权或实现漂移）。
func TestPushdown_CountIdMismatchFailClosed(t *testing.T) {
	upstream := &stubEngine{results: []*types.RetrieveResult{mkResult("doc-1")}}
	az := &pushdownAuthorizer{
		visible: 2, total: 5,
		visibleIDs:   []string{"doc-1", "doc-2"},
		listMismatch: true,
	}
	eng := newPushdownEngine(upstream, az)

	ctx := WithScope(context.Background(), enforcingScope(0.4))
	_, err := eng.Retrieve(ctx, types.RetrieveParams{TopK: 10})
	if err == nil {
		t.Fatal("计数与 ID 列表口径不一致必须 fail-closed")
	}
	if !errors.Is(err, acl.ErrVisibilityUnavailable) {
		t.Errorf("应包装 ErrVisibilityUnavailable，实际 %v", err)
	}
	if upstream.calls != 0 {
		t.Errorf("fail-closed 时不得调用驱动，实际 %d 次", upstream.calls)
	}
}

// --- 可见集过大 → 后置过滤兜底 ---

// 实现方返回 ErrVisibleSetTooLarge 时必须退到后置过滤，
// 不能按计数判定为 Pushdown（否则会把"没拿到 ID 列表"当成"交集为空"，静默丢召回）。
func TestPushdown_VisibleSetTooLargeFallsBackToPostFilter(t *testing.T) {
	upstream := &stubEngine{results: []*types.RetrieveResult{mkResult("doc-1")}}
	az := &pushdownAuthorizer{
		stubAuthorizer: stubAuthorizer{allowed: map[string]bool{"doc-1": true}},
		visible:        3,
		total:          10,
		listErr:        acl.ErrVisibleSetTooLarge,
	}
	eng := newPushdownEngine(upstream, az)

	ctx := WithScope(context.Background(), enforcingScope(0.3))
	out, err := eng.Retrieve(ctx, types.RetrieveParams{TopK: 10})
	if err != nil {
		t.Fatalf("ErrVisibleSetTooLarge 是控制流信号，不得 fail-closed：%v", err)
	}
	if upstream.calls != 1 {
		t.Errorf("兜底路径应调用驱动 1 次，实际 %d 次", upstream.calls)
	}
	if len(upstream.lastParams.KnowledgeIDs) != 0 {
		t.Errorf("兜底路径不得下推 KnowledgeIDs，实际 %v", upstream.lastParams.KnowledgeIDs)
	}
	if upstream.lastParams.TopK <= 10 {
		t.Errorf("兜底路径应扩大 TopK，实际 %d", upstream.lastParams.TopK)
	}
	if got := collectKnowledgeIDs(out); len(got) != 1 || got[0] != "doc-1" {
		t.Errorf("兜底路径仍须逐条授权，实际 %v", got)
	}
}

// 可见集 > MaxPushdownIDs 时退到后置过滤，且不拉取 ID 列表。
func TestPushdown_OversizedVisibleSetFallsBackToPostFilter(t *testing.T) {
	upstream := &stubEngine{results: []*types.RetrieveResult{mkResult("doc-1")}}
	az := &pushdownAuthorizer{
		stubAuthorizer: stubAuthorizer{allowed: map[string]bool{"doc-1": true}},
		visible:        5000,
		total:          8000,
	}
	eng := newPushdownEngine(upstream, az)

	ctx := WithScope(context.Background(), enforcingScope(0.625))
	out, err := eng.Retrieve(ctx, types.RetrieveParams{TopK: 10})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if az.listCalls != 0 {
		t.Errorf("兜底路径不应拉取 ID 列表，实际 %d 次", az.listCalls)
	}
	if upstream.lastParams.TopK <= 10 {
		t.Errorf("兜底路径应扩大 TopK，实际 %d", upstream.lastParams.TopK)
	}
	if len(upstream.lastParams.KnowledgeIDs) != 0 {
		t.Errorf("兜底路径不得下推 KnowledgeIDs，实际 %v", upstream.lastParams.KnowledgeIDs)
	}
	if got := collectKnowledgeIDs(out); len(got) != 1 || got[0] != "doc-1" {
		t.Errorf("兜底路径仍须逐条授权，实际 %v", got)
	}
}

// --- DecideMode 单元测试 ---

func TestDecideMode(t *testing.T) {
	cfg := acl.DefaultModeConfig()
	cases := []struct {
		visible, total int
		want           acl.ScopeMode
		why            string
	}{
		{0, 0, acl.ScopeModeAll, "空库交给驱动回答"},
		{5, 0, acl.ScopeModeAll, "total<=0 一律全授权分支"},
		{0, 5, acl.ScopeModeNone, "无可见"},
		{5, 5, acl.ScopeModeAll, "全授权"},
		{6, 5, acl.ScopeModeAll, "计数超出也按全授权（保守不拦）"},
		{1, 5, acl.ScopeModePushdown, "部分可见"},
		{2000, 5000, acl.ScopeModePushdown, "恰好等于上限"},
		{2001, 5000, acl.ScopeModePostFilter, "超过上限退兜底"},
	}
	for _, c := range cases {
		got := acl.DecideMode(c.visible, c.total, cfg)
		if got != c.want {
			t.Errorf("DecideMode(%d,%d) = %s, want %s（%s）",
				c.visible, c.total, got, c.want, c.why)
		}
	}
}

// 未知 / 越界 Mode 必须拒绝（fail-closed 哨兵）。
//
// 注意：零值 ScopeModeInvalid 表示"尚未解析"，引擎会现地解析可见性，
// 因此这里用越界值验证 dispatch 的 default 分支。
func TestDispatch_UnknownModeFailClosed(t *testing.T) {
	upstream := &stubEngine{results: []*types.RetrieveResult{mkResult("doc-1")}}
	eng := NewAuthorizingEngine(upstream, &stubAuthorizer{}, &stubAuditor{}, 200)

	scope := enforcingScope(1.0)
	scope.Mode = acl.ScopeMode(99)
	ctx := WithScope(context.Background(), scope)

	_, err := eng.Retrieve(ctx, types.RetrieveParams{TopK: 10})
	if !errors.Is(err, acl.ErrScopeUnresolved) {
		t.Errorf("越界 Mode 必须拒绝，实际 %v", err)
	}
	if upstream.calls != 0 {
		t.Errorf("拒绝时不得调用驱动，实际 %d 次", upstream.calls)
	}
}

// --- 请求级 ScopeHolder：一次问答并发多次 Retrieve 只解析一次 ---

func TestScopeHolder_VisibilityResolvedOnce(t *testing.T) {
	upstream := &stubEngine{results: []*types.RetrieveResult{mkResult("doc-1")}}
	az := &pushdownAuthorizer{visible: 1, total: 5, visibleIDs: []string{"doc-1"}}
	eng := newPushdownEngine(upstream, az)

	// 模拟一次问答的 4 条并发检索路（关键词 / 向量 / 图谱 / 上下文扩展）。
	ctx := WithScopeHolder(WithScope(context.Background(), enforcingScope(0.2)))
	for i := 0; i < 4; i++ {
		if _, err := eng.Retrieve(ctx, types.RetrieveParams{TopK: 10}); err != nil {
			t.Fatalf("retrieve %d: %v", i, err)
		}
	}
	if az.countCalls != 1 {
		t.Errorf("同一请求内可见性只应解析 1 次，实际 %d 次", az.countCalls)
	}
	if az.listCalls != 1 {
		t.Errorf("同一请求内 ID 列表只应拉取 1 次，实际 %d 次", az.listCalls)
	}
	if upstream.calls != 4 {
		t.Errorf("驱动应被调用 4 次，实际 %d 次", upstream.calls)
	}
}

// 无 holder（worker / 定时任务）时每次都解析，但仍必须 fail-closed。
func TestScopeHolder_AbsentHolderResolvesEachTime(t *testing.T) {
	upstream := &stubEngine{results: []*types.RetrieveResult{mkResult("doc-1")}}
	az := &pushdownAuthorizer{visible: 1, total: 5, visibleIDs: []string{"doc-1"}}
	eng := newPushdownEngine(upstream, az)

	ctx := WithScope(context.Background(), enforcingScope(0.2))
	for i := 0; i < 3; i++ {
		if _, err := eng.Retrieve(ctx, types.RetrieveParams{TopK: 10}); err != nil {
			t.Fatalf("retrieve %d: %v", i, err)
		}
	}
	if az.countCalls != 3 {
		t.Errorf("无 holder 时应每次解析，实际 %d 次", az.countCalls)
	}
}
