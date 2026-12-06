package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"
)

// W00 only: verifies native context data survives a resource-tenant switch.
func TestW00ExternalPrincipalContext(t *testing.T) {
	gin.SetMode(gin.TestMode)
	secret := "test-secret"
	headers := http.Header{}
	headers.Set("X-External-User-Token", signedExternalUserToken(t, secret, jwt.MapClaims{
		"sub": "person-a", "tenant_id": float64(7), "aud": "weknora", "exp": time.Now().Add(time.Minute).Unix(),
	}))
	tenant := &types.Tenant{ID: 7, APIPrincipalConfig: &types.APIPrincipalConfig{Mode: types.APIPrincipalModeSignedToken, HMACSecret: secret}}
	principal, source, err := resolveAPIPrincipal(context.Background(), tenant, headers)
	require.NoError(t, err)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
	applyAuthSession(c, authSession{User: &types.User{ID: "system-7"}, TenantID: 7, Tenant: tenant, Role: types.TenantRoleViewer,
		Principal: principal, AuthSource: source, APIKeyScope: &types.TenantAPIKeyScope{KeyID: 9, KnowledgeBaseIDs: types.StringArray{"shared-kb"}}})
	ctx := types.WithExecutionTenant(c.Request.Context(), 42)
	got, ok := types.PrincipalFromContext(ctx)
	require.True(t, ok)
	require.Equal(t, types.PrincipalAPIExternalUser, got.Type)
	require.Equal(t, "7:person-a", got.ID)
	require.Equal(t, types.AuthSourceAPISignedToken, types.PrincipalAuthSourceFromContext(ctx))
	require.EqualValues(t, 7, types.CallerFromContext(ctx).TenantID)
	require.EqualValues(t, 42, types.MustTenantIDFromContext(ctx))
	scope, ok := types.TenantAPIKeyScopeFromContext(ctx)
	require.True(t, ok)
	require.EqualValues(t, 9, scope.KeyID)
	require.NoError(t, types.AuthorizeTenantAPIKeyKnowledgeBases(ctx, "shared-kb"))
	require.Error(t, types.AuthorizeTenantAPIKeyKnowledgeBases(ctx, "other-kb"))
}
