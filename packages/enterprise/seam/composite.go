//go:build enterprise

package seam

import "github.com/Tencent/WeKnora/packages/enterprise/acl"

// CompositeAuthorizer 把授权判定与可见性解析组合成一个对象。
//
// 为什么需要它：seam 的 AuthorizingEngine 对 authorizer 做
// `e.authorizer.(acl.VisibilityResolver)` 类型断言（正向下推主路径），
// 而 pgAuthorizer 只实现 acl.Authorizer，可见性解析在 store 层。
// 组合器让一个对象同时满足两个接口，引擎无需知道二者是分离的。
//
// 嵌入两个接口而非手写转发：任一侧接口增删方法时，编译期就会暴露，
// 而不是运行时断言静默失败退到后置过滤。
type CompositeAuthorizer struct {
	acl.Authorizer
	acl.VisibilityResolver
}

// NewCompositeAuthorizer 构造组合授权器。
//
// vis 为 nil 时返回的组合器不满足 acl.VisibilityResolver，
// 引擎会退到后置过滤兜底路径（安全，只是有 D-01 列出的四项代价）。
func NewCompositeAuthorizer(auth acl.Authorizer, vis acl.VisibilityResolver) *CompositeAuthorizer {
	return &CompositeAuthorizer{Authorizer: auth, VisibilityResolver: vis}
}

// 编译期断言：组合器必须同时满足两个接口。
var (
	_ acl.Authorizer         = (*CompositeAuthorizer)(nil)
	_ acl.VisibilityResolver = (*CompositeAuthorizer)(nil)
)
