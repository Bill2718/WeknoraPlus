//go:build enterprise

package router

import (
	"github.com/gin-gonic/gin"

	"github.com/Tencent/WeKnora/packages/enterprise"
)

// mountEnterpriseMiddleware 挂载企业 ACL 守卫。
//
// 必须挂在 middleware.Auth 之后（依赖 ctx 中的 types.Caller），
// 且必须在任何路由注册之前（gin 在注册时固化中间件链）。
func mountEnterpriseMiddleware(r *gin.Engine) {
	r.Use(enterprise.MountMiddleware())
}

// mountEnterpriseRoutes 挂载企业路由组。
//
// 必须挂在这里而不是函数末尾：
//  1. v1 已挂 apiKeyAuthorizer 门禁，企业路由继承该门禁
//  2. 紧随其后的 assertAPIKeyPoliciesMatchRoutes 会校验企业策略模板
//
// 挂到函数末尾会绕过 API-Key 门禁 —— 这是真实的安全漏洞。
func mountEnterpriseRoutes(v1 *gin.RouterGroup) {
	enterprise.MountRoutes(v1)
}
