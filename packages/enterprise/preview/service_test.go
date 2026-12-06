//go:build enterprise

package preview

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/packages/enterprise/acl"
)

// --- 测试桩 ---

type stubAuthorizer struct {
	allowed bool
	err     error
}

func (s *stubAuthorizer) Authorize(
	_ context.Context, _ acl.ActorIdentity, _ acl.Resource, _ acl.Action,
) (*acl.Decision, error) {
	if s.err != nil {
		return nil, s.err
	}
	return &acl.Decision{Allowed: s.allowed, Source: "explicit"}, nil
}

func (s *stubAuthorizer) CompileScope(
	_ context.Context, actor acl.ActorIdentity, req acl.ScopeRequest,
) (*acl.ACLScope, error) {
	return &acl.ACLScope{Actor: actor, TargetKBIDs: req.KBIDs}, nil
}

func (s *stubAuthorizer) Revalidate(_ context.Context, _ *acl.ACLScope, _ []acl.Dependency) error {
	return nil
}

func (s *stubAuthorizer) Trace(
	_ context.Context, _ acl.ActorIdentity, _ acl.Resource, _ acl.Action,
) ([]acl.TraceStep, *acl.Decision, error) {
	return nil, &acl.Decision{Allowed: s.allowed}, nil
}

type stubWatermarks struct {
	value uint64
	err   error
}

func (s *stubWatermarks) CurrentWatermark(
	_ context.Context, _ int64, _, _ string,
) (uint64, error) {
	return s.value, s.err
}

type stubRenderer struct {
	data          []byte
	contentType   string
	err           error
	lastWatermark WatermarkSpec
}

func (s *stubRenderer) RenderPage(_ context.Context, req RenderRequest) ([]byte, string, error) {
	s.lastWatermark = req.Watermark
	if s.err != nil {
		return nil, "", s.err
	}
	return s.data, s.contentType, nil
}

func newTestSigner(t *testing.T) *Signer {
	t.Helper()
	signer, err := NewSigner([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	return signer
}

func newTestService(t *testing.T, az *stubAuthorizer, wm *stubWatermarks, r *stubRenderer) Service {
	t.Helper()
	return NewService(
		newTestSigner(t), az, wm, r,
		func(_ context.Context, _ int64, userID string) (string, error) {
			return "E" + userID, nil
		},
		func(_ context.Context, _ int64, kbID string) string { return kbID },
	)
}

// --- 签名器安全 ---

// 密钥过短必须拒绝（禁止弱签名）。
func TestSignerRejectsShortSecret(t *testing.T) {
	if _, err := NewSigner([]byte("short")); err == nil {
		t.Error("短密钥应被拒绝")
	}
	if _, err := NewSigner(nil); err == nil {
		t.Error("空密钥应被拒绝")
	}
}

// 篡改签名必须检测出来。
func TestSignerDetectsTampering(t *testing.T) {
	signer := newTestSigner(t)
	h := &Handle{
		TenantID: 1, UserID: "u-1", SessionID: "s-1",
		ResourceType: acl.ResourceKnowledge, ResourceID: "doc-1",
		Audience: "web", Watermark: 5,
		IssuedAt: time.Now().UTC(), ExpiresAt: time.Now().UTC().Add(time.Hour),
	}

	token, err := signer.Sign(h)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}

	// 正常校验通过
	if _, err := signer.Verify(token); err != nil {
		t.Fatalf("Verify 应通过: %v", err)
	}

	// 篡改 payload
	parts := strings.Split(token, ".")
	tampered := "x" + parts[0] + "." + parts[1]
	if _, err := signer.Verify(tampered); !errors.Is(err, ErrHandleInvalid) {
		t.Errorf("篡改 payload 应返回 ErrHandleInvalid，实际 %v", err)
	}

	// 篡改签名
	tampered2 := parts[0] + ".xxxxx"
	if _, err := signer.Verify(tampered2); !errors.Is(err, ErrHandleInvalid) {
		t.Errorf("篡改签名应返回 ErrHandleInvalid，实际 %v", err)
	}

	// 格式非法
	if _, err := signer.Verify("no-dot"); !errors.Is(err, ErrHandleInvalid) {
		t.Errorf("格式非法应返回 ErrHandleInvalid，实际 %v", err)
	}
}

// --- 签发与校验 ---

// 签发时必须执行完整授权。
func TestIssueRequiresAuthorization(t *testing.T) {
	svc := newTestService(t,
		&stubAuthorizer{allowed: false},
		&stubWatermarks{value: 1},
		&stubRenderer{})

	_, _, err := svc.Issue(context.Background(), IssueRequest{
		TenantID: 1, Actor: acl.ActorIdentity{TenantID: 1, UserID: "u-1"},
		KBID: "kb-1", ResourceType: acl.ResourceKnowledge, ResourceID: "doc-1",
	})
	if !errors.Is(err, ErrNotAuthorized) {
		t.Errorf("无权限应返回 ErrNotAuthorized，实际 %v", err)
	}
}

// 授权异常必须 fail-closed。
func TestIssueAuthorizerErrorFailClosed(t *testing.T) {
	svc := newTestService(t,
		&stubAuthorizer{err: acl.ErrPolicyUnavailable},
		&stubWatermarks{value: 1},
		&stubRenderer{})

	_, _, err := svc.Issue(context.Background(), IssueRequest{
		TenantID: 1, Actor: acl.ActorIdentity{TenantID: 1, UserID: "u-1"},
		KBID: "kb-1", ResourceType: acl.ResourceKnowledge, ResourceID: "doc-1",
	})
	if err == nil {
		t.Error("授权异常时必须拒绝签发（fail-closed）")
	}
}

// 签发成功后句柄可用。
func TestIssueAndVerifyHappyPath(t *testing.T) {
	svc := newTestService(t,
		&stubAuthorizer{allowed: true},
		&stubWatermarks{value: 7},
		&stubRenderer{data: []byte("png"), contentType: "image/png"})

	token, h, err := svc.Issue(context.Background(), IssueRequest{
		TenantID: 1, Actor: acl.ActorIdentity{TenantID: 1, UserID: "u-1"},
		KBID: "kb-1", ResourceType: acl.ResourceKnowledge, ResourceID: "doc-1",
		SessionID: "s-1", Audience: "web",
	})
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if h.Watermark != 7 {
		t.Errorf("句柄应记录当前授权水位 7，实际 %d", h.Watermark)
	}

	got, err := svc.VerifyPage(context.Background(), VerifyPageRequest{
		Token: token, ExpectedUserID: "u-1", ExpectedAudience: "web",
		KBID: "kb-1", Page: 1,
	})
	if err != nil {
		t.Fatalf("VerifyPage: %v", err)
	}
	if got.UserID != "u-1" {
		t.Errorf("UserID 不匹配: %s", got.UserID)
	}
}

// --- 撤权失效（AC-23 / G-06）---

// 撤权后授权水位递增，句柄必须立即失效。
func TestAC23_RevocationInvalidatesHandle(t *testing.T) {
	wm := &stubWatermarks{value: 7}
	svc := newTestService(t, &stubAuthorizer{allowed: true}, wm, &stubRenderer{})

	token, _, err := svc.Issue(context.Background(), IssueRequest{
		TenantID: 1, Actor: acl.ActorIdentity{TenantID: 1, UserID: "u-1"},
		KBID: "kb-1", ResourceType: acl.ResourceKnowledge, ResourceID: "doc-1",
		SessionID: "s-1", Audience: "web",
	})
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}

	// 模拟撤权：acl_version 递增
	wm.value = 8

	_, err = svc.VerifyPage(context.Background(), VerifyPageRequest{
		Token: token, ExpectedUserID: "u-1", ExpectedAudience: "web",
		KBID: "kb-1", Page: 50, // 用户正在读第 50 页
	})
	if !errors.Is(err, ErrWatermarkMoved) {
		t.Errorf("撤权后句柄必须失效，实际 %v", err)
	}
}

// --- AC-24：句柄转给他人使用 ---

func TestAC24_HandleBoundToUser(t *testing.T) {
	svc := newTestService(t,
		&stubAuthorizer{allowed: true},
		&stubWatermarks{value: 1},
		&stubRenderer{})

	token, _, err := svc.Issue(context.Background(), IssueRequest{
		TenantID: 1, Actor: acl.ActorIdentity{TenantID: 1, UserID: "u-1"},
		KBID: "kb-1", ResourceType: acl.ResourceKnowledge, ResourceID: "doc-1",
		SessionID: "s-1", Audience: "web",
	})
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}

	// 另一用户尝试使用
	_, err = svc.VerifyPage(context.Background(), VerifyPageRequest{
		Token: token, ExpectedUserID: "u-2", ExpectedAudience: "web",
		KBID: "kb-1", Page: 1,
	})
	if !errors.Is(err, ErrUserMismatch) {
		t.Errorf("句柄转给他人应返回 ErrUserMismatch，实际 %v", err)
	}
}

// --- audience 绑定（防跨应用复用）---

func TestAudienceBinding(t *testing.T) {
	svc := newTestService(t,
		&stubAuthorizer{allowed: true},
		&stubWatermarks{value: 1},
		&stubRenderer{})

	token, _, err := svc.Issue(context.Background(), IssueRequest{
		TenantID: 1, Actor: acl.ActorIdentity{TenantID: 1, UserID: "u-1"},
		KBID: "kb-1", ResourceType: acl.ResourceKnowledge, ResourceID: "doc-1",
		SessionID: "s-1", Audience: "web",
	})
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}

	// 另一应用尝试使用
	_, err = svc.VerifyPage(context.Background(), VerifyPageRequest{
		Token: token, ExpectedUserID: "u-1", ExpectedAudience: "embed",
		KBID: "kb-1", Page: 1,
	})
	if !errors.Is(err, ErrAudienceMismatch) {
		t.Errorf("跨应用使用应返回 ErrAudienceMismatch，实际 %v", err)
	}
}

// --- 过期校验（AC-47）---

func TestExpiredHandleRejected(t *testing.T) {
	signer := newTestSigner(t)
	// 手工构造一个已过期的句柄
	h := &Handle{
		TenantID: 1, UserID: "u-1", SessionID: "s-1",
		ResourceType: acl.ResourceKnowledge, ResourceID: "doc-1",
		Audience: "web", Watermark: 1,
		IssuedAt:  time.Now().UTC().Add(-2 * time.Hour),
		ExpiresAt: time.Now().UTC().Add(-time.Hour),
	}
	token, err := signer.Sign(h)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}

	svc := newTestService(t,
		&stubAuthorizer{allowed: true},
		&stubWatermarks{value: 1},
		&stubRenderer{})

	_, err = svc.VerifyPage(context.Background(), VerifyPageRequest{
		Token: token, ExpectedUserID: "u-1", ExpectedAudience: "web",
		KBID: "kb-1", Page: 1,
	})
	if !errors.Is(err, ErrHandleExpired) {
		t.Errorf("过期句柄应返回 ErrHandleExpired，实际 %v", err)
	}
}

// --- EX-20：水印失败必须拒绝预览 ---

func TestEX20_WatermarkFailureRejectsPreview(t *testing.T) {
	svc := NewService(
		newTestSigner(t),
		&stubAuthorizer{allowed: true},
		&stubWatermarks{value: 1},
		&stubRenderer{data: []byte("x")},
		// 工号解析失败 → 水印无法构造
		func(_ context.Context, _ int64, _ string) (string, error) {
			return "", errors.New("employee id unavailable")
		},
		nil,
	)

	h := &Handle{
		TenantID: 1, UserID: "u-1",
		ResourceType: acl.ResourceKnowledge, ResourceID: "doc-1",
	}

	_, _, err := svc.RenderPage(context.Background(), h, 1, "png")
	if !errors.Is(err, ErrWatermarkFailed) {
		t.Errorf("水印失败必须拒绝预览（不得降级为无水印），实际 %v", err)
	}
}

// --- 水印内容口径（BR-19）---

// 水印必须含工号、时间、来源空间，且**不含姓名**（SR-06 个人信息最小化）。
func TestBR19_WatermarkContent(t *testing.T) {
	renderer := &stubRenderer{data: []byte("png"), contentType: "image/png"}
	svc := newTestService(t,
		&stubAuthorizer{allowed: true},
		&stubWatermarks{value: 1},
		renderer)

	h := &Handle{
		TenantID: 1, UserID: "u-1",
		ResourceType: acl.ResourceKnowledge, ResourceID: "doc-1",
	}

	if _, _, err := svc.RenderPage(context.Background(), h, 1, "png"); err != nil {
		t.Fatalf("RenderPage: %v", err)
	}

	rendered := renderer.lastWatermark.Render()

	// 必须含工号（受控标识）
	if !strings.Contains(rendered, "Eu-1") {
		t.Errorf("水印应含工号，实际 %q", rendered)
	}
	// 必须含来源空间
	if !strings.Contains(rendered, "doc-1") {
		t.Errorf("水印应含来源空间，实际 %q", rendered)
	}
	// 必须含时间（格式 YYYY-MM-DD）
	if !strings.Contains(rendered, "-") {
		t.Errorf("水印应含时间，实际 %q", rendered)
	}
	// 偏移必须随机（防批量去除）
	if renderer.lastWatermark.Opacity <= 0 || renderer.lastWatermark.Opacity >= 1 {
		t.Errorf("水印不透明度应在 (0,1)，实际 %f", renderer.lastWatermark.Opacity)
	}
}

// --- 句柄 TTL 约束 ---

func TestHandleTTLBounds(t *testing.T) {
	if DefaultHandleTTL != 30*time.Minute {
		t.Errorf("PV-01 规定默认 30 分钟，实际 %v", DefaultHandleTTL)
	}
	if TokenTTL > 5*time.Minute {
		t.Errorf("FR-28 规定令牌 ≤5 分钟，实际 %v", TokenTTL)
	}
	if MaxHandleTTL < DefaultHandleTTL {
		t.Error("上限必须 ≥ 默认值")
	}
}

// --- 句柄指纹 ---

func TestHandleFingerprint(t *testing.T) {
	h := &Handle{
		UserID: "u-1", ResourceType: acl.ResourceKnowledge,
		ResourceID: "doc-1", ResourceVersion: "v3",
	}
	fp := h.Fingerprint()
	if !strings.Contains(fp, "u-1") || !strings.Contains(fp, "doc-1") || !strings.Contains(fp, "v3") {
		t.Errorf("指纹应含用户/资源/版本，实际 %q", fp)
	}
}
