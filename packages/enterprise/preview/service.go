//go:build enterprise

// Package preview 实现二期安全预览。
//
// 设计要点（见 docs/企业级权限管理升级方案.md 6.6 / PV-01~PV-08）：
//   - 预览会话句柄绑定 session + user + doc + version + audience + 授权水位
//   - 页级请求只校验句柄有效性与当前授权水位，不重走完整 Authorize
//     （200 页 PDF 逐页阅读时每页一次授权决策会成为性能瓶颈）
//   - 撤权失效由 authz_watermark 保证（≤5 秒），不靠缩短句柄有效期
//   - 服务端渲染产物，不暴露原件字节（PV-02）
//   - 水印渲染失败即拒绝预览（EX-20），不得降级为无水印
package preview

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/packages/enterprise/acl"
)

// 句柄有效期。PV-01 规定 30 分钟（可配置）。
//
// 为什么不是 2 分钟：200 页 PDF 逐页阅读必然超过 2 分钟，
// 每页重走完整授权会成为性能瓶颈。安全目标（撤权 ≤5 秒）
// 由 authz_watermark 保证，无需靠缩短句柄实现。
const (
	// DefaultHandleTTL 是预览会话句柄默认有效期。
	DefaultHandleTTL = 30 * time.Minute
	// MaxHandleTTL 是可配置上限。
	MaxHandleTTL = 2 * time.Hour
	// TokenTTL 是短期令牌有效期（用于换取会话句柄）。
	TokenTTL = 5 * time.Minute
)

// 错误定义。
var (
	// ErrHandleExpired 句柄已过期。
	ErrHandleExpired = errors.New("preview: handle expired")
	// ErrHandleInvalid 句柄格式非法或签名不匹配。
	ErrHandleInvalid = errors.New("preview: handle invalid")
	// ErrWatermarkMoved 授权水位已变更（撤权或版本切换）。
	ErrWatermarkMoved = errors.New("preview: authorization watermark moved")
	// ErrUserMismatch 句柄被转给他人使用（AC-24）。
	ErrUserMismatch = errors.New("preview: user mismatch")
	// ErrAudienceMismatch 句柄被跨应用使用（PV-01 audience 绑定）。
	ErrAudienceMismatch = errors.New("preview: audience mismatch")
	// ErrWatermarkFailed 水印渲染失败（EX-20：必须拒绝预览）。
	ErrWatermarkFailed = errors.New("preview: watermark rendering failed")
	// ErrNotAuthorized 无预览权限。
	ErrNotAuthorized = errors.New("preview: not authorized")
)

// Handle 是预览会话句柄的载荷。
//
// 绑定六要素（PV-01）：会话 + 用户 + 文档 + 版本 + audience + 授权水位。
type Handle struct {
	// TenantID 租户。
	TenantID int64
	// UserID 用户（AC-24：转给他人使用返回 401）。
	UserID string
	// SessionID 会话。
	SessionID string
	// ResourceType 资源类型。
	ResourceType acl.ResourceType
	// ResourceID 资源 ID。
	ResourceID string
	// ResourceVersion 资源版本（版本切换后旧句柄失效）。
	ResourceVersion string
	// Audience 应用标识（防止跨应用复用）。
	Audience string
	// Watermark 授权水位（acl_version）。
	//
	// 撤权后 acl_version 递增，句柄立即失效（≤5 秒，G-06）。
	Watermark uint64
	// IssuedAt 签发时刻。
	IssuedAt time.Time
	// ExpiresAt 过期时刻。
	ExpiresAt time.Time
}

// IsExpired 报告句柄是否已过期。
func (h *Handle) IsExpired(now time.Time) bool { return now.After(h.ExpiresAt) }

// Fingerprint 返回句柄的唯一指纹（用于审计与撤销）。
func (h *Handle) Fingerprint() string {
	return fmt.Sprintf("%s:%s:%s:%s",
		h.UserID, h.ResourceType, h.ResourceID, h.ResourceVersion)
}

// WatermarkSpec 是动态水印规格。
//
// 内容口径（BR-19 已统一为 PV-03）：
// 工号或受控用户标识 + 时间 + 来源空间。
// **不含姓名** —— SR-06 要求个人信息最小化，姓名属个人信息，
// 工号已足够归责。
type WatermarkSpec struct {
	// EmployeeID 工号或受控用户标识。
	EmployeeID string
	// Timestamp 水印时间。
	Timestamp time.Time
	// SourceSpace 来源空间（知识库或租户标识）。
	SourceSpace string
	// OffsetX / OffsetY 随机偏移（防批量去除）。
	OffsetX int
	OffsetY int
	// Opacity 不透明度。
	Opacity float64
}

// Render 渲染水印文本。
func (w *WatermarkSpec) Render() string {
	return fmt.Sprintf("%s  %s  %s",
		w.EmployeeID,
		w.Timestamp.Format("2006-01-02 15:04:05"),
		w.SourceSpace,
	)
}

// Signer 负责句柄的签名与校验。
type Signer struct {
	// secret 是 HMAC 密钥（从环境变量注入，不硬编码）。
	secret []byte
}

// NewSigner 构造签名器。secret 为空时返回错误（禁止无签名运行）。
func NewSigner(secret []byte) (*Signer, error) {
	if len(secret) < 32 {
		return nil, errors.New("preview: signer secret must be at least 32 bytes")
	}
	return &Signer{secret: secret}, nil
}

// Sign 签名句柄，返回 token 字符串。
//
// 格式：base64(payload) + "." + base64(hmac)
// 不使用 JWT：避免引入额外依赖，且句柄无需跨服务解析。
func (s *Signer) Sign(h *Handle) (string, error) {
	payload := encodePayload(h)
	mac := hmac.New(sha256.New, s.secret)
	mac.Write([]byte(payload))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return payload + "." + sig, nil
}

// Verify 校验并解析句柄。
//
// 校验顺序：格式 → 签名 → 过期 → 用户 → audience。
// 签名用 hmac.Equal 做常量时间比较（防时序攻击）。
func (s *Signer) Verify(token string) (*Handle, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 2 {
		return nil, ErrHandleInvalid
	}

	payload, sig := parts[0], parts[1]

	mac := hmac.New(sha256.New, s.secret)
	mac.Write([]byte(payload))
	expected := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))

	// 常量时间比较，防时序攻击。
	if !hmac.Equal([]byte(sig), []byte(expected)) {
		return nil, ErrHandleInvalid
	}

	h, err := decodePayload(payload)
	if err != nil {
		return nil, ErrHandleInvalid
	}
	return h, nil
}

// encodePayload 把句柄编码为紧凑字符串。
func encodePayload(h *Handle) string {
	fields := []string{
		strconv.FormatInt(h.TenantID, 10),
		h.UserID,
		h.SessionID,
		string(h.ResourceType),
		h.ResourceID,
		h.ResourceVersion,
		h.Audience,
		strconv.FormatUint(h.Watermark, 10),
		strconv.FormatInt(h.IssuedAt.Unix(), 10),
		strconv.FormatInt(h.ExpiresAt.Unix(), 10),
	}
	return base64.RawURLEncoding.EncodeToString([]byte(strings.Join(fields, "\x1f")))
}

// decodePayload 解码句柄。
func decodePayload(payload string) (*Handle, error) {
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return nil, err
	}
	fields := strings.Split(string(raw), "\x1f")
	if len(fields) != 10 {
		return nil, ErrHandleInvalid
	}

	tenantID, err := strconv.ParseInt(fields[0], 10, 64)
	if err != nil {
		return nil, err
	}
	watermark, err := strconv.ParseUint(fields[7], 10, 64)
	if err != nil {
		return nil, err
	}
	issuedAt, err := strconv.ParseInt(fields[8], 10, 64)
	if err != nil {
		return nil, err
	}
	expiresAt, err := strconv.ParseInt(fields[9], 10, 64)
	if err != nil {
		return nil, err
	}

	return &Handle{
		TenantID:        tenantID,
		UserID:          fields[1],
		SessionID:       fields[2],
		ResourceType:    acl.ResourceType(fields[3]),
		ResourceID:      fields[4],
		ResourceVersion: fields[5],
		Audience:        fields[6],
		Watermark:       watermark,
		IssuedAt:        time.Unix(issuedAt, 0).UTC(),
		ExpiresAt:       time.Unix(expiresAt, 0).UTC(),
	}, nil
}

// WatermarkReader 读取当前授权水位。
//
// 每次页级请求都调用，用于检测撤权。
// 成本极低（一次版本号读取），但保证撤权实时生效。
type WatermarkReader interface {
	// CurrentWatermark 返回资源当前的授权水位。
	CurrentWatermark(ctx context.Context, tenantID int64, kbID, resourceID string) (uint64, error)
}

// Renderer 渲染预览页（服务端渲染，不暴露原件）。
type Renderer interface {
	// RenderPage 渲染指定页，返回带水印的图像或受控文本。
	//
	// 关键（PV-02）：响应不得包含原始文件字节。
	RenderPage(ctx context.Context, req RenderRequest) ([]byte, string, error)
}

// RenderRequest 是渲染请求。
type RenderRequest struct {
	// ResourceType 资源类型。
	ResourceType acl.ResourceType
	// ResourceID 资源 ID。
	ResourceID string
	// ResourceVersion 资源版本。
	ResourceVersion string
	// Page 页码（从 1 开始）。
	Page int
	// Watermark 水印规格。
	Watermark WatermarkSpec
	// Format 输出格式（png / text）。
	Format string
}

// Service 是预览服务接口。
type Service interface {
	// Issue 签发预览会话句柄。
	//
	// 签发时执行一次完整 Authorize（低频，可接受）。
	Issue(ctx context.Context, req IssueRequest) (string, *Handle, error)

	// VerifyPage 校验页级请求。
	//
	// 只校验句柄有效性与当前授权水位，不重走完整 Authorize。
	// 这是性能关键：200 页 PDF 逐页阅读时每页一次授权决策不可接受。
	VerifyPage(ctx context.Context, req VerifyPageRequest) (*Handle, error)

	// RenderPage 渲染带水印的预览页。
	//
	// 水印渲染失败即拒绝（EX-20），不得降级为无水印预览。
	RenderPage(ctx context.Context, handle *Handle, page int, format string) ([]byte, string, error)

	// BuildWatermark 构造水印规格。
	BuildWatermark(ctx context.Context, handle *Handle) (*WatermarkSpec, error)
}

// IssueRequest 是签发请求。
type IssueRequest struct {
	TenantID        int64
	Actor           acl.ActorIdentity
	KBID            string
	ResourceType    acl.ResourceType
	ResourceID      string
	ResourceVersion string
	SessionID       string
	Audience        string
	TTL             time.Duration
}

// VerifyPageRequest 是页级校验请求。
type VerifyPageRequest struct {
	// Token 句柄。
	Token string
	// ExpectedUserID 当前登录用户（AC-24：转给他人使用返回 401）。
	ExpectedUserID string
	// ExpectedAudience 当前应用标识。
	ExpectedAudience string
	// KBID 资源所属知识库。
	KBID string
	// Page 页码。
	Page int
}

// service 是默认实现。
type service struct {
	signer     *Signer
	authorizer acl.Authorizer
	watermarks WatermarkReader
	renderer   Renderer
	// employeeIDOf 把用户 ID 映射为工号或受控标识（水印用）。
	employeeIDOf func(ctx context.Context, tenantID int64, userID string) (string, error)
	// sourceSpaceOf 把知识库映射为来源空间标识。
	sourceSpaceOf func(ctx context.Context, tenantID int64, kbID string) string
	now           func() time.Time
}

// NewService 构造预览服务。
func NewService(
	signer *Signer,
	authorizer acl.Authorizer,
	watermarks WatermarkReader,
	renderer Renderer,
	employeeIDOf func(ctx context.Context, tenantID int64, userID string) (string, error),
	sourceSpaceOf func(ctx context.Context, tenantID int64, kbID string) string,
) Service {
	return &service{
		signer:        signer,
		authorizer:    authorizer,
		watermarks:    watermarks,
		renderer:      renderer,
		employeeIDOf:  employeeIDOf,
		sourceSpaceOf: sourceSpaceOf,
		now:           func() time.Time { return time.Now().UTC() },
	}
}

// Issue 签发预览会话句柄。
func (s *service) Issue(ctx context.Context, req IssueRequest) (string, *Handle, error) {
	// 签发时执行一次完整授权判定。
	res := acl.Resource{
		Type:     req.ResourceType,
		ID:       req.ResourceID,
		TenantID: req.TenantID,
		KBID:     req.KBID,
	}
	decision, err := s.authorizer.Authorize(ctx, req.Actor, res, acl.ActionView)
	if err != nil {
		// 授权异常 fail-closed。
		return "", nil, fmt.Errorf("%w: %v", ErrNotAuthorized, err)
	}
	if decision == nil || !decision.Allowed {
		return "", nil, ErrNotAuthorized
	}

	// 读取当前授权水位。
	watermark, err := s.watermarks.CurrentWatermark(ctx, req.TenantID, req.KBID, req.ResourceID)
	if err != nil {
		return "", nil, fmt.Errorf("read watermark: %w", err)
	}

	ttl := req.TTL
	if ttl <= 0 {
		ttl = DefaultHandleTTL
	}
	if ttl > MaxHandleTTL {
		ttl = MaxHandleTTL
	}

	now := s.now()
	h := &Handle{
		TenantID:        req.TenantID,
		UserID:          req.Actor.UserID,
		SessionID:       req.SessionID,
		ResourceType:    req.ResourceType,
		ResourceID:      req.ResourceID,
		ResourceVersion: req.ResourceVersion,
		Audience:        req.Audience,
		Watermark:       watermark,
		IssuedAt:        now,
		ExpiresAt:       now.Add(ttl),
	}

	token, err := s.signer.Sign(h)
	if err != nil {
		return "", nil, fmt.Errorf("sign handle: %w", err)
	}
	return token, h, nil
}

// VerifyPage 校验页级请求。
//
// 关键：只校验句柄与授权水位，不重走完整 Authorize。
// 授权水位校验成本极低（一次版本号读取），
// 但能保证撤权实时生效（G-06 ≤5 秒）。
func (s *service) VerifyPage(ctx context.Context, req VerifyPageRequest) (*Handle, error) {
	h, err := s.signer.Verify(req.Token)
	if err != nil {
		return nil, err
	}

	// 过期校验（不静默续期）。
	if h.IsExpired(s.now()) {
		return nil, ErrHandleExpired
	}

	// 用户绑定校验（AC-24：转给他人使用返回 401）。
	if h.UserID != req.ExpectedUserID {
		return nil, ErrUserMismatch
	}

	// audience 绑定校验（防止跨应用复用）。
	if h.Audience != req.ExpectedAudience {
		return nil, ErrAudienceMismatch
	}

	// 授权水位校验：撤权后 acl_version 递增，句柄立即失效。
	current, err := s.watermarks.CurrentWatermark(ctx, h.TenantID, req.KBID, h.ResourceID)
	if err != nil {
		// 读不到水位时 fail-closed。
		return nil, fmt.Errorf("read watermark: %w", err)
	}
	if current != h.Watermark {
		return nil, fmt.Errorf("%w: %d -> %d", ErrWatermarkMoved, h.Watermark, current)
	}

	return h, nil
}

// BuildWatermark 构造水印规格。
func (s *service) BuildWatermark(ctx context.Context, h *Handle) (*WatermarkSpec, error) {
	employeeID := h.UserID
	if s.employeeIDOf != nil {
		id, err := s.employeeIDOf(ctx, h.TenantID, h.UserID)
		if err != nil {
			// 水印依赖工号，读取失败即拒绝（EX-20：不得降级为无水印）。
			return nil, fmt.Errorf("%w: resolve employee id: %v", ErrWatermarkFailed, err)
		}
		if id != "" {
			employeeID = id
		}
	}

	sourceSpace := h.ResourceID
	if s.sourceSpaceOf != nil {
		if sp := s.sourceSpaceOf(ctx, h.TenantID, h.ResourceID); sp != "" {
			sourceSpace = sp
		}
	}

	// 随机偏移（防批量去除水印）。
	offsetX, offsetY, err := randomOffset()
	if err != nil {
		return nil, fmt.Errorf("%w: random offset: %v", ErrWatermarkFailed, err)
	}

	return &WatermarkSpec{
		EmployeeID:  employeeID,
		Timestamp:   s.now(),
		SourceSpace: sourceSpace,
		OffsetX:     offsetX,
		OffsetY:     offsetY,
		Opacity:     0.35,
	}, nil
}

// RenderPage 渲染带水印的预览页。
//
// 关键（EX-20 / SR-01）：水印渲染失败即拒绝预览，
// 不得降级为无水印预览。水印是归责依据。
func (s *service) RenderPage(
	ctx context.Context, h *Handle, page int, format string,
) ([]byte, string, error) {
	if s.renderer == nil {
		return nil, "", errors.New("preview: renderer not configured")
	}

	spec, err := s.BuildWatermark(ctx, h)
	if err != nil {
		// 水印构造失败 → 拒绝预览。
		return nil, "", err
	}

	data, contentType, err := s.renderer.RenderPage(ctx, RenderRequest{
		ResourceType:    h.ResourceType,
		ResourceID:      h.ResourceID,
		ResourceVersion: h.ResourceVersion,
		Page:            page,
		Watermark:       *spec,
		Format:          format,
	})
	if err != nil {
		return nil, "", fmt.Errorf("render page: %w", err)
	}

	return data, contentType, nil
}

// randomOffset 生成随机水印偏移。
func randomOffset() (int, int, error) {
	var b [2]byte
	if _, err := rand.Read(b[:]); err != nil {
		return 0, 0, err
	}
	// 偏移范围 0-63 像素。
	return int(b[0] % 64), int(b[1] % 64), nil
}
