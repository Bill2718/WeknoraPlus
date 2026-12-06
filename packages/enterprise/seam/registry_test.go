//go:build enterprise

// seam/registry.go 的测试：装饰注册表覆盖三条引擎创建路径、
// 显式实现 StoreRegistry、重复包装防护。
package seam

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// countingWrapper 记录包装次数，便于断言幂等性。
type countingWrapper struct {
	calls int
}

func (w *countingWrapper) wrap(svc interfaces.RetrieveEngineService) interfaces.RetrieveEngineService {
	w.calls++
	return NewAuthorizingEngine(svc, &stubAuthorizer{}, &stubAuditor{}, 200)
}

// --- 编译期断言已在 registry.go 内；这里是运行期行为验证 ---

// 装饰器必须同时满足 RetrieveEngineRegistry 与 StoreRegistry。
// container.go 的 StoreRegistry provider 做接口断言，装饰后必须成立。
func TestRegistry_SatisfiesBothInterfaces(t *testing.T) {
	up := newUpstreamRegistry()
	dec := NewAuthorizingRegistry(up, (&countingWrapper{}).wrap)

	if _, ok := interface{}(dec).(interfaces.RetrieveEngineRegistry); !ok {
		t.Fatal("装饰器未实现 RetrieveEngineRegistry")
	}
	if _, ok := interface{}(dec).(interfaces.StoreRegistry); !ok {
		t.Fatal("装饰器未实现 StoreRegistry —— container.go 的接口断言会失败")
	}
}

// 路径 1：env 注册（Register）。
func TestRegistry_Path1_RegisterWraps(t *testing.T) {
	up := newUpstreamRegistry()
	w := &countingWrapper{}
	dec := NewAuthorizingRegistry(up, w.wrap)

	svc := &stubEngine{engineType: types.PostgresRetrieverEngineType}
	if err := dec.Register(svc); err != nil {
		t.Fatalf("register: %v", err)
	}
	if w.calls != 1 {
		t.Errorf("Register 应包装 1 次，实际 %d 次", w.calls)
	}

	got, err := dec.GetRetrieveEngineService(types.PostgresRetrieverEngineType)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if _, ok := got.(*AuthorizingEngineService); !ok {
		t.Errorf("取回的引擎应已装饰，实际类型 %T", got)
	}
}

// 路径 2：DB store 启动加载（RegisterWithStoreID）。
//
// 这是 VP-2 发现的陷阱：嵌入 RetrieveEngineRegistry 不会自动获得
// StoreRegistry 方法，必须显式实现。
func TestRegistry_Path2_RegisterWithStoreIDWraps(t *testing.T) {
	up := newUpstreamRegistry()
	w := &countingWrapper{}
	dec := NewAuthorizingRegistry(up, w.wrap)

	svc := &stubEngine{engineType: types.PostgresRetrieverEngineType}
	dec.RegisterWithStoreID("store-1", svc)

	if w.calls != 1 {
		t.Errorf("RegisterWithStoreID 应包装 1 次，实际 %d 次", w.calls)
	}
	got, err := dec.GetByStoreID("store-1")
	if err != nil {
		t.Fatalf("get by store: %v", err)
	}
	if _, ok := got.(*AuthorizingEngineService); !ok {
		t.Errorf("按 store 取回的引擎应已装饰，实际类型 %T", got)
	}

	dec.UnregisterByStoreID("store-1")
	if _, err := dec.GetByStoreID("store-1"); err == nil {
		t.Error("UnregisterByStoreID 应移除条目")
	}
	// 幂等：重复注销不报错。
	dec.UnregisterByStoreID("store-1")
}

// 路径 3：按需重建（GetOrLoadByStoreID）。
func TestRegistry_Path3_GetOrLoadByStoreIDWraps(t *testing.T) {
	up := newUpstreamRegistry()
	w := &countingWrapper{}
	dec := NewAuthorizingRegistry(up, w.wrap)

	up.RegisterWithStoreID("store-2", &stubEngine{engineType: types.PostgresRetrieverEngineType})

	got, err := dec.GetOrLoadByStoreID(context.Background(), 1, "store-2")
	if err != nil {
		t.Fatalf("get or load: %v", err)
	}
	if _, ok := got.(*AuthorizingEngineService); !ok {
		t.Errorf("按需重建的引擎应已装饰，实际类型 %T", got)
	}
	if w.calls != 1 {
		t.Errorf("应包装 1 次，实际 %d 次", w.calls)
	}
}

// GetAllRetrieveEngineServices 必须全部装饰。
func TestRegistry_GetAllWrapsEveryEngine(t *testing.T) {
	up := newUpstreamRegistry()
	w := &countingWrapper{}
	dec := NewAuthorizingRegistry(up, w.wrap)

	_ = up.Register(&stubEngine{engineType: types.PostgresRetrieverEngineType})
	_ = up.Register(&stubEngine{engineType: types.QdrantRetrieverEngineType})

	all := dec.GetAllRetrieveEngineServices()
	if len(all) != 2 {
		t.Fatalf("应返回 2 个引擎，实际 %d", len(all))
	}
	for _, svc := range all {
		if _, ok := svc.(*AuthorizingEngineService); !ok {
			t.Errorf("引擎未装饰：%T", svc)
		}
	}
}

// --- 重复包装防护 ---

// GetOrLoadByStoreID 可能在 Register 之后再次返回同一实例。
// 重复包装会导致 scope 被解析两次、审计重复。
func TestRegistry_WrapIdempotent(t *testing.T) {
	w := &countingWrapper{}

	raw := &stubEngine{engineType: types.PostgresRetrieverEngineType}
	first := wrapIdempotent(raw, w.wrap)
	if w.calls != 1 {
		t.Fatalf("首次应包装 1 次，实际 %d 次", w.calls)
	}

	second := wrapIdempotent(first, w.wrap)
	if w.calls != 1 {
		t.Errorf("重复包装必须被识别，wrap 被调用 %d 次（应为 1）", w.calls)
	}
	if second != first {
		t.Error("重复包装应返回同一实例")
	}
}

// Register 已装饰的实例不得二次包装。
func TestRegistry_RegisterAlreadyWrappedNotDoubleWrapped(t *testing.T) {
	up := newUpstreamRegistry()
	w := &countingWrapper{}
	dec := NewAuthorizingRegistry(up, w.wrap)

	already := NewAuthorizingEngine(
		&stubEngine{engineType: types.PostgresRetrieverEngineType},
		&stubAuthorizer{}, &stubAuditor{}, 200)
	if err := dec.Register(already); err != nil {
		t.Fatalf("register: %v", err)
	}
	if w.calls != 0 {
		t.Errorf("已装饰实例不得二次包装，wrap 被调用 %d 次", w.calls)
	}
}

// nil 输入不得 panic。
func TestRegistry_WrapIdempotentNilSafe(t *testing.T) {
	w := &countingWrapper{}
	if got := wrapIdempotent(nil, w.wrap); got != nil {
		t.Error("nil 服务应原样返回")
	}
	raw := &stubEngine{engineType: types.PostgresRetrieverEngineType}
	if got := wrapIdempotent(raw, nil); got != raw {
		t.Error("nil wrap 函数应原样返回")
	}
	if w.calls != 0 {
		t.Errorf("不应调用 wrap，实际 %d 次", w.calls)
	}
}

// 上游错误必须原样透传，不得被装饰器吞掉。
func TestRegistry_UpstreamErrorPropagates(t *testing.T) {
	up := newUpstreamRegistry()
	dec := NewAuthorizingRegistry(up, (&countingWrapper{}).wrap)

	if _, err := dec.GetRetrieveEngineService(types.PostgresRetrieverEngineType); err == nil {
		t.Error("未注册的引擎应返回错误")
	}
	if _, err := dec.GetByStoreID("nope"); err == nil {
		t.Error("未注册的 store 应返回错误")
	}
	if _, err := dec.GetOrLoadByStoreID(context.Background(), 1, "nope"); err == nil {
		t.Error("未注册的 store 应返回错误")
	}
}

// 上游注册表未实现 StoreRegistry 时，RegisterWithStoreID / UnregisterByStoreID
// 静默不生效（不得 panic）。
func TestRegistry_UpstreamWithoutStoreRegistryDoesNotPanic(t *testing.T) {
	// registryOnly 只实现 RetrieveEngineRegistry，不实现 StoreRegistry。
	up := &registryOnly{upstreamRegistry: newUpstreamRegistry()}
	dec := NewAuthorizingRegistry(up, (&countingWrapper{}).wrap)

	dec.RegisterWithStoreID("store-x", &stubEngine{engineType: types.PostgresRetrieverEngineType})
	dec.UnregisterByStoreID("store-x")

	if _, err := dec.GetByStoreID("store-x"); err == nil {
		t.Error("上游不支持 StoreRegistry 时条目不应被写入")
	}
}

// registryOnly 屏蔽 StoreRegistry 方法，模拟只实现 RetrieveEngineRegistry 的上游。
type registryOnly struct {
	*upstreamRegistry
}

func (r *registryOnly) Register(svc interfaces.RetrieveEngineService) error {
	return r.upstreamRegistry.Register(svc)
}

func (r *registryOnly) GetRetrieveEngineService(
	t types.RetrieverEngineType,
) (interfaces.RetrieveEngineService, error) {
	return r.upstreamRegistry.GetRetrieveEngineService(t)
}

func (r *registryOnly) GetAllRetrieveEngineServices() []interfaces.RetrieveEngineService {
	return r.upstreamRegistry.GetAllRetrieveEngineServices()
}

func (r *registryOnly) GetByStoreID(storeID string) (interfaces.RetrieveEngineService, error) {
	return r.upstreamRegistry.GetByStoreID(storeID)
}

func (r *registryOnly) GetOrLoadByStoreID(
	ctx context.Context, tenantID uint64, storeID string,
) (interfaces.RetrieveEngineService, error) {
	return r.upstreamRegistry.GetOrLoadByStoreID(ctx, tenantID, storeID)
}

// 编译期断言：registryOnly 确实只满足 RetrieveEngineRegistry。
var _ interfaces.RetrieveEngineRegistry = (*registryOnly)(nil)
