//go:build enterprise

package seam

import (
	"context"
	"errors"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/Tencent/WeKnora/packages/enterprise/acl"
)

// --- 测试桩 ---

// stubEngine 模拟上游检索驱动。
type stubEngine struct {
	interfaces.RetrieveEngineService
	engineType types.RetrieverEngineType
	results    []*types.RetrieveResult
	calls      int
	lastParams types.RetrieveParams
}

func (s *stubEngine) EngineType() types.RetrieverEngineType { return s.engineType }
func (s *stubEngine) Support() []types.RetrieverType        { return []types.RetrieverType{types.VectorRetrieverType} }

func (s *stubEngine) Retrieve(_ context.Context, p types.RetrieveParams) ([]*types.RetrieveResult, error) {
	s.calls++
	s.lastParams = p
	// 按 TopK 截断，模拟驱动行为。
	out := make([]*types.RetrieveResult, 0, len(s.results))
	remaining := p.TopK
	for _, rr := range s.results {
		if remaining <= 0 {
			break
		}
		keep := rr.Results
		if len(keep) > remaining {
			keep = keep[:remaining]
		}
		out = append(out, &types.RetrieveResult{
			Results:             keep,
			RetrieverEngineType: rr.RetrieverEngineType,
			RetrieverType:       rr.RetrieverType,
			Error:               rr.Error,
		})
		remaining -= len(keep)
	}
	return out, nil
}

// stubAuthorizer 按白名单放行。
type stubAuthorizer struct {
	allowed map[string]bool
	err     error
}

func (s *stubAuthorizer) Authorize(
	_ context.Context, _ acl.ActorIdentity, res acl.Resource, _ acl.Action,
) (*acl.Decision, error) {
	if s.err != nil {
		return nil, s.err
	}
	if s.allowed[res.ID] {
		return &acl.Decision{Allowed: true, Source: "explicit"}, nil
	}
	return &acl.Decision{Allowed: false, Source: "default", Reason: "not granted"}, nil
}

func (s *stubAuthorizer) CompileScope(
	_ context.Context, actor acl.ActorIdentity, req acl.ScopeRequest,
) (*acl.ACLScope, error) {
	return &acl.ACLScope{
		Actor:          actor,
		TargetTenantID: actor.TenantID,
		TargetKBIDs:    req.KBIDs,
		PolicyState:    acl.PolicyStateEnforcing,
	}, nil
}

func (s *stubAuthorizer) Revalidate(_ context.Context, _ *acl.ACLScope, _ []acl.Dependency) error {
	return nil
}

func (s *stubAuthorizer) Trace(
	_ context.Context, _ acl.ActorIdentity, _ acl.Resource, _ acl.Action,
) ([]acl.TraceStep, *acl.Decision, error) {
	return nil, nil, nil
}

// stubAuditor 记录审计调用。
type stubAuditor struct {
	bypassCount   int
	filteredCount int
}

func (s *stubAuditor) AuditBypass(_ context.Context, _ string, _ types.RetrieverEngineType) {
	s.bypassCount++
}

func (s *stubAuditor) AuditFiltered(_ context.Context, _ *acl.ACLScope, _ int) {
	s.filteredCount++
}

// --- 测试辅助 ---

func mkResult(knowledgeIDs ...string) *types.RetrieveResult {
	idx := make([]*types.IndexWithScore, 0, len(knowledgeIDs))
	for _, id := range knowledgeIDs {
		idx = append(idx, &types.IndexWithScore{
			KnowledgeID:      id,
			KnowledgeBaseID:  "kb-1",
			ChunkID:          "c-" + id,
			Score:            1.0,
			MatchType:        types.MatchTypeEmbedding,
		})
	}
	return &types.RetrieveResult{
		Results:             idx,
		RetrieverEngineType: types.PostgresRetrieverEngineType,
		RetrieverType:       types.VectorRetrieverType,
	}
}

func enforcingScope(ratio float64) *acl.ACLScope {
	return &acl.ACLScope{
		Actor:          acl.ActorIdentity{TenantID: 1, UserID: "u-1"},
		TargetTenantID: 1,
		TargetKBIDs:    []string{"kb-1"},
		PolicyState:    acl.PolicyStateEnforcing,
		VisibleRatio:   ratio,
		VersionFence:   1,
	}
}

// --- 越权用例（对应方案 AC-01 ~ AC-14）---

// AC-01：未授权文档的 chunk 不得召回。
func TestAC01_UnauthorizedDocumentNotRecalled(t *testing.T) {
	upstream := &stubEngine{results: []*types.RetrieveResult{mkResult("doc-allowed", "doc-denied")}}
	az := &stubAuthorizer{allowed: map[string]bool{"doc-allowed": true}}
	aud := &stubAuditor{}
	eng := NewAuthorizingEngine(upstream, az, aud, 200)

	ctx := WithScope(context.Background(), enforcingScope(0.5))
	out, err := eng.Retrieve(ctx, types.RetrieveParams{TopK: 10})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	got := collectKnowledgeIDs(out)
	if contains(got, "doc-denied") {
		t.Errorf("AC-01 FAIL: unauthorized document recalled: %v", got)
	}
	if !contains(got, "doc-allowed") {
		t.Errorf("AC-01 FAIL: authorized document missing: %v", got)
	}
	if aud.filteredCount != 1 {
		t.Errorf("AC-01: expected 1 filtered audit, got %d", aud.filteredCount)
	}
}

// AC-03：无可见文档时返回空结果，不得退化为全库查询。
func TestAC03_NoVisibleDocumentsReturnsEmpty(t *testing.T) {
	upstream := &stubEngine{results: []*types.RetrieveResult{mkResult("doc-1", "doc-2")}}
	az := &stubAuthorizer{allowed: map[string]bool{}} // 全部拒绝
	aud := &stubAuditor{}
	eng := NewAuthorizingEngine(upstream, az, aud, 200)

	ctx := WithScope(context.Background(), enforcingScope(0.0))
	out, err := eng.Retrieve(ctx, types.RetrieveParams{TopK: 10})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := collectKnowledgeIDs(out); len(got) != 0 {
		t.Errorf("AC-03 FAIL: expected empty result, got %v", got)
	}
}

// AC-04：授权决策异常时 fail-closed，不返回任何结果。
func TestAC04_AuthorizerErrorFailClosed(t *testing.T) {
	upstream := &stubEngine{results: []*types.RetrieveResult{mkResult("doc-1")}}
	az := &stubAuthorizer{err: acl.ErrPolicyUnavailable}
	eng := NewAuthorizingEngine(upstream, az, &stubAuditor{}, 200)

	ctx := WithScope(context.Background(), enforcingScope(1.0))
	out, err := eng.Retrieve(ctx, types.RetrieveParams{TopK: 10})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// 决策异常时该命中被剔除，且不得放行。
	if got := collectKnowledgeIDs(out); len(got) != 0 {
		t.Errorf("AC-04 FAIL: fail-closed violated, got %v", got)
	}
}

// AC-09：全授权用户不得被误拦（v3.0 排除法方案的缺陷）。
func TestAC09_FullAccessUserNotBlocked(t *testing.T) {
	upstream := &stubEngine{results: []*types.RetrieveResult{mkResult("doc-1", "doc-2", "doc-3")}}
	az := &stubAuthorizer{allowed: map[string]bool{
		"doc-1": true, "doc-2": true, "doc-3": true,
	}}
	eng := NewAuthorizingEngine(upstream, az, &stubAuditor{}, 200)

	// 可见率 1.0：排除集为空。v3.0 排除法会误拦此处。
	ctx := WithScope(context.Background(), enforcingScope(1.0))
	out, err := eng.Retrieve(ctx, types.RetrieveParams{TopK: 10})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := collectKnowledgeIDs(out); len(got) != 3 {
		t.Errorf("AC-09 FAIL: full-access user blocked, got %v (want 3)", got)
	}
}

// 无 scope 且非内部路径 → fail-closed（安全关键）。
func TestMissingScopeFailClosed(t *testing.T) {
	upstream := &stubEngine{results: []*types.RetrieveResult{mkResult("doc-1")}}
	eng := NewAuthorizingEngine(upstream, &stubAuthorizer{}, &stubAuditor{}, 200)

	_, err := eng.Retrieve(context.Background(), types.RetrieveParams{TopK: 10})
	if !errors.Is(err, acl.ErrMissingScope) {
		t.Errorf("FAIL: expected ErrMissingScope, got %v", err)
	}
}

// 内部路径白名单：允许绕过但须写审计。
func TestInternalPathBypassAudited(t *testing.T) {
	upstream := &stubEngine{results: []*types.RetrieveResult{mkResult("doc-1")}}
	aud := &stubAuditor{}
	eng := NewAuthorizingEngine(upstream, &stubAuthorizer{}, aud, 200)

	ctx := WithInternalPath(context.Background(), "index-rebuild")
	out, err := eng.Retrieve(ctx, types.RetrieveParams{TopK: 10})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := collectKnowledgeIDs(out); len(got) != 1 {
		t.Errorf("internal path should bypass, got %v", got)
	}
	if aud.bypassCount != 1 {
		t.Errorf("internal bypass must be audited, got %d", aud.bypassCount)
	}
}

// 观察模式：仅记录不拦截（灰度期）。
func TestObservingModeDoesNotFilter(t *testing.T) {
	upstream := &stubEngine{results: []*types.RetrieveResult{mkResult("doc-1", "doc-2")}}
	az := &stubAuthorizer{allowed: map[string]bool{}}
	eng := NewAuthorizingEngine(upstream, az, &stubAuditor{}, 200)

	scope := enforcingScope(0.5)
	scope.PolicyState = acl.PolicyStateObserving
	ctx := WithScope(context.Background(), scope)

	out, err := eng.Retrieve(ctx, types.RetrieveParams{TopK: 10})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := collectKnowledgeIDs(out); len(got) != 2 {
		t.Errorf("observing mode must not filter, got %v (want 2)", got)
	}
}

// TopK 补偿：按可见率分档，且不超过上限。
func TestTopKExpansionByVisibleRatio(t *testing.T) {
	cases := []struct {
		ratio   float64
		topK    int
		wantMin int
		wantMax int
	}{
		{1.00, 10, 20, 200},  // 2x
		{0.30, 10, 40, 200},  // 4x
		{0.05, 10, 80, 200},  // 8x
		{0.005, 10, 200, 200}, // 20x，被上限截断
		{1.00, 150, 200, 200}, // 2x=300，被上限截断
	}
	for _, c := range cases {
		upstream := &stubEngine{results: []*types.RetrieveResult{mkResult("doc-1")}}
		az := &stubAuthorizer{allowed: map[string]bool{"doc-1": true}}
		eng := NewAuthorizingEngine(upstream, az, &stubAuditor{}, 200)

		ctx := WithScope(context.Background(), enforcingScope(c.ratio))
		_, err := eng.Retrieve(ctx, types.RetrieveParams{TopK: c.topK})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		got := upstream.lastParams.TopK
		if got < c.wantMin || got > c.wantMax {
			t.Errorf("ratio=%.3f topK=%d: expanded=%d, want [%d,%d]",
				c.ratio, c.topK, got, c.wantMin, c.wantMax)
		}
	}
}

// 结果截断回原始 TopK。
func TestTruncateToOriginalTopK(t *testing.T) {
	upstream := &stubEngine{results: []*types.RetrieveResult{
		mkResult("doc-1", "doc-2", "doc-3", "doc-4", "doc-5"),
	}}
	az := &stubAuthorizer{allowed: map[string]bool{
		"doc-1": true, "doc-2": true, "doc-3": true, "doc-4": true, "doc-5": true,
	}}
	eng := NewAuthorizingEngine(upstream, az, &stubAuditor{}, 200)

	ctx := WithScope(context.Background(), enforcingScope(1.0))
	out, err := eng.Retrieve(ctx, types.RetrieveParams{TopK: 2})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := collectKnowledgeIDs(out); len(got) != 2 {
		t.Errorf("FAIL: expected truncation to 2, got %d: %v", len(got), got)
	}
}

// 保留 RetrieveResult.Error 语义（上游明确要求不得忽略）。
func TestPreservePartialFailureError(t *testing.T) {
	upstream := &stubEngine{results: []*types.RetrieveResult{{
		Results:             []*types.IndexWithScore{{KnowledgeID: "doc-1", KnowledgeBaseID: "kb-1"}},
		RetrieverEngineType: types.PostgresRetrieverEngineType,
		RetrieverType:       types.VectorRetrieverType,
		Error:               errors.New("partial failure"),
	}}}
	az := &stubAuthorizer{allowed: map[string]bool{"doc-1": true}}
	eng := NewAuthorizingEngine(upstream, az, &stubAuditor{}, 200)

	ctx := WithScope(context.Background(), enforcingScope(1.0))
	out, err := eng.Retrieve(ctx, types.RetrieveParams{TopK: 10})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(out) == 0 || out[0].Error == nil {
		t.Error("FAIL: partial failure Error must be preserved")
	}
}

// 全部过滤掉但有 Error 时，Error 仍须向上传递。
func TestPreserveErrorWhenAllFiltered(t *testing.T) {
	upstream := &stubEngine{results: []*types.RetrieveResult{{
		Results:             []*types.IndexWithScore{{KnowledgeID: "doc-denied", KnowledgeBaseID: "kb-1"}},
		RetrieverEngineType: types.PostgresRetrieverEngineType,
		RetrieverType:       types.VectorRetrieverType,
		Error:               errors.New("partial failure"),
	}}}
	az := &stubAuthorizer{allowed: map[string]bool{}}
	eng := NewAuthorizingEngine(upstream, az, &stubAuditor{}, 200)

	ctx := WithScope(context.Background(), enforcingScope(0.5))
	out, err := eng.Retrieve(ctx, types.RetrieveParams{TopK: 10})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(out) == 0 || out[0].Error == nil {
		t.Error("FAIL: Error must propagate even when all results filtered")
	}
}

// --- 工具函数 ---

func collectKnowledgeIDs(rs []*types.RetrieveResult) []string {
	var out []string
	for _, r := range rs {
		for _, idx := range r.Results {
			out = append(out, idx.KnowledgeID)
		}
	}
	return out
}

func contains(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}
