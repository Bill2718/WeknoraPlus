package native

import (
	"context"
	"errors"
	"testing"

	"github.com/Tencent/WeKnora/internal/documentacl/policy"
	"github.com/Tencent/WeKnora/internal/types"
)

func TestNativePrincipalAcrossResourceTenantSwitch(t *testing.T) {
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(7))
	ctx = types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalAPIExternalUser, ID: "7:alice"})
	ctx = types.WithPrincipalAuthSource(ctx, types.AuthSourceAPISignedToken)
	ctx = types.WithTenantAPIKeyScope(ctx, types.TenantAPIKeyScope{KeyID: 42, KnowledgeBaseIDs: types.StringArray{"shared-kb"}})
	ctx = types.WithExecutionTenant(ctx, 9)
	got, err := ResolveContext(ctx, func(tenant int64, key uint64) (string, error) {
		if tenant == 7 && key == 42 {
			return "corp", nil
		}
		return "", errors.New("unbound")
	})
	if err != nil || got.Principal.TenantID != 7 || got.Principal.Kind != policy.ExternalUser || got.Principal.ID != "alice" || got.Principal.Namespace != "corp" || got.APIKeyID != 42 {
		t.Fatalf("resolved: %#v, %v", got, err)
	}
	if err := types.AuthorizeTenantAPIKeyKnowledgeBases(ctx, "shared-kb"); err != nil {
		t.Fatal(err)
	}
	if err := types.AuthorizeTenantAPIKeyKnowledgeBases(ctx, "other-kb"); err == nil {
		t.Fatal("native key scope was lost")
	}
}

func TestNativePrincipalRejectsMissingAndConflictingContext(t *testing.T) {
	if _, err := ResolveContext(context.Background(), nil); err == nil {
		t.Fatal("missing caller accepted")
	}
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(7))
	ctx = types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalWebUser, ID: "alice"})
	ctx = types.WithPrincipalAuthSource(ctx, types.AuthSourceWeb)
	ctx = types.WithTenantAPIKeyScope(ctx, types.TenantAPIKeyScope{KeyID: 42})
	if _, err := ResolveContext(ctx, nil); err == nil {
		t.Fatal("web principal with machine scope accepted")
	}
	ctx = context.WithValue(context.Background(), types.TenantIDContextKey, uint64(7))
	ctx = types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalMCPEndpoint, ID: "7:ep"})
	ctx = types.WithPrincipalAuthSource(ctx, types.AuthSourceMCPEndpoint)
	ctx = types.WithTenantAPIKeyScope(ctx, types.TenantAPIKeyScope{})
	got, err := ResolveContext(ctx, nil)
	if err != nil || got.Principal.Kind != policy.MCPEndpoint || got.Principal.ID != "ep" {
		t.Fatalf("MCP: %#v, %v", got, err)
	}
}
