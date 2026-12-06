package router

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
)

func TestW00RestrictedFileRoutes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Setenv("STORAGE_TYPE", "local")
	path := "local://1/private.txt"
	signed, dir, sign := setupPresignedTestServer(t)
	if got := writeTestFile(t, dir, "1/private.txt", "PRIVATE"); got != path {
		t.Fatal(got)
	}
	oldURL := sign(path, 1, time.Hour)
	fs := &stubFileService{getFile: func(context.Context, string) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader("PRIVATE")), nil
	}}
	raw := gin.New()
	serveFiles(raw, fs)
	grant := gin.New()
	serveResourceGrants(grant, &stubResourceCatalog{resource: &types.StoredResource{ID: "r", TenantID: 1, PhysicalPath: path}}, &stubTenantService{get: func(context.Context, uint64) (*types.Tenant, error) { return &types.Tenant{ID: 1}, nil }}, fs, nil)
	routes := []struct {
		name   string
		engine *gin.Engine
		path   string
		tenant bool
	}{
		{"raw", raw, "/files?file_path=" + url.QueryEscape(path), true},
		{"signed", signed, oldURL, false},
		{"grant", grant, "/r/token", false},
	}
	for _, route := range routes {
		t.Run(route.name, func(t *testing.T) {
			request := func() *httptest.ResponseRecorder {
				req := httptest.NewRequest(http.MethodGet, route.path, nil)
				if route.tenant {
					req = req.WithContext(context.WithValue(req.Context(), types.TenantInfoContextKey, &types.Tenant{ID: 1}))
				}
				w := httptest.NewRecorder()
				route.engine.ServeHTTP(w, req)
				return w
			}
			w00Restricted = false
			if w := request(); w.Code != http.StatusOK || w.Body.String() != "PRIVATE" {
				t.Fatalf("before restriction: status=%d body=%q", w.Code, w.Body.String())
			}
			w00Restricted = true
			if w := request(); w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "PRIVATE") {
				t.Fatalf("after restriction: status=%d body=%q", w.Code, w.Body.String())
			}
		})
	}
	w00Restricted = true
	req := httptest.NewRequest(http.MethodGet, "/files?file_path="+url.QueryEscape(path), nil)
	ctx := context.WithValue(req.Context(), types.TenantInfoContextKey, &types.Tenant{ID: 1})
	ctx = context.WithValue(ctx, types.UserIDContextKey, "authorized-user")
	w := httptest.NewRecorder()
	raw.ServeHTTP(w, req.WithContext(ctx))
	if w.Code != http.StatusOK || w.Body.String() != "PRIVATE" {
		t.Fatalf("authorized user: status=%d body=%q", w.Code, w.Body.String())
	}
	w00Restricted = false
}
