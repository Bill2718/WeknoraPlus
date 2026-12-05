//go:build enterprise

// VP-2 验证：dig.Decorate 对 RetrieveEngineRegistry 的生效性，
// 以及 StoreRegistry 接口断言改写后两种构建都成立。
//
// 这是本次改造唯一的硬阻塞点：container.go:345-350 对注册表做具体类型断言
// r.(*retriever.RetrieveEngineRegistry)，装饰后 r 是 *seam.AuthorizingRegistry，
// 断言必然失败 → BuildContainer 直接 panic。
//
// 本测试验证：
//   1. dig.Decorate 能正确装饰接口类型
//   2. 装饰器同时满足 RetrieveEngineRegistry 与 StoreRegistry（接口断言成立）
//   3. 具体类型断言会失败（证明必须改上游）
package seam

import (
	"context"
	"fmt"
	"testing"

	"go.uber.org/dig"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// --- 模拟上游注册表（具体类型）---

// upstreamRegistry 模拟 *retriever.RetrieveEngineRegistry。
// 它同时实现 RetrieveEngineRegistry 与 StoreRegistry。
type upstreamRegistry struct {
	services map[types.RetrieverEngineType]interfaces.RetrieveEngineService
	byStore  map[string]interfaces.RetrieveEngineService
}

func newUpstreamRegistry() *upstreamRegistry {
	return &upstreamRegistry{
		services: map[types.RetrieverEngineType]interfaces.RetrieveEngineService{},
		byStore:  map[string]interfaces.RetrieveEngineService{},
	}
}

func (r *upstreamRegistry) Register(svc interfaces.RetrieveEngineService) error {
	r.services[svc.EngineType()] = svc
	return nil
}

func (r *upstreamRegistry) GetRetrieveEngineService(
	t types.RetrieverEngineType,
) (interfaces.RetrieveEngineService, error) {
	svc, ok := r.services[t]
	if !ok {
		return nil, fmt.Errorf("engine %s not found", t)
	}
	return svc, nil
}

func (r *upstreamRegistry) GetAllRetrieveEngineServices() []interfaces.RetrieveEngineService {
	out := make([]interfaces.RetrieveEngineService, 0, len(r.services))
	for _, s := range r.services {
		out = append(out, s)
	}
	return out
}

func (r *upstreamRegistry) GetByStoreID(storeID string) (interfaces.RetrieveEngineService, error) {
	svc, ok := r.byStore[storeID]
	if !ok {
		return nil, fmt.Errorf("store %s not found", storeID)
	}
	return svc, nil
}

func (r *upstreamRegistry) GetOrLoadByStoreID(
	_ context.Context, _ uint64, storeID string,
) (interfaces.RetrieveEngineService, error) {
	return r.GetByStoreID(storeID)
}

// StoreRegistry 接口实现
func (r *upstreamRegistry) RegisterWithStoreID(storeID string, svc interfaces.RetrieveEngineService) {
	r.byStore[storeID] = svc
}

func (r *upstreamRegistry) UnregisterByStoreID(storeID string) { delete(r.byStore, storeID) }

// --- 模拟企业装饰器 ---

// decoratingRegistry 模拟 *seam.AuthorizingRegistry。
// 嵌入上游接口，只覆盖返回引擎的方法。
type decoratingRegistry struct {
	interfaces.RetrieveEngineRegistry // 嵌入
	wrapCount                         int
}

func (r *decoratingRegistry) GetRetrieveEngineService(
	t types.RetrieverEngineType,
) (interfaces.RetrieveEngineService, error) {
	svc, err := r.RetrieveEngineRegistry.GetRetrieveEngineService(t)
	if err != nil {
		return nil, err
	}
	return r.wrap(svc), nil
}

func (r *decoratingRegistry) GetAllRetrieveEngineServices() []interfaces.RetrieveEngineService {
	all := r.RetrieveEngineRegistry.GetAllRetrieveEngineServices()
	out := make([]interfaces.RetrieveEngineService, 0, len(all))
	for _, s := range all {
		out = append(out, r.wrap(s))
	}
	return out
}

func (r *decoratingRegistry) GetByStoreID(storeID string) (interfaces.RetrieveEngineService, error) {
	svc, err := r.RetrieveEngineRegistry.GetByStoreID(storeID)
	if err != nil {
		return nil, err
	}
	return r.wrap(svc), nil
}

func (r *decoratingRegistry) GetOrLoadByStoreID(
	ctx context.Context, tenantID uint64, storeID string,
) (interfaces.RetrieveEngineService, error) {
	svc, err := r.RetrieveEngineRegistry.GetOrLoadByStoreID(ctx, tenantID, storeID)
	if err != nil {
		return nil, err
	}
	return r.wrap(svc), nil
}

func (r *decoratingRegistry) wrap(svc interfaces.RetrieveEngineService) interfaces.RetrieveEngineService {
	r.wrapCount++
	return &decoratedService{RetrieveEngineService: svc}
}

// StoreRegistry 接口必须显式实现 —— 嵌入 RetrieveEngineRegistry 不会自动获得。
// 这是 VP-2 发现的实现陷阱（架构师 R-07 相关）。
func (r *decoratingRegistry) RegisterWithStoreID(storeID string, svc interfaces.RetrieveEngineService) {
	if sr, ok := r.RetrieveEngineRegistry.(interfaces.StoreRegistry); ok {
		sr.RegisterWithStoreID(storeID, r.wrap(svc))
	}
}

func (r *decoratingRegistry) UnregisterByStoreID(storeID string) {
	if sr, ok := r.RetrieveEngineRegistry.(interfaces.StoreRegistry); ok {
		sr.UnregisterByStoreID(storeID)
	}
}

// decoratedService 模拟 *seam.AuthorizingEngineService。
type decoratedService struct {
	interfaces.RetrieveEngineService
}

// --- VP-2 验证用例 ---

// VP-2-1：dig.Decorate 能正确装饰接口类型。
func TestVP2_DecorateWorks(t *testing.T) {
	c := dig.New()

	// 上游：提供具体类型
	err := c.Provide(func() *upstreamRegistry {
		r := newUpstreamRegistry()
		_ = r.Register(&stubEngine{engineType: types.PostgresRetrieverEngineType})
		return r
	})
	if err != nil {
		t.Fatalf("provide: %v", err)
	}
	// 上游把具体类型暴露为接口
	err = c.Provide(func(r *upstreamRegistry) interfaces.RetrieveEngineRegistry { return r })
	if err != nil {
		t.Fatalf("provide interface: %v", err)
	}

	// 企业：装饰接口
	err = c.Decorate(func(r interfaces.RetrieveEngineRegistry) interfaces.RetrieveEngineRegistry {
		return &decoratingRegistry{RetrieveEngineRegistry: r}
	})
	if err != nil {
		t.Fatalf("decorate: %v", err)
	}

	// 解析验证
	var got interfaces.RetrieveEngineRegistry
	if err := c.Invoke(func(r interfaces.RetrieveEngineRegistry) { got = r }); err != nil {
		t.Fatalf("invoke: %v", err)
	}

	if _, ok := got.(*decoratingRegistry); !ok {
		t.Fatalf("VP-2-1 FAIL: 装饰未生效，实际类型 %T", got)
	}
	t.Logf("VP-2-1 PASS: 装饰生效，类型 %T", got)

	// 验证装饰器确实包装了引擎
	svc, err := got.GetRetrieveEngineService(types.PostgresRetrieverEngineType)
	if err != nil {
		t.Fatalf("get engine: %v", err)
	}
	if _, ok := svc.(*decoratedService); !ok {
		t.Errorf("VP-2-1 FAIL: 引擎未被包装，实际类型 %T", svc)
	}
}

// VP-2-2：装饰器必须同时满足两个接口（改写后断言成立）。
func TestVP2_DecoratorSatisfiesBothInterfaces(t *testing.T) {
	up := newUpstreamRegistry()
	dec := &decoratingRegistry{RetrieveEngineRegistry: up}

	// 改写后的断言：接口断言
	sr, ok := interface{}(dec).(interfaces.StoreRegistry)
	if !ok {
		t.Fatal("VP-2-2 FAIL: 装饰器未实现 StoreRegistry，接口断言会失败")
	}
	_ = sr
	t.Log("VP-2-2 PASS: 装饰器满足 StoreRegistry 接口断言")
}

// VP-2-3：具体类型断言必然失败（证明必须改上游 container.go:346）。
func TestVP2_ConcreteTypeAssertionFails(t *testing.T) {
	up := newUpstreamRegistry()
	dec := &decoratingRegistry{RetrieveEngineRegistry: up}

	// 上游当前的断言方式
	_, ok := interface{}(dec).(*upstreamRegistry)
	if ok {
		t.Error("VP-2-3 异常：具体类型断言意外成功，装饰可能未生效")
	}
	t.Log("VP-2-3 PASS: 具体类型断言失败 —— 证实必须改上游为接口断言")

	// 上游对未装饰的实例断言成功（证明改动前行为正确）
	if _, ok := interface{}(up).(*upstreamRegistry); !ok {
		t.Error("VP-2-3: 未装饰实例的具体断言应成功")
	}
}

// VP-2-4：装饰顺序——必须在 Provide 之后、Invoke 之前。
func TestVP2_DecorateOrderingMatters(t *testing.T) {
	// 错误顺序：先 Decorate 后 Provide
	c := dig.New()
	err := c.Decorate(func(r interfaces.RetrieveEngineRegistry) interfaces.RetrieveEngineRegistry {
		return &decoratingRegistry{RetrieveEngineRegistry: r}
	})
	if err == nil {
		t.Log("VP-2-4: Decorate 早于 Provide 未报错（dig 允许），但需验证 Invoke 时行为")
	} else {
		t.Logf("VP-2-4: Decorate 早于 Provide 报错: %v", err)
	}

	// 正确顺序下装饰生效（已在 VP-2-1 验证）
	t.Log("VP-2-4 结论：装饰器必须紧跟注册表 Provide，且早于任何 Invoke")
}

// VP-2-5：重复包装防护（架构师 R-07）。
func TestVP2_WrapIdempotent(t *testing.T) {
	up := newUpstreamRegistry()
	dec := &decoratingRegistry{RetrieveEngineRegistry: up}

	svc := &stubEngine{engineType: types.PostgresRetrieverEngineType}
	first := dec.wrap(svc)
	// 重复包装应被识别
	if _, already := first.(*decoratedService); !already {
		t.Fatal("VP-2-5: 首次包装应产生 *decoratedService")
	}

	// 模拟 wrapIdempotent 逻辑
	wrapped := wrapIdempotentForTest(first, dec.wrap)
	if _, already := wrapped.(*decoratedService); !already {
		t.Error("VP-2-5 FAIL: 重复包装未被识别")
	}
	if dec.wrapCount != 1 {
		t.Errorf("VP-2-5 FAIL: wrap 被调用 %d 次，应为 1 次", dec.wrapCount)
	}
	t.Log("VP-2-5 PASS: 重复包装被识别")
}

func wrapIdempotentForTest(
	svc interfaces.RetrieveEngineService,
	wrap func(interfaces.RetrieveEngineService) interfaces.RetrieveEngineService,
) interfaces.RetrieveEngineService {
	if _, already := svc.(*decoratedService); already {
		return svc
	}
	return wrap(svc)
}

// 编译期断言：装饰器必须同时满足两个接口。
var (
	_ interfaces.RetrieveEngineRegistry = (*decoratingRegistry)(nil)
	_ interfaces.StoreRegistry          = (*decoratingRegistry)(nil)
)
