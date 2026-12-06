//go:build enterprise

package seam

import (
	"context"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// AuthorizingRegistry 装饰上游 RetrieveEngineRegistry。
//
// 为什么装饰注册表而不是 EngineFactory（D-03）：引擎有三条创建路径，
// 只有第三条经过 EngineFactory：
//
//  1. env 注册：initRetrieveEngineRegistry 内 registry.Register(...)
//  2. DB store 启动加载：loadDBStoresIntoRegistry → RegisterWithStoreID
//  3. 按需重建：registry.GetOrLoadByStoreID → engineFactory
//
// 装饰注册表一次覆盖全部三条。
//
// 注意：本类型必须同时实现 interfaces.StoreRegistry，否则
// container.go 的 StoreRegistry provider 会失败（VP-2 已证实
// 嵌入 RetrieveEngineRegistry 不会自动获得 StoreRegistry 的方法）。
type AuthorizingRegistry struct {
	// 嵌入上游接口，未覆盖的方法自动委托。
	interfaces.RetrieveEngineRegistry

	wrap func(interfaces.RetrieveEngineService) interfaces.RetrieveEngineService
}

// NewAuthorizingRegistry 构造注册表装饰器。
func NewAuthorizingRegistry(
	upstream interfaces.RetrieveEngineRegistry,
	wrap func(interfaces.RetrieveEngineService) interfaces.RetrieveEngineService,
) *AuthorizingRegistry {
	return &AuthorizingRegistry{
		RetrieveEngineRegistry: upstream,
		wrap:                   wrap,
	}
}

// —— interfaces.RetrieveEngineRegistry ——

// Register 注册引擎服务（路径 1：env 注册）。
func (r *AuthorizingRegistry) Register(svc interfaces.RetrieveEngineService) error {
	return r.RetrieveEngineRegistry.Register(wrapIdempotent(svc, r.wrap))
}

// GetRetrieveEngineService 按引擎类型取服务。
func (r *AuthorizingRegistry) GetRetrieveEngineService(
	t types.RetrieverEngineType,
) (interfaces.RetrieveEngineService, error) {
	svc, err := r.RetrieveEngineRegistry.GetRetrieveEngineService(t)
	if err != nil {
		return nil, err
	}
	return wrapIdempotent(svc, r.wrap), nil
}

// GetAllRetrieveEngineServices 取全部服务。
func (r *AuthorizingRegistry) GetAllRetrieveEngineServices() []interfaces.RetrieveEngineService {
	all := r.RetrieveEngineRegistry.GetAllRetrieveEngineServices()
	out := make([]interfaces.RetrieveEngineService, 0, len(all))
	for _, svc := range all {
		out = append(out, wrapIdempotent(svc, r.wrap))
	}
	return out
}

// GetByStoreID 按 VectorStore ID 取服务。
//
// 该方法同时属于 RetrieveEngineRegistry 与 StoreRegistry，
// 覆盖一次即满足两个接口。
func (r *AuthorizingRegistry) GetByStoreID(storeID string) (interfaces.RetrieveEngineService, error) {
	svc, err := r.RetrieveEngineRegistry.GetByStoreID(storeID)
	if err != nil {
		return nil, err
	}
	return wrapIdempotent(svc, r.wrap), nil
}

// GetOrLoadByStoreID 取或按需重建服务（路径 3）。
func (r *AuthorizingRegistry) GetOrLoadByStoreID(
	ctx context.Context, tenantID uint64, storeID string,
) (interfaces.RetrieveEngineService, error) {
	svc, err := r.RetrieveEngineRegistry.GetOrLoadByStoreID(ctx, tenantID, storeID)
	if err != nil {
		return nil, err
	}
	return wrapIdempotent(svc, r.wrap), nil
}

// —— interfaces.StoreRegistry ——
//
// 必须显式实现：VP-2 已证实嵌入 interfaces.RetrieveEngineRegistry
// 不会自动获得 StoreRegistry 的方法，编译期断言会暴露缺失。

// RegisterWithStoreID 按 VectorStore ID 注册引擎（路径 2：DB store 启动加载）。
func (r *AuthorizingRegistry) RegisterWithStoreID(
	storeID string, svc interfaces.RetrieveEngineService,
) {
	if sr, ok := r.RetrieveEngineRegistry.(interfaces.StoreRegistry); ok {
		sr.RegisterWithStoreID(storeID, wrapIdempotent(svc, r.wrap))
	}
}

// UnregisterByStoreID 按 VectorStore ID 注销引擎（幂等）。
func (r *AuthorizingRegistry) UnregisterByStoreID(storeID string) {
	if sr, ok := r.RetrieveEngineRegistry.(interfaces.StoreRegistry); ok {
		sr.UnregisterByStoreID(storeID)
	}
}

// 编译期断言：装饰器必须同时满足两个接口。
// 这是 VP-2 发现的实现陷阱的永久防线——若将来上游给
// StoreRegistry 加方法而企业装饰器未跟进，这里会编译失败，
// 而不是等到启动时 container.go 的接口断言才 panic。
var (
	_ interfaces.RetrieveEngineRegistry = (*AuthorizingRegistry)(nil)
	_ interfaces.StoreRegistry          = (*AuthorizingRegistry)(nil)
)

// wrapIdempotent 保证同一引擎不会被重复包装。
//
// GetOrLoadByStoreID 可能在 Register 之后再次返回同一实例，
// 重复包装会导致 scope 被解析两次、审计重复，且最坏情况下
// 会让可见集被二次求交（结果变少，用户以为丢数据）。
func wrapIdempotent(
	svc interfaces.RetrieveEngineService,
	wrap func(interfaces.RetrieveEngineService) interfaces.RetrieveEngineService,
) interfaces.RetrieveEngineService {
	if svc == nil || wrap == nil {
		return svc
	}
	if _, already := svc.(*AuthorizingEngineService); already {
		return svc
	}
	return wrap(svc)
}
