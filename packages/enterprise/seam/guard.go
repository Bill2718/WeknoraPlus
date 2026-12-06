//go:build enterprise

package seam

import (
	"context"
	"fmt"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/Tencent/WeKnora/packages/enterprise/acl"
)

// ACLGuard 是企业级授权中间件。
//
// 设计约束（见 docs/最小侵入架构设计.md）：
//   - 不修改上游 internal/middleware/kb_access.go 或 router/rbac.go
//   - 作为独立中间件叠加在现有三轴守卫之后
//   - 遵守上游 access 层约定：不依赖 Gin 做策略决策（决策委托给 acl.Authorizer）
//
// 判定顺序：现有守卫（角色/所有权/KB 访问）→ 本中间件（文档级 ACL）。
// 上游守卫决定"能否进入这个 KB"，本中间件决定"能否访问这个具体文档"。
type ACLGuard struct {
	authorizer acl.Authorizer
	auditor    AccessAuditor
	// resourceParam 是 URL 中资源 ID 的参数名（如 "id"）。
	resourceParam string
	// resourceType 是该路由对应的资源类型。
	resourceType acl.ResourceType
	// action 是该路由要求的动作。
	action acl.Action
}

// AccessAuditor 接收授权拒绝与通过事件。
type AccessAuditor interface {
	Denied(ctx context.Context, actor acl.ActorIdentity, res acl.Resource, action acl.Action, reason string)
}

// GuardOption 配置 ACLGuard。
type GuardOption func(*ACLGuard)

// WithResourceParam 指定 URL 中资源 ID 的参数名。
func WithResourceParam(name string) GuardOption {
	return func(g *ACLGuard) { g.resourceParam = name }
}

// WithResourceType 指定资源类型。
func WithResourceType(t acl.ResourceType) GuardOption {
	return func(g *ACLGuard) { g.resourceType = t }
}

// WithAction 指定要求的动作。
func WithAction(a acl.Action) GuardOption {
	return func(g *ACLGuard) { g.action = a }
}

// NewACLGuard 构造授权中间件。
func NewACLGuard(authorizer acl.Authorizer, auditor AccessAuditor, opts ...GuardOption) *ACLGuard {
	g := &ACLGuard{
		authorizer:    authorizer,
		auditor:       auditor,
		resourceParam: "id",
		resourceType:  acl.ResourceKnowledge,
		action:        acl.ActionView,
	}
	for _, o := range opts {
		o(g)
	}
	return g
}

// Handler 返回 gin 中间件。
//
// 行为：
//   - 无资源 ID（列表类路由）：放行，由业务层用 scope 过滤
//   - 有资源 ID：执行授权判定
//   - 资源不存在：返回 404（隐匿资源，避免通过 403 推断存在性）
//   - 无权限：返回 403 并写审计
//   - 授权异常：返回 503（fail-closed，不得放行）
func (g *ACLGuard) Handler() gin.HandlerFunc {
	return func(c *gin.Context) {
		resourceID := c.Param(g.resourceParam)
		if resourceID == "" {
			// 列表类路由：由业务层通过 ACLScope 过滤。
			c.Next()
			return
		}

		actor, err := actorFromGinContext(c)
		if err != nil {
			// 无法识别主体：fail-closed。
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{
				"error": "unauthorized",
			})
			return
		}

		res := acl.Resource{
			Type:     g.resourceType,
			ID:       resourceID,
			TenantID: actor.TenantID,
			KBID:     c.Param("kb_id"),
		}

		decision, err := g.authorizer.Authorize(c.Request.Context(), actor, res, g.action)
		if err != nil {
			// 策略层不可用：fail-closed，返回 503（EX-01）。
			// 不得降级放行，也不得返回 403（会误导为权限问题）。
			c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{
				"error":  "authorization_unavailable",
				"detail": "服务暂时不可用，请稍后重试",
			})
			return
		}

		if !decision.Allowed {
			if g.auditor != nil {
				g.auditor.Denied(c.Request.Context(), actor, res, g.action, decision.Reason)
			}
			// 资源存在但无权：403。
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{
				"error":  "forbidden",
				"detail": "无权访问该资源",
			})
			return
		}

		// 授权通过：把 scope 注入 context，供下游（检索/预览）使用。
		scope := &acl.ACLScope{
			Actor:          actor,
			TargetTenantID: actor.TenantID,
			PolicyState:    acl.PolicyStateEnforcing,
		}
		c.Request = c.Request.WithContext(WithScope(c.Request.Context(), scope))
		c.Next()
	}
}

// actorFromGinContext 从上游 context 派生 ACL 主体。
//
// 复用 ActorFromContext（与 access 层约定一致），不重复实现身份解析。
func actorFromGinContext(c *gin.Context) (acl.ActorIdentity, error) {
	return ActorFromContext(c.Request.Context())
}

// LegacyScopeInjector 在检索编排入口注入 ACLScope。
//
// Deprecated：设计文档 §3.4 已把 ScopeInjector 升级为接口（见 scope.go），
// 并由 AuthorizingEngine 在 Retrieve 内惰性解析（D-02）。本函数保留仅为
// 兼容既有调用方，新代码请用 NewLazyScopeInjector + WithInjector。
func LegacyScopeInjector(
	authorizer acl.Authorizer,
) func(ctx context.Context, actor acl.ActorIdentity, req acl.ScopeRequest) (context.Context, error) {
	return func(ctx context.Context, actor acl.ActorIdentity, req acl.ScopeRequest) (context.Context, error) {
		scope, err := authorizer.CompileScope(ctx, actor, req)
		if err != nil {
			// scope 编译失败：调用方须终止请求（fail-closed）。
			return ctx, fmt.Errorf("compile acl scope: %w", err)
		}
		return WithScope(ctx, scope), nil
	}
}
