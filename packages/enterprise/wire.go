//go:build enterprise

// Package enterprise 是企业发行版的装配根。
//
// 它是唯一被上游 build-tag 钩子（internal/container/enterprise_hook_*.go、
// internal/router/enterprise_hook_*.go）直接 import 的企业包。
// 其余企业包（acl / seam / audit / store）只被本包与彼此引用，
// 上游对它们的内部结构一无所知——这是控制 rebase 冲突面的物理边界。
//
// 为什么 Runtime 用包级单例：router 钩子的签名是
// `mountEnterpriseMiddleware(r *gin.Engine)`，拿不到 DI 上下文。
// 容器钩子在 BuildContainer 末尾（`return container` 之前）执行 Bootstrap，
// 把依赖固化到 Runtime；router 钩子随后在 NewRouter 里读取。
// 时序由 container.go 的插入点保证：cmd/server 在 BuildContainer 返回后
// 才 Invoke(router.NewRouter)。
package enterprise

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/dig"
	"gorm.io/gorm"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/storageurl"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/Tencent/WeKnora/packages/enterprise/acl"
	"github.com/Tencent/WeKnora/packages/enterprise/api"
	"github.com/Tencent/WeKnora/packages/enterprise/audit"
	"github.com/Tencent/WeKnora/packages/enterprise/seam"
	"github.com/Tencent/WeKnora/packages/enterprise/store"
)

// Options 是企业运行时装配参数，由容器钩子提供。
type Options struct {
	// NewStore 构造可见性解析器（store 层）。
	// 为 nil 时引擎退到后置过滤兜底路径（安全，但有 D-01 列出的四项代价）。
	NewStore func(*gorm.DB) acl.VisibilityResolver

	// NewAuditSink 构造审计 sink。为 nil 时不写审计（仅限本地调试）。
	NewAuditSink func(*gorm.DB) audit.Sink

	// LeakGuard 泄露面守卫配置。零值表示全部关闭（生产必须显式传入
	// seam.DefaultLeakGuardConfig()）。
	LeakGuard seam.LeakGuardConfig

	// InternalPaths 允许无 scope 检索的内部路径白名单。
	// 每一条都必须经安全评审。空列表表示不允许任何旁路。
	InternalPaths []seam.InternalPath

	// MaxPostFilterTopK 后置过滤兜底路径的 TopK 上限。
	// 为 0 时使用 acl.MaxPostFilterTopK（200）。
	MaxPostFilterTopK int

	// MaxPushdownIDs 正向下推 ID 列表上限。
	// 为 0 时使用 acl.MaxPushdownIDs（2000）。
	MaxPushdownIDs int

	// StrictCapabilityCheck 为 true 时，能力校验不通过直接 panic，
	// 而不是打 WARN 后继续。生产必须为 true。
	StrictCapabilityCheck bool
}

// Runtime 持有企业运行时依赖。
type Runtime struct {
	Authorizer acl.Authorizer
	Auditor    seam.BypassAuditor
	Injector   seam.ScopeInjector
	Catalog    interfaces.ResourceCatalog
	DB         *gorm.DB
	// Store 是 ACL 数据的唯一写入口（授权变更与可见性解析）。
	Store     store.ACLStore
	LeakGuard seam.LeakGuardConfig
	Options   Options
}

var runtime atomic.Pointer[Runtime]

// SetRuntime 固化运行时依赖。仅由 Bootstrap 调用。
func SetRuntime(rt *Runtime) { runtime.Store(rt) }

// GetRuntime 读取运行时依赖。第二个返回值表示是否已 Bootstrap。
func GetRuntime() (*Runtime, bool) {
	rt := runtime.Load()
	return rt, rt != nil
}

// —— 容器接线 ——

// RegisterProviders 注册企业 provider 与装饰器。
//
// 调用点必须紧跟 initRetrieveEngineRegistry 的 Provide：
// dig.Decorate 只对之后发生的解析生效，而 BuildContainer 内的 Invoke
// 会立刻解析注册表。
func RegisterProviders(c *dig.Container, opts Options) error {
	// 装饰注册表 —— 一次覆盖三条引擎创建路径
	// （env 注册 / DB store 启动加载 / 按需重建，见 D-03）。
	if err := c.Decorate(func(
		r interfaces.RetrieveEngineRegistry,
		db *gorm.DB,
		catalog interfaces.ResourceCatalog,
	) interfaces.RetrieveEngineRegistry {
		return decorateRegistry(r, db, catalog, opts)
	}); err != nil {
		return fmt.Errorf("decorate retrieve engine registry: %w", err)
	}
	return nil
}

// decorateRegistry 构造注册表装饰器。
func decorateRegistry(
	upstream interfaces.RetrieveEngineRegistry,
	db *gorm.DB,
	catalog interfaces.ResourceCatalog,
	opts Options,
) interfaces.RetrieveEngineRegistry {
	rt := buildRuntime(db, catalog, opts)
	SetRuntime(rt)

	wrap := func(svc interfaces.RetrieveEngineService) interfaces.RetrieveEngineService {
		return seam.NewAuthorizingEngine(
			svc, rt.Authorizer, rt.Auditor, opts.MaxPostFilterTopK,
			seam.WithInjector(rt.Injector),
			seam.WithModeConfig(acl.ModeConfig{
				MaxPushdownIDs:    opts.MaxPushdownIDs,
				MaxPostFilterTopK: opts.MaxPostFilterTopK,
			}),
		)
	}
	return seam.NewAuthorizingRegistry(upstream, wrap)
}

// buildRuntime 构造运行时依赖。
func buildRuntime(db *gorm.DB, catalog interfaces.ResourceCatalog, opts Options) *Runtime {
	var sink audit.Sink
	if opts.NewAuditSink != nil {
		sink = opts.NewAuditSink(db)
	}

	var authorizer acl.Authorizer = acl.NewAuthorizer(db, nil)
	// ACL 数据的唯一写入口。授权变更必须经过它，
	// 绕过它直接写 ent_acl_entries 视为缺陷。
	aclStore := store.NewACLStore(db)
	if opts.NewStore != nil {
		// 组合授权判定与可见性解析：引擎对 authorizer 做
		// acl.VisibilityResolver 类型断言以启用正向下推主路径。
		authorizer = seam.NewCompositeAuthorizer(acl.NewAuthorizer(db, nil), opts.NewStore(db))
	}

	rt := &Runtime{
		Authorizer: authorizer,
		Auditor:    newBypassAuditor(sink),
		Catalog:    catalog,
		DB:         db,
		Store:      aclStore,
		LeakGuard:  opts.LeakGuard,
		Options:    opts,
	}
	rt.Injector = seam.NewLazyScopeInjector(authorizer, rt.Auditor, opts.InternalPaths)
	return rt
}

// Bootstrap 企业运行时引导：能力校验。
//
// 必须在 BuildContainer 的 `return container` 之前执行：
// cmd/server 在 BuildContainer 返回后才 Invoke(router.NewRouter)，
// 而 router 钩子读 Runtime。
func Bootstrap(opts Options) error {
	rt, ok := GetRuntime()
	if !ok {
		return fmt.Errorf("enterprise: runtime not initialized; RegisterProviders 未被调用")
	}
	return verifyCapabilities(rt, opts)
}

// verifyCapabilities 启动能力校验：确保关闭的配置在进程启动时即生效，
// 而不是依赖运维手工配置。
//
// 校验项对应 G-10 的四个泄露面：
//  1. 无会话 HMAC 签名入口已阻断
//  2. resource_urls=public 已强制关闭（含部署级 RESOURCE_URL_MODE）
//  3. 预览端点 ACL 复核已开启
//  4. 引用句柄重新鉴权已开启
func verifyCapabilities(rt *Runtime, opts Options) error {
	ctx := context.Background()
	var problems []string

	if !opts.LeakGuard.BlockPresigned {
		problems = append(problems, "无会话 HMAC 签名入口未阻断（LeakGuard.BlockPresigned=false）")
	}
	if !opts.LeakGuard.ForceHandleMode {
		problems = append(problems, "resource_urls=public 未强制关闭（LeakGuard.ForceHandleMode=false）")
	}
	if !opts.LeakGuard.EnforcePreviewACL {
		problems = append(problems, "预览端点 ACL 复核未开启（LeakGuard.EnforcePreviewACL=false）")
	}
	if !opts.LeakGuard.EnforceFileACL {
		problems = append(problems, "引用句柄重新鉴权未开启（LeakGuard.EnforceFileACL=false）")
	}

	// 部署级默认必须是 handle。即便 LeakGuard 会强制压制，
	// 显式 public 仍说明运维意图与安全基线冲突，必须在启动时暴露。
	if raw := strings.TrimSpace(os.Getenv(storageurl.EnvVar)); raw != "" {
		if mode, err := storageurl.ParseMode(raw); err == nil && mode == storageurl.ModePublic {
			problems = append(problems, fmt.Sprintf(
				"%s=%s：部署级默认开启了公开直链，与企业安全基线冲突", storageurl.EnvVar, raw))
		}
	}

	if len(problems) == 0 {
		logger.Infof(ctx, "[Enterprise] 能力校验通过：4/4 文件泄露面已关闭")
		return nil
	}

	msg := "[Enterprise] 能力校验失败：\n  - " + strings.Join(problems, "\n  - ")
	if opts.StrictCapabilityCheck {
		return fmt.Errorf("%s", msg)
	}
	logger.Warnf(ctx, "%s", msg)
	return nil
}

// —— 路由接线 ——

// MountMiddleware 返回企业中间件链。
//
// 必须挂在 middleware.Auth 之后（依赖 ctx 中的 types.Caller），
// 且必须在任何路由注册之前（gin 在注册时固化中间件链）。
func MountMiddleware() gin.HandlerFunc {
	rt, ok := GetRuntime()
	if !ok {
		// 未 Bootstrap：返回一个 fail-closed 的中间件，而不是静默放行。
		// Bootstrap 在容器构建末尾执行，正常时序下不会走到这里；
		// 走到这里说明接线被破坏，必须拒绝而不是放行。
		return func(c *gin.Context) {
			c.AbortWithStatusJSON(503, gin.H{
				"error":  "authorization_unavailable",
				"detail": "企业授权运行时未初始化",
			})
		}
	}
	return seam.NewLeakGuard(rt.LeakGuard, rt.Authorizer, rt.Catalog, rt.DB).Handler()
}

// MountRoutes 挂载企业路由。
//
// 必须挂在 v1 块内、rbacGuards.assertAPIKeyPoliciesMatchRoutes(r) 之前：
//  1. v1 已挂 apiKeyAuthorizer 门禁，企业路由继承该门禁
//  2. rbacGuards 在作用域内，可声明企业路由的 API-Key 策略
//  3. 紧随其后的 assertAPIKeyPoliciesMatchRoutes 会校验企业策略模板
//
// 挂到函数末尾会绕过 API-Key 门禁——这是真实的安全漏洞，不是风格问题。
//
// Runtime 未就绪时（如 Bootstrap 失败）不挂载任何路由，
// 避免暴露半初始化的授权接口。
func MountRoutes(v1 *gin.RouterGroup) {
	rt, ok := GetRuntime()
	if !ok || rt == nil {
		logger.Warnf(context.Background(),
			"[Enterprise] Runtime 未就绪，跳过企业路由挂载")
		return
	}

	h := api.NewHandler(rt.Store, rt.Authorizer, nil)
	h.Register(v1)

	logger.Infof(context.Background(),
		"[Enterprise] 企业 ACL 路由已挂载：/api/v1/enterprise/acl/*")
}

// —— 审计适配 ——

// bypassAuditor 把 seam.BypassAuditor 桥接到 audit.Sink。
type bypassAuditor struct {
	sink audit.Sink
}

func newBypassAuditor(sink audit.Sink) seam.BypassAuditor {
	if sink == nil {
		return nil
	}
	return &bypassAuditor{sink: sink}
}

// AuditBypass 记录内部路径绕过（白名单）。
//
// 内部路径绕过是"授权被显式跳过"，属于必须留痕的高敏事件。
func (a *bypassAuditor) AuditBypass(
	ctx context.Context, reason string, engineType types.RetrieverEngineType,
) {
	_ = a.sink.Append(ctx, audit.Event{
		Action:     audit.ActionInternalBypass,
		Outcome:    "success",
		Reason:     reason,
		Extra:      map[string]any{"engine_type": string(engineType)},
		OccurredAt: time.Now().UTC(),
	})
}

// AuditFiltered 记录被授权过滤掉的命中数。
//
// 关键：只记录计数，不记录被拦截内容的 ID 列表
// （避免"为审计而越权访问内容本身"，见方案 12.1.1）。
func (a *bypassAuditor) AuditFiltered(ctx context.Context, scope *acl.ACLScope, filteredCount int) {
	ev := audit.Event{
		Action:     audit.ActionSearchDenied,
		Outcome:    "denied",
		OccurredAt: time.Now().UTC(),
		Extra:      map[string]any{"filtered_count": filteredCount},
	}
	if scope != nil {
		ev.TenantID = scope.TargetTenantID
		ev.ActorUserID = scope.Actor.UserID
		ev.PolicyVersion = scope.VersionFence
		ev.Reason = scope.Mode.String()
	}
	_ = a.sink.Append(ctx, ev)
}
