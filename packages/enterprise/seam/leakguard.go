//go:build enterprise

package seam

import (
	"context"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/storageurl"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/Tencent/WeKnora/packages/enterprise/acl"
)

// LeakGuardConfig 控制四个文件泄露面的关闭行为。
//
// 四个面（G-10）：
//  1. 无会话 HMAC 签名入口（router/files.go:605+，注释自述
//     "without requiring authentication"）—— 企业模式阻断。
//  2. resource_urls=public 公开直链 —— 企业模式强制 handle 模式，
//     同时覆盖 query 参数与部署级 RESOURCE_URL_MODE=public 默认值。
//  3. 预览端点直出原件 —— 文档级 ACL 复核（ActionView）。
//  4. 引用资源直链 —— 引用句柄按当前用户重新鉴权。
//
// 所有开关在进程启动时由 Bootstrap 的能力校验（capability check）确认生效，
// 不依赖运维手工配置。
type LeakGuardConfig struct {
	// BlockPresigned 阻断无会话 HMAC 签名入口。
	BlockPresigned bool
	// PresignedPaths 需要阻断的路径（精确匹配）。
	PresignedPaths []string
	// ForceHandleMode 强制 storageurl handle 模式（禁用 resource_urls=public）。
	ForceHandleMode bool
	// EnforcePreviewACL 对预览端点做文档级 ACL 复核。
	EnforcePreviewACL bool
	// EnforceFileACL 对 /files 代理做引用句柄重新鉴权。
	EnforceFileACL bool
	// PreviewTemplates 需要 ACL 复核的路由模板（c.FullPath()）。
	PreviewTemplates []string
	// FileProxyPaths 需要引用句柄复核的路径（精确匹配）。
	FileProxyPaths []string
}

// DefaultLeakGuardConfig 是生产默认值：四个面全部关闭。
func DefaultLeakGuardConfig() LeakGuardConfig {
	return LeakGuardConfig{
		BlockPresigned: true,
		PresignedPaths: []string{
			// router/files.go:621-622 —— 注释自述 "no auth required, signature-verified"
			"/api/v1/files/presigned",
			// router/files.go:733 —— 签名 URL 诊断预览（Admin，但仍产出可外发 URL）
			"/api/v1/files/presigned-preview",
		},
		ForceHandleMode:   true,
		EnforcePreviewACL: true,
		PreviewTemplates: []string{
			// routes_knowledge.go:151
			"/api/v1/knowledge/:id/preview",
		},
		EnforceFileACL: true,
		FileProxyPaths: []string{
			// router/files.go:336 —— 租户级存储代理
			"/files",
		},
	}
}

// LeakGuard 关闭四个文件泄露面。
//
// 挂载位置要求（router.go:213 之后）：必须在 middleware.Auth 之后
// （依赖 ctx 中的 types.Caller），且必须在任何路由注册之前
// （gin 在注册时固化中间件链）。
type LeakGuard struct {
	cfg        LeakGuardConfig
	authorizer acl.Authorizer
	catalog    interfaces.ResourceCatalog
	db         *gorm.DB

	presignedSet map[string]struct{}
	previewSet   map[string]struct{}
	fileProxySet map[string]struct{}
}

// NewLeakGuard 构造泄露面守卫。authorizer / db 在 EnforceFileACL 或
// EnforcePreviewACL 开启时不得为 nil。
func NewLeakGuard(
	cfg LeakGuardConfig,
	authorizer acl.Authorizer,
	catalog interfaces.ResourceCatalog,
	db *gorm.DB,
) *LeakGuard {
	g := &LeakGuard{
		cfg:        cfg,
		authorizer: authorizer,
		catalog:    catalog,
		db:         db,
	}
	g.presignedSet = toSet(cfg.PresignedPaths)
	g.previewSet = toSet(cfg.PreviewTemplates)
	g.fileProxySet = toSet(cfg.FileProxyPaths)
	return g
}

func toSet(ss []string) map[string]struct{} {
	m := make(map[string]struct{}, len(ss))
	for _, s := range ss {
		m[s] = struct{}{}
	}
	return m
}

// Handler 返回 gin 中间件。
//
// 行为顺序：
//  1. 强制 handle 模式（关闭 resource_urls=public）
//  2. 注入请求级 ScopeHolder（一次问答的并发检索路共享同一份 scope）
//  3. 阻断无会话 HMAC 签名入口
//  4. 预览端点文档级 ACL 复核
//  5. /files 代理引用句柄重新鉴权
//
// 授权异常一律 503（fail-closed），不得降级放行。
func (g *LeakGuard) Handler() gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()

		// —— 面 2：resource_urls=public 公开直链 ——
		//
		// storageurl.WithForcedHandleMode 是上游自带的机制（embed 通道已在用），
		// 它在 ResolveMode 里优先级最高，同时压制 query 参数与
		// 部署级 RESOURCE_URL_MODE=public 默认值。因此这里零上游改动
		// 即可关闭全部 4 处 resource_urls=public 入口
		// （knowledgebase.go:363 / message.go:174 / embed_channel.go:929 /
		// session/resource_urls.go:53）。
		if g.cfg.ForceHandleMode {
			ctx = storageurl.WithForcedHandleMode(ctx)
		}

		// 请求级 scope 容器：无 IO，可安全地对每个请求调用。
		ctx = WithScopeHolder(ctx)
		c.Request = c.Request.WithContext(ctx)

		path := c.Request.URL.Path

		// —— 面 1：无会话 HMAC 签名入口 ——
		//
		// 该入口凭签名即可取文件字节，签名不绑定用户身份，
		// 因此企业模式下直接阻断，而不是"签名 + 用户身份"改造
		// （后者需要改上游签名生成逻辑，超出侵入预算）。
		if g.cfg.BlockPresigned {
			if _, hit := g.presignedSet[path]; hit {
				logger.Warnf(ctx, "[LeakGuard] blocked presigned access: path=%s ip=%s",
					path, c.ClientIP())
				c.AbortWithStatusJSON(http.StatusForbidden, gin.H{
					"error":  "forbidden",
					"detail": "企业模式下不提供无会话签名文件访问",
				})
				return
			}
		}

		// —— 面 3：预览端点直出原件 ——
		if g.cfg.EnforcePreviewACL {
			if _, hit := g.previewSet[c.FullPath()]; hit {
				if !g.authorizeKnowledge(c, c.Param("id")) {
					return
				}
			}
		}

		// —— 面 4：引用资源直链 ——
		//
		// 引用句柄（resource://<handle> 或物理路径）必须按当前用户重新鉴权：
		// 上游 /files 代理只校验租户归属，不校验文档级 ACL，
		// 因此同租户内无权用户可凭句柄取到文档字节。
		if g.cfg.EnforceFileACL {
			if _, hit := g.fileProxySet[path]; hit {
				if !g.authorizeFileReference(c) {
					return
				}
			}
		}

		c.Next()
	}
}

// authorizeKnowledge 对单个文档做 ACL 复核。
// 返回 false 时响应已写出，调用方必须 return。
func (g *LeakGuard) authorizeKnowledge(c *gin.Context, knowledgeID string) bool {
	if knowledgeID == "" {
		// 无 ID：交给上游返回 400，不在此处判定。
		return true
	}
	ctx := c.Request.Context()

	actor, err := ActorFromContext(ctx)
	if err != nil {
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return false
	}

	kbID, err := g.kbIDOfKnowledge(ctx, actor.TenantID, knowledgeID)
	if err != nil {
		// 查不到 KB 归属：fail-closed，返回 503 而非 403
		// （403 会误导为权限问题，掩盖策略层故障）。
		logger.Errorf(ctx, "[LeakGuard] kb lookup failed: knowledge_id=%s err=%v", knowledgeID, err)
		c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{
			"error":  "authorization_unavailable",
			"detail": "服务暂时不可用，请稍后重试",
		})
		return false
	}

	decision, err := g.authorizer.Authorize(ctx, actor, acl.Resource{
		Type:     acl.ResourceKnowledge,
		ID:       knowledgeID,
		TenantID: actor.TenantID,
		KBID:     kbID,
	}, acl.ActionView)
	if err != nil {
		logger.Errorf(ctx, "[LeakGuard] authorize failed: knowledge_id=%s err=%v", knowledgeID, err)
		c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{
			"error":  "authorization_unavailable",
			"detail": "服务暂时不可用，请稍后重试",
		})
		return false
	}
	if decision == nil || !decision.Allowed {
		// 资源存在但无权：403。资源不存在时上游会 404，
		// 这里不区分两者以避免通过 403 推断存在性。
		c.AbortWithStatusJSON(http.StatusForbidden, gin.H{
			"error":  "forbidden",
			"detail": "无权访问该资源",
		})
		return false
	}
	return true
}

// authorizeFileReference 对 /files 代理的引用句柄重新鉴权。
//
// 判定链：
//  1. file_path 解析不到注册资源 → 不是文档派生内容，交给上游租户校验
//  2. 资源没有任何 knowledge 绑定 → 不是文档内容，放行
//  3. 资源绑定了 ≥1 个文档 → 全部文档都要满足 ActionView（任一拒绝即拒绝）
//
// 为什么"任一拒绝即拒绝"：一个资源可能被多个文档引用（去重后的图片、
// 共享附件）。只要其中一个文档当前用户无权看到，就无法证明这份字节
// 属于他可见的范围，因此 fail-closed。
func (g *LeakGuard) authorizeFileReference(c *gin.Context) bool {
	ctx := c.Request.Context()

	ref := strings.TrimSpace(c.Query("file_path"))
	if ref == "" {
		// 无 file_path：上游会返回 400，不在此处判定。
		return true
	}

	// 主体可识别性校验：authorizeKnowledge 内部会再解析一次，
	// 这里先做一次以保证"无绑定资源"路径也不会漏掉身份校验。
	if _, err := ActorFromContext(ctx); err != nil {
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return false
	}

	if g.catalog == nil || g.db == nil {
		// 守卫配置要求复核但依赖缺失：fail-closed。
		logger.Errorf(ctx, "[LeakGuard] file ACL enforcement without catalog/db; denying")
		c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{
			"error":  "authorization_unavailable",
			"detail": "服务暂时不可用，请稍后重试",
		})
		return false
	}

	_, resource, err := g.catalog.ResolvePath(ctx, ref)
	if err != nil {
		// 解析失败：上游会返回 404，不在此处放大为 503。
		return true
	}
	if resource == nil {
		// 不是注册资源：物理路径，由上游 ValidateStoragePathTenant 校验租户归属。
		// 它不是文档派生内容，不承载文档级 ACL。
		return true
	}

	knowledgeIDs, err := g.knowledgeIDsOfResource(ctx, resource.ID)
	if err != nil {
		logger.Errorf(ctx, "[LeakGuard] binding lookup failed: resource_id=%s err=%v", resource.ID, err)
		c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{
			"error":  "authorization_unavailable",
			"detail": "服务暂时不可用，请稍后重试",
		})
		return false
	}
	if len(knowledgeIDs) == 0 {
		// 无文档绑定：不是文档内容（如用户头像、Agent 图标），放行。
		return true
	}

	for _, kid := range knowledgeIDs {
		if !g.authorizeKnowledge(c, kid) {
			return false
		}
	}
	return true
}

// kbIDOfKnowledge 查询文档所属知识库。
func (g *LeakGuard) kbIDOfKnowledge(ctx context.Context, tenantID int64, knowledgeID string) (string, error) {
	var kbID string
	err := g.db.WithContext(ctx).Raw(
		`SELECT knowledge_base_id FROM knowledges WHERE id = ? AND tenant_id = ? AND deleted_at IS NULL`,
		knowledgeID, tenantID,
	).Scan(&kbID).Error
	if err != nil {
		return "", err
	}
	return kbID, nil
}

// knowledgeIDsOfResource 查询资源绑定的全部文档。
func (g *LeakGuard) knowledgeIDsOfResource(ctx context.Context, resourceID string) ([]string, error) {
	var ids []string
	err := g.db.WithContext(ctx).Raw(
		`SELECT owner_id FROM resource_bindings
		 WHERE resource_id = ? AND owner_type = 'knowledge'`,
		resourceID,
	).Scan(&ids).Error
	if err != nil {
		return nil, err
	}
	return ids, nil
}
