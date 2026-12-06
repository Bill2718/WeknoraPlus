//go:build !enterprise

package container

import "go.uber.org/dig"

// 标准版构建：企业接线全部为空实现，行为与上游基线逐字节一致。
//
// 与上游 sandbox_host_stub.go（//go:build !desktop）是同一模式，
// 上游 BuildContainer 无条件调用同名函数，无需 build tag 判断。

func registerEnterpriseProviders(c *dig.Container) {}

func enterpriseBootstrap() error { return nil }
