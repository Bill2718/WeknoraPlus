//go:build enterprise

package container

import (
	"go.uber.org/dig"

	"github.com/Tencent/WeKnora/packages/enterprise"
)

// registerEnterpriseProviders 注册企业 provider 与装饰器。
//
// 调用点必须紧跟 initRetrieveEngineRegistry 的 Provide：
// dig.Decorate 只对之后发生的解析生效，而 BuildContainer 内的
// Invoke 会立刻解析注册表，装饰晚于 Invoke 会导致部分组件
// 拿到未装饰的注册表（架构师 R-06：静默越权）。
//
// 标准版构建下是空实现（enterprise_hook_std.go），行为与上游基线
// 逐字节一致。
func registerEnterpriseProviders(c *dig.Container) {
	must(enterprise.RegisterProviders(c, enterprise.Options{}))
}

// enterpriseBootstrap 在容器装配末尾执行企业运行时引导：
// 执行企业迁移、校验能力（关闭泄露面）、固化运行时供 router 钩子读取。
//
// 必须在 return container 之前：cmd/server 在 BuildContainer 返回后
// 才 Invoke(router.NewRouter)，router 钩子需要此时 Runtime 已就绪。
func enterpriseBootstrap() error {
	return enterprise.Bootstrap(enterprise.Options{})
}
