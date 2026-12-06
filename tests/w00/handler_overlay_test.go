package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"go.uber.org/dig"
)

type w00KnowledgeService struct{ interfaces.KnowledgeService }

func (w00KnowledgeService) GetKnowledgeByIDOnly(context.Context, string) (*types.Knowledge, error) {
	return &types.Knowledge{ID: "doc", KnowledgeBaseID: "kb", TenantID: 1}, nil
}
func (w00KnowledgeService) GetKnowledgeByID(context.Context, string) (*types.Knowledge, error) {
	return &types.Knowledge{ID: "doc", KnowledgeBaseID: "kb", TenantID: 1, Title: "visible"}, nil
}

type w00Policy struct {
	deny  bool
	calls int
}
type w00KnowledgeGuard struct {
	interfaces.KnowledgeService
	policy *w00Policy
}

func (g w00KnowledgeGuard) GetKnowledgeByID(ctx context.Context, id string) (*types.Knowledge, error) {
	g.policy.calls++
	if g.policy.deny {
		return nil, errors.New("w00 denied")
	}
	return g.KnowledgeService.GetKnowledgeByID(ctx, id)
}

// An isolated experiment; real principal resolution and policy are not implemented.
func TestW00HandlerDecoratedService(t *testing.T) {
	gin.SetMode(gin.TestMode)
	policy := &w00Policy{}
	container := dig.New()
	if err := container.Provide(func() *w00Policy { return policy }); err != nil {
		t.Fatal(err)
	}
	if err := container.Provide(func() interfaces.KnowledgeService { return w00KnowledgeService{} }); err != nil {
		t.Fatal(err)
	}
	if err := container.Decorate(func(s interfaces.KnowledgeService, p *w00Policy) interfaces.KnowledgeService {
		return w00KnowledgeGuard{s, p}
	}); err != nil {
		t.Fatal(err)
	}
	var handler *KnowledgeHandler
	if err := container.Invoke(func(s interfaces.KnowledgeService) { handler = &KnowledgeHandler{kgService: s} }); err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	router.Use(middleware.ErrorHandler(), func(c *gin.Context) {
		ctx := context.WithValue(c.Request.Context(), types.TenantIDContextKey, uint64(1))
		ctx = context.WithValue(ctx, types.TenantRoleContextKey, types.TenantRoleViewer)
		c.Request = c.Request.WithContext(ctx)
		c.Set(types.TenantIDContextKey.String(), uint64(1))
		c.Next()
	})
	router.GET("/:id", handler.GetKnowledge)
	for _, tc := range []struct {
		deny bool
		want int
	}{{false, http.StatusOK}, {true, http.StatusNotFound}} {
		policy.deny = tc.deny
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/doc", nil))
		if response.Code != tc.want {
			t.Fatalf("deny=%v status=%d body=%s", tc.deny, response.Code, response.Body.String())
		}
	}
	if policy.calls != 2 {
		t.Fatalf("decorator calls=%d", policy.calls)
	}
}
