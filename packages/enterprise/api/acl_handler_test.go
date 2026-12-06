//go:build enterprise

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/packages/enterprise/acl"
	"github.com/Tencent/WeKnora/packages/enterprise/store"
)

// --- 测试桩 ---

// stubStore 实现 handler 所需的 store 子集。
type stubStore struct {
	store.ACLStore
	entries []store.EntACLEntry
	fence   uint64
}

func (s *stubStore) LookupEntries(_ context.Context, _ acl.Resource) ([]store.EntACLEntry, error) {
	return s.entries, nil
}

func (s *stubStore) CurrentFence(_ context.Context, _ int64, _ []string) (uint64, error) {
	return s.fence, nil
}

func (s *stubStore) Grant(_ context.Context, _ store.EntACLEntry) (uint64, error) {
	s.fence++
	return s.fence, nil
}

func (s *stubStore) Revoke(_ context.Context, _ int64, _ uint64) error { return nil }

// allowAllAuthorizer 放行所有授权判定（用于隔离被测逻辑）。
type allowAllAuthorizer struct{}

func (a *allowAllAuthorizer) Authorize(
	_ context.Context, _ acl.ActorIdentity, _ acl.Resource, _ acl.Action,
) (*acl.Decision, error) {
	return &acl.Decision{Allowed: true, Source: "explicit"}, nil
}

func (a *allowAllAuthorizer) CompileScope(
	_ context.Context, actor acl.ActorIdentity, req acl.ScopeRequest,
) (*acl.ACLScope, error) {
	return &acl.ACLScope{Actor: actor, TargetKBIDs: req.KBIDs}, nil
}

func (a *allowAllAuthorizer) Revalidate(_ context.Context, _ *acl.ACLScope, _ []acl.Dependency) error {
	return nil
}

func (a *allowAllAuthorizer) Trace(
	_ context.Context, _ acl.ActorIdentity, _ acl.Resource, _ acl.Action,
) ([]acl.TraceStep, *acl.Decision, error) {
	return nil, &acl.Decision{Allowed: true, Source: "explicit"}, nil
}

// denyAllAuthorizer 拒绝所有授权判定。
type denyAllAuthorizer struct{ allowAllAuthorizer }

func (a *denyAllAuthorizer) Authorize(
	_ context.Context, _ acl.ActorIdentity, _ acl.Resource, _ acl.Action,
) (*acl.Decision, error) {
	return &acl.Decision{Allowed: false, Source: "default", Reason: "未授权"}, nil
}

// errorAuthorizer 模拟策略层不可用（DB 连接耗尽等）。
type errorAuthorizer struct{ allowAllAuthorizer }

func (a *errorAuthorizer) Authorize(
	_ context.Context, _ acl.ActorIdentity, _ acl.Resource, _ acl.Action,
) (*acl.Decision, error) {
	return nil, acl.ErrPolicyUnavailable
}

// --- 纯函数测试（无需 HTTP）---

// 五类原因必须可辨识（US-P2-13 / BR-12）。
func TestClassifyReason_FiveCategories(t *testing.T) {
	cases := []struct {
		name     string
		decision *acl.Decision
		want     string
	}{
		{
			name:     "显式允许",
			decision: &acl.Decision{Allowed: true, Source: "explicit"},
			want:     "explicit_allow",
		},
		{
			name:     "继承允许",
			decision: &acl.Decision{Allowed: true, Source: "inherit"},
			want:     "inherited_allow",
		},
		{
			name:     "默认允许",
			decision: &acl.Decision{Allowed: true, Source: "default"},
			want:     "default_allow",
		},
		{
			name:     "命中 deny",
			decision: &acl.Decision{Allowed: false, Effect: acl.EffectDeny, Source: "explicit"},
			want:     "deny_hit",
		},
		{
			name:     "继承断开",
			decision: &acl.Decision{Allowed: false, Source: "inherit", Reason: "继承已断开"},
			want:     "inherit_broken",
		},
		{
			name:     "角色上限",
			decision: &acl.Decision{Allowed: false, Source: "role_cap", Reason: "角色上限不足"},
			want:     "role_cap",
		},
		{
			name:     "默认关闭",
			decision: &acl.Decision{Allowed: false, Source: "default", Reason: "动作默认关闭"},
			want:     "default_off",
		},
		{
			name:     "前置动作未满足",
			decision: &acl.Decision{Allowed: false, Source: "prerequisite"},
			want:     "prerequisite_not_met",
		},
		{
			name:     "未授权",
			decision: &acl.Decision{Allowed: false, Source: "unknown"},
			want:     "no_grant",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := classifyReason(c.decision)
			if got != c.want {
				t.Errorf("classifyReason(%+v) = %q, want %q", c.decision, got, c.want)
			}
		})
	}
}

// deny_hit 与 inherit_broken 必须可辨识（AC-29 未覆盖的盲点）。
func TestClassifyReason_DenyAndInheritDistinguishable(t *testing.T) {
	deny := classifyReason(&acl.Decision{Allowed: false, Effect: acl.EffectDeny})
	inherit := classifyReason(&acl.Decision{Allowed: false, Source: "inherit", Reason: "继承已断开"})

	if deny == inherit {
		t.Errorf("deny_hit 与 inherit_broken 必须可辨识，实际都是 %q", deny)
	}
	if deny != "deny_hit" {
		t.Errorf("deny 应分类为 deny_hit，实际 %q", deny)
	}
	if inherit != "inherit_broken" {
		t.Errorf("继承断开应分类为 inherit_broken，实际 %q", inherit)
	}
}

// toDTO 不得暴露内部字段。
func TestToDTO_HidesInternalFields(t *testing.T) {
	e := store.EntACLEntry{
		ID:           1,
		ResourceType: "knowledge",
		ResourceID:   "doc-1",
		SubjectType:  "user",
		SubjectID:    "u-1",
		SubjectKey:   "user:u-1", // 内部生成列
		Action:       "view",
		Effect:       "allow",
		Inherited:    true, // 内部物化标记
	}

	b, err := json.Marshal(toDTO(e))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	s := string(b)

	// 内部字段不得出现在响应中
	for _, forbidden := range []string{"subject_key", "SubjectKey", "inherited", "Inherited"} {
		if bytes.Contains(b, []byte(forbidden)) {
			t.Errorf("DTO 泄露内部字段 %q: %s", forbidden, s)
		}
	}
	// 业务字段必须存在
	for _, required := range []string{"doc-1", "u-1", "view", "allow"} {
		if !bytes.Contains(b, []byte(required)) {
			t.Errorf("DTO 缺少字段 %q: %s", required, s)
		}
	}
}

// --- HTTP 层测试 ---

func newTestRouter(h *Handler) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	// 模拟上游 auth 中间件注入 Caller
	r.Use(func(c *gin.Context) {
		if c.GetHeader("X-Test-User") != "" {
			ctx := types.WithCaller(c.Request.Context(), types.Caller{
				TenantID: 1,
				UserID:   c.GetHeader("X-Test-User"),
				Role:     types.TenantRoleAdmin,
			})
			c.Request = c.Request.WithContext(ctx)
		}
		c.Next()
	})
	v1 := r.Group("/api/v1")
	h.Register(v1)
	return r
}

// 未登录必须 401。
func TestHTTP_UnauthorizedWithoutCaller(t *testing.T) {
	h := &Handler{}
	r := newTestRouter(h)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet,
		"/api/v1/enterprise/acl/entries?resource_type=knowledge&resource_id=d1&kb_id=kb1", nil)
	r.ServeHTTP(w, req)

	if w.Code != http.StatusUnauthorized {
		t.Errorf("未登录应返回 401，实际 %d: %s", w.Code, w.Body.String())
	}
}

// 缺少必填参数必须 400。
func TestHTTP_MissingParams(t *testing.T) {
	h := &Handler{}
	r := newTestRouter(h)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/enterprise/acl/entries", nil)
	req.Header.Set("X-Test-User", "u-1")
	r.ServeHTTP(w, req)

	if w.Code != http.StatusBadRequest {
		t.Errorf("缺参数应返回 400，实际 %d: %s", w.Code, w.Body.String())
	}
}

// 非法 resource_type 必须 400。
func TestHTTP_InvalidResourceType(t *testing.T) {
	h := &Handler{}
	r := newTestRouter(h)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet,
		"/api/v1/enterprise/acl/entries?resource_type=bogus&resource_id=d1&kb_id=kb1", nil)
	req.Header.Set("X-Test-User", "u-1")
	r.ServeHTTP(w, req)

	if w.Code != http.StatusBadRequest {
		t.Errorf("非法 resource_type 应返回 400，实际 %d", w.Code)
	}
	if !bytes.Contains(w.Body.Bytes(), []byte("ACL_INVALID_RESOURCE_TYPE")) {
		t.Errorf("错误码应为 ACL_INVALID_RESOURCE_TYPE: %s", w.Body.String())
	}
}

// 创建条目：非法动作必须 400。
func TestHTTP_CreateInvalidAction(t *testing.T) {
	h := &Handler{}
	r := newTestRouter(h)

	body, _ := json.Marshal(CreateEntryRequest{
		ResourceType: "knowledge",
		ResourceID:   "doc-1",
		KBID:         "kb-1",
		SubjectType:  "user",
		SubjectID:    "u-2",
		Action:       "bogus",
	})

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/enterprise/acl/entries", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Test-User", "u-1")
	r.ServeHTTP(w, req)

	if w.Code != http.StatusBadRequest {
		t.Errorf("非法动作应返回 400，实际 %d: %s", w.Code, w.Body.String())
	}
	if !bytes.Contains(w.Body.Bytes(), []byte("ACL_INVALID_ACTION")) {
		t.Errorf("错误码应为 ACL_INVALID_ACTION: %s", w.Body.String())
	}
}

// BR-21：禁止对 tenant_all 写 deny。
//
// 拦截点在 requireAction 之后，因此需要注入一个放行 manage 的 authorizer，
// 才能验证到 tenant_all deny 的专门拦截。
func TestHTTP_TenantAllDenyForbidden(t *testing.T) {
	h := &Handler{
		store:      &stubStore{},
		authorizer: &allowAllAuthorizer{},
	}
	r := newTestRouter(h)

	body, _ := json.Marshal(CreateEntryRequest{
		ResourceType: "knowledge",
		ResourceID:   "doc-1",
		KBID:         "kb-1",
		SubjectType:  "tenant_all",
		Action:       "view",
		Effect:       "deny",
	})

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/enterprise/acl/entries", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Test-User", "u-1")
	r.ServeHTTP(w, req)

	if w.Code != http.StatusUnprocessableEntity {
		t.Errorf("tenant_all deny 应返回 422，实际 %d: %s", w.Code, w.Body.String())
	}
	if !bytes.Contains(w.Body.Bytes(), []byte("ACL_TENANT_ALL_DENY_FORBIDDEN")) {
		t.Errorf("错误码应为 ACL_TENANT_ALL_DENY_FORBIDDEN: %s", w.Body.String())
	}
}

// AC-31 / BR-13：条目上限 200 时返回 409。
func TestHTTP_EntryLimitExceeded(t *testing.T) {
	entries := make([]store.EntACLEntry, acl.MaxEntriesPerResource)
	for i := range entries {
		entries[i] = store.EntACLEntry{
			ID: uint64(i + 1), SubjectType: "user",
			SubjectID: "u-" + string(rune('a'+i%26)), Action: "view", Effect: "allow",
		}
	}
	h := &Handler{
		store:      &stubStore{entries: entries},
		authorizer: &allowAllAuthorizer{},
	}
	r := newTestRouter(h)

	body, _ := json.Marshal(CreateEntryRequest{
		ResourceType: "knowledge",
		ResourceID:   "doc-1",
		KBID:         "kb-1",
		SubjectType:  "user",
		SubjectID:    "u-new",
		Action:       "view",
	})

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/enterprise/acl/entries", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Test-User", "u-1")
	r.ServeHTTP(w, req)

	if w.Code != http.StatusConflict {
		t.Errorf("条目超限应返回 409，实际 %d: %s", w.Code, w.Body.String())
	}
	if !bytes.Contains(w.Body.Bytes(), []byte("ACL_ENTRY_LIMIT_EXCEEDED")) {
		t.Errorf("错误码应为 ACL_ENTRY_LIMIT_EXCEEDED: %s", w.Body.String())
	}
}

// AC-36 / BR-10：同一主体同一动作不可同时存在 allow 与 deny。
func TestHTTP_ConflictingEffect(t *testing.T) {
	h := &Handler{
		store: &stubStore{entries: []store.EntACLEntry{{
			ID: 1, SubjectType: "user", SubjectID: "u-2",
			Action: "view", Effect: "allow",
		}}},
		authorizer: &allowAllAuthorizer{},
	}
	r := newTestRouter(h)

	body, _ := json.Marshal(CreateEntryRequest{
		ResourceType: "knowledge",
		ResourceID:   "doc-1",
		KBID:         "kb-1",
		SubjectType:  "user",
		SubjectID:    "u-2",
		Action:       "view",
		Effect:       "deny", // 与既有 allow 冲突
	})

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/enterprise/acl/entries", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Test-User", "u-1")
	r.ServeHTTP(w, req)

	if w.Code != http.StatusBadRequest {
		t.Errorf("effect 冲突应返回 400，实际 %d: %s", w.Code, w.Body.String())
	}
	if !bytes.Contains(w.Body.Bytes(), []byte("ACL_CONFLICTING_EFFECT")) {
		t.Errorf("错误码应为 ACL_CONFLICTING_EFFECT: %s", w.Body.String())
	}
}

// AC-32 / BR-14：不能撤销最后一个 manage 主体。
func TestHTTP_LastManageProtected(t *testing.T) {
	h := &Handler{
		store: &stubStore{entries: []store.EntACLEntry{{
			ID: 7, SubjectType: "user", SubjectID: "u-1",
			Action: "manage", Effect: "allow",
		}}},
		authorizer: &allowAllAuthorizer{},
	}
	r := newTestRouter(h)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodDelete,
		"/api/v1/enterprise/acl/entries/7?kb_id=kb-1&resource_type=knowledge&resource_id=doc-1", nil)
	req.Header.Set("X-Test-User", "u-1")
	r.ServeHTTP(w, req)

	if w.Code != http.StatusConflict {
		t.Errorf("撤销最后一个 manage 应返回 409，实际 %d: %s", w.Code, w.Body.String())
	}
	if !bytes.Contains(w.Body.Bytes(), []byte("ACL_LAST_MANAGE_PROTECTED")) {
		t.Errorf("错误码应为 ACL_LAST_MANAGE_PROTECTED: %s", w.Body.String())
	}
}

// 授权拒绝必须返回 404 而非 403（隐匿资源，防侧信道）。
func TestHTTP_DeniedReturns404NotForbidden(t *testing.T) {
	h := &Handler{
		store:      &stubStore{},
		authorizer: &denyAllAuthorizer{},
	}
	r := newTestRouter(h)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet,
		"/api/v1/enterprise/acl/entries?resource_type=knowledge&resource_id=d1&kb_id=kb1", nil)
	req.Header.Set("X-Test-User", "u-1")
	r.ServeHTTP(w, req)

	if w.Code != http.StatusNotFound {
		t.Errorf("无权访问应返回 404（隐匿资源），实际 %d: %s", w.Code, w.Body.String())
	}
}

// 授权决策异常必须 fail-closed，返回 503 而非放行。
func TestHTTP_AuthorizerErrorFailClosed(t *testing.T) {
	h := &Handler{
		store:      &stubStore{},
		authorizer: &errorAuthorizer{},
	}
	r := newTestRouter(h)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet,
		"/api/v1/enterprise/acl/entries?resource_type=knowledge&resource_id=d1&kb_id=kb1", nil)
	req.Header.Set("X-Test-User", "u-1")
	r.ServeHTTP(w, req)

	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("授权异常应返回 503（fail-closed），实际 %d: %s", w.Code, w.Body.String())
	}
	if !bytes.Contains(w.Body.Bytes(), []byte("ACL_POLICY_UNAVAILABLE")) {
		t.Errorf("错误码应为 ACL_POLICY_UNAVAILABLE: %s", w.Body.String())
	}
}

// 非法 effect 必须 400。
func TestHTTP_InvalidEffect(t *testing.T) {
	h := &Handler{}
	r := newTestRouter(h)

	body, _ := json.Marshal(CreateEntryRequest{
		ResourceType: "knowledge",
		ResourceID:   "doc-1",
		KBID:         "kb-1",
		SubjectType:  "user",
		SubjectID:    "u-2",
		Action:       "view",
		Effect:       "maybe",
	})

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/enterprise/acl/entries", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Test-User", "u-1")
	r.ServeHTTP(w, req)

	if w.Code != http.StatusBadRequest {
		t.Errorf("非法 effect 应返回 400，实际 %d: %s", w.Code, w.Body.String())
	}
}

// 批量授权仍属二期，必须返回 501 而非 404（明确告知未实现）。
//
// 注：my-permissions 已实现（US-P3-02 是三期唯一无业务依赖的功能），
// 见 TestAC64_MyPermissionsNoSideChannel。
func TestHTTP_BatchGrantReturns501(t *testing.T) {
	h := &Handler{}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	v1 := r.Group("/api/v1")
	h.RegisterExtended(v1)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/enterprise/acl/batch", nil)
	r.ServeHTTP(w, req)

	if w.Code != http.StatusNotImplemented {
		t.Errorf("batch 应返回 501，实际 %d", w.Code)
	}
}

// my-permissions 未登录必须 401（不是 501）。
func TestHTTP_MyPermissionsRequiresAuth(t *testing.T) {
	h := &Handler{}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	v1 := r.Group("/api/v1")
	h.RegisterExtended(v1)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/enterprise/acl/my-permissions", nil)
	r.ServeHTTP(w, req)

	if w.Code != http.StatusUnauthorized {
		t.Errorf("未登录应返回 401，实际 %d", w.Code)
	}
}

// --- US-P3-02：我的权限（AC-64 无侧信道）---

// 响应不得含任何可推断无权资源存在的字段。
func TestAC64_MyPermissionsNoSideChannel(t *testing.T) {
	h := &Handler{
		store: &stubStoreWithGrants{
			grants: []store.SubjectGrant{
				{ResourceType: "knowledge", ResourceID: "doc-1", KBID: "kb-1", Action: "view", Effect: "allow"},
			},
		},
	}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		ctx := types.WithCaller(c.Request.Context(), types.Caller{
			TenantID: 1, UserID: "u-1", Role: types.TenantRoleViewer,
		})
		c.Request = c.Request.WithContext(ctx)
		c.Next()
	})
	v1 := r.Group("/api/v1")
	h.RegisterExtended(v1)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/enterprise/acl/my-permissions", nil)
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("应返回 200，实际 %d: %s", w.Code, w.Body.String())
	}

	body := w.Body.Bytes()
	// 禁止出现的字段（可推断无权资源存在）
	forbidden := []string{
		"total", "unauthorized", "inaccessible", "denied_count",
		"total_count", "no_permission", "hidden",
	}
	for _, f := range forbidden {
		if bytes.Contains(body, []byte(f)) {
			t.Errorf("AC-64 违规：响应含可推断无权资源的字段 %q: %s", f, body)
		}
	}
	// 必须只含有权资源
	if !bytes.Contains(body, []byte("doc-1")) {
		t.Errorf("应包含有权资源 doc-1: %s", body)
	}
}

// 主体键必须包含用户、组、部门、全员四种。
func TestBuildSubjectKeys(t *testing.T) {
	keys := buildSubjectKeys(acl.ActorIdentity{
		TenantID:      1,
		UserID:        "u-1",
		GroupIDs:      []string{"g-1"},
		DepartmentIDs: []string{"d-1"},
	})

	want := map[string]bool{
		"user:u-1":       true,
		"group:g-1":      true,
		"department:d-1": true,
		"tenant_all:":    true,
	}
	if len(keys) != len(want) {
		t.Fatalf("主体键数量不符: got %d, want %d: %v", len(keys), len(want), keys)
	}
	for _, k := range keys {
		if !want[k] {
			t.Errorf("意外的主体键 %q", k)
		}
	}
}

// stubStoreWithGrants 支持 ListSubjectGrants 的测试桩。
type stubStoreWithGrants struct {
	store.ACLStore
	grants     []store.SubjectGrant
	nextCursor string
}

func (s *stubStoreWithGrants) ListSubjectGrants(
	_ context.Context, _ int64, _ []string, _ []string, _ string, _ int,
) ([]store.SubjectGrant, string, error) {
	return s.grants, s.nextCursor, nil
}
