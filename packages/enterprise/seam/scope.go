//go:build enterprise

package seam

import (
	"context"
	"sync"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/packages/enterprise/acl"
)

// scopeHolderKey 是 *ScopeHolder 在 context 中的私有键。
type scopeHolderKey struct{}

// ScopeHolder 是请求级 scope 容器。
//
// 为什么需要它：一次问答会并发触发多次 Retrieve（关键词路 + 向量路 +
// 图谱路 + 上下文扩展）。若每次都重编译 scope，10 万文档库下每次检索
// 要跑 4 次授权 SQL。holder 用 sync.Once 保证同一请求只编译一次，
// 且并发分支共享同一份不可变快照。
//
// 为什么不用进程级缓存：上游 access/README.md 明确 "The resolver is
// not a process-wide cache"，且撤权时延要求 ≤ 5s（FR-13）。
// 进程级缓存会把撤权生效时间拉长到缓存 TTL，直接违反该约束。
type ScopeHolder struct {
	scopeOnce sync.Once
	scope     *acl.ACLScope
	scopeErr  error

	visOnce sync.Once
	vis     *acl.Visibility
	visErr  error
}

// WithScopeHolder 把 holder 放进 ctx。它不做任何 IO，可以安全地在
// 中间件里对每个请求调用。
func WithScopeHolder(ctx context.Context) context.Context {
	return context.WithValue(ctx, scopeHolderKey{}, &ScopeHolder{})
}

// ScopeHolderFromContext 取出 holder。第二个返回值表示是否存在。
func ScopeHolderFromContext(ctx context.Context) (*ScopeHolder, bool) {
	h, ok := ctx.Value(scopeHolderKey{}).(*ScopeHolder)
	return h, ok
}

// Scope 返回（或编译）当前请求的 scope。同一请求内只编译一次。
//
// compile 在 sync.Once 内执行，因此并发分支共享同一份不可变快照，
// 且编译失败也会被记住——避免并发分支重复打授权 SQL。
func (h *ScopeHolder) Scope(compile func() (*acl.ACLScope, error)) (*acl.ACLScope, error) {
	h.scopeOnce.Do(func() { h.scope, h.scopeErr = compile() })
	return h.scope, h.scopeErr
}

// Visibility 返回（或解析）当前请求的可见性。同一请求内只解析一次。
func (h *ScopeHolder) Visibility(resolve func() (*acl.Visibility, error)) (*acl.Visibility, error) {
	h.visOnce.Do(func() { h.vis, h.visErr = resolve() })
	return h.vis, h.visErr
}

// InternalPath 声明一条合法的无 scope 检索路径。
type InternalPath struct {
	// Name 是人工可读标识，写入审计。
	Name string
	// Match 判断当前 ctx 是否属于该路径。
	Match func(ctx context.Context) bool
}

// ScopeInjector 负责把授权范围注入请求链路。
type ScopeInjector interface {
	// Inject 在请求入口把 holder 放进 ctx。无 IO，无副作用。
	Inject(ctx context.Context) context.Context

	// Resolve 取得（或编译）当前请求的 scope。
	//   - ctx 中已有 scope（WithScope）：直接返回，不再编译
	//   - ctx 中有 holder：走 sync.Once，同一请求只编译一次
	//   - ctx 中无 holder（worker / 定时任务）：每次编译，但仍必须 fail-closed
	//   - ctx 中无 caller 身份：返回 acl.ErrMissingCaller，
	//     除非命中 InternalPaths 白名单
	Resolve(ctx context.Context, req acl.ScopeRequest) (*acl.ACLScope, error)
}

// LazyScopeInjector 是 ScopeInjector 的默认实现。
type LazyScopeInjector struct {
	authorizer acl.Authorizer
	auditor    BypassAuditor
	internal   []InternalPath
	// engineType 仅用于内部路径绕过审计。
	engineType types.RetrieverEngineType
}

// NewLazyScopeInjector 构造注入器。
func NewLazyScopeInjector(
	authorizer acl.Authorizer,
	auditor BypassAuditor,
	internal []InternalPath,
) *LazyScopeInjector {
	return &LazyScopeInjector{
		authorizer: authorizer,
		auditor:    auditor,
		internal:   internal,
	}
}

// WithEngineType 设置内部路径审计使用的引擎类型标识。
func (i *LazyScopeInjector) WithEngineType(t types.RetrieverEngineType) *LazyScopeInjector {
	i.engineType = t
	return i
}

// Inject 在请求入口把 holder 放进 ctx。无 IO，无副作用。
func (i *LazyScopeInjector) Inject(ctx context.Context) context.Context {
	return WithScopeHolder(ctx)
}

// Resolve 取得（或编译）当前请求的 scope。
func (i *LazyScopeInjector) Resolve(ctx context.Context, req acl.ScopeRequest) (*acl.ACLScope, error) {
	// ctx 中已有 scope（上游/测试显式注入）：直接返回，不再编译。
	if scope, ok := ScopeFromContext(ctx); ok && scope != nil {
		return scope, nil
	}

	if holder, ok := ScopeHolderFromContext(ctx); ok {
		return holder.Scope(func() (*acl.ACLScope, error) { return i.compile(ctx, req) })
	}
	return i.compile(ctx, req)
}

// compile 是真正的编译逻辑。
//
// 无 caller 身份时只有命中白名单才放行，且必须写审计（IA-06）。
// 编译失败一律返回 error，由调用方 fail-closed。
func (i *LazyScopeInjector) compile(ctx context.Context, req acl.ScopeRequest) (*acl.ACLScope, error) {
	actor, err := ActorFromContext(ctx)
	if err != nil {
		if path, ok := i.isInternalPath(ctx); ok {
			if i.auditor != nil {
				i.auditor.AuditBypass(ctx, path.Name, i.engineType)
			}
			// 内部路径返回一个显式标记的观察态 scope：
			// 既让引擎透传（不拦截），又让"这是绕过"在链路上可见。
			return &acl.ACLScope{
				PolicyState: acl.PolicyStateObserving,
				Mode:        acl.ScopeModeAll,
			}, nil
		}
		return nil, err
	}

	scope, err := i.authorizer.CompileScope(ctx, actor, req)
	if err != nil {
		return nil, err
	}
	if scope == nil {
		// 编译器返回 nil scope 是实现缺陷，按 fail-closed 处理。
		return nil, acl.ErrScopeUnresolved
	}
	return scope, nil
}

// isInternalPath 判断 ctx 是否属于已评审的内部路径。
func (i *LazyScopeInjector) isInternalPath(ctx context.Context) (InternalPath, bool) {
	for _, p := range i.internal {
		if p.Match != nil && p.Match(ctx) {
			return p, true
		}
	}
	return InternalPath{}, false
}

// ActorFromContext 从上游 context 派生 ACL 主体。
//
// 复用上游 types.CallerFromContext（与 access 层约定一致），不重复实现
// 身份解析。上游 Caller 是值类型（非指针），且 TenantID 为 uint64。
//
// 无法识别主体时返回错误，由调用方 fail-closed。
func ActorFromContext(ctx context.Context) (acl.ActorIdentity, error) {
	caller := types.CallerFromContext(ctx)
	if caller.UserID == "" {
		return acl.ActorIdentity{}, acl.ErrMissingCaller
	}
	return acl.ActorIdentity{
		TenantID:      int64(caller.TenantID),
		UserID:        caller.UserID,
		IsSystemAdmin: false, // 系统管理员不自动获得文档内容访问权（PR-05）
	}, nil
}
