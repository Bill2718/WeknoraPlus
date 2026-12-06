package retriever

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// This is a W00 wiring experiment, not an ACL implementation.
type w00Engine struct {
	interfaces.RetrieveEngineService
	calls *int
}

func (e w00Engine) EngineType() types.RetrieverEngineType { return types.PostgresRetrieverEngineType }
func (e w00Engine) Retrieve(_ context.Context, _ types.RetrieveParams) ([]*types.RetrieveResult, error) {
	*e.calls++
	return nil, nil
}

type w00Guard struct {
	interfaces.RetrieveEngineService
	checks *int
}

func (g w00Guard) Retrieve(ctx context.Context, p types.RetrieveParams) ([]*types.RetrieveResult, error) {
	*g.checks++
	return g.RetrieveEngineService.Retrieve(ctx, p)
}

type w00Stores struct {
	interfaces.VectorStoreRepository
}

func (w00Stores) GetByID(_ context.Context, _ uint64, _ string) (*types.VectorStore, error) {
	return &types.VectorStore{}, nil
}

func TestW00RegistryDecoratorWiring(t *testing.T) {
	checks, calls := 0, 0
	wrap := func() interfaces.RetrieveEngineService { return w00Guard{w00Engine{calls: &calls}, &checks} }
	registry := NewRetrieveEngineRegistry(w00Stores{}, func(context.Context, types.VectorStore) (interfaces.RetrieveEngineService, error) { return wrap(), nil })
	if err := registry.Register(wrap()); err != nil {
		t.Fatal(err)
	}
	regular, err := registry.GetRetrieveEngineService(types.PostgresRetrieverEngineType)
	if err != nil {
		t.Fatal(err)
	}
	dynamic, err := registry.GetOrLoadByStoreID(context.Background(), 1, "store")
	if err != nil {
		t.Fatal(err)
	}
	cached, err := registry.GetByStoreID("store")
	if err != nil {
		t.Fatal(err)
	}
	for _, engine := range []interfaces.RetrieveEngineService{regular, dynamic, cached} {
		if _, err := engine.Retrieve(context.Background(), types.RetrieveParams{}); err != nil {
			t.Fatal(err)
		}
	}
	if checks != 3 || calls != 3 {
		t.Fatalf("checks=%d calls=%d", checks, calls)
	}
}
