//go:build !enterprise

package router

import "github.com/gin-gonic/gin"

// 标准版构建：企业中间件与路由均为空实现，行为与上游基线逐字节一致。

func mountEnterpriseMiddleware(r *gin.Engine) {}

func mountEnterpriseRoutes(v1 *gin.RouterGroup) {}
