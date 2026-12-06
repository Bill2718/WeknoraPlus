// Package principal translates verified native caller facts into ACL subjects.
package principal

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/Tencent/WeKnora/internal/documentacl/policy"
)

var ErrUnsupportedCaller = errors.New("unsupported or invalid native caller")

// NativeCaller must only be populated by a trusted adapter reading WeKnora's
// authenticated context. TenantID is the identity tenant before any switch to
// a shared knowledge base owner's tenant. APIKeyID comes from native scope.
type NativeCaller struct {
	TenantID int64
	Type     string
	ID       string
	APIKeyID uint64
}

// NamespaceBinding resolves an administrator-configured identity namespace for
// an authenticated tenant/key pair. It must not consume request parameters.
type NamespaceBinding func(identityTenant int64, keyID uint64) (string, error)

type Resolved struct {
	Principal policy.Principal
	// Native key or MCP scope must still be checked for every operation.
	APIKeyID uint64
}

func Resolve(c NativeCaller, binding NamespaceBinding) (Resolved, error) {
	if c.TenantID <= 0 || c.ID == "" || strings.TrimSpace(c.ID) != c.ID {
		return Resolved{}, ErrUnsupportedCaller
	}
	p := policy.Principal{TenantID: c.TenantID}
	tenant := strconv.FormatInt(c.TenantID, 10)
	switch c.Type {
	case "web_user":
		if c.APIKeyID != 0 {
			return Resolved{}, ErrUnsupportedCaller
		}
		p.Kind, p.ID = policy.User, c.ID
	case "api_tenant":
		if c.APIKeyID == 0 || c.ID != tenant {
			return Resolved{}, ErrUnsupportedCaller
		}
		p.Kind, p.ID = policy.APIKey, strconv.FormatUint(c.APIKeyID, 10)
	case "api_platform":
		if c.APIKeyID == 0 || c.ID != strconv.FormatUint(c.APIKeyID, 10) {
			return Resolved{}, ErrUnsupportedCaller
		}
		p.Kind, p.ID = policy.APIKey, strconv.FormatUint(c.APIKeyID, 10)
	case "api_external_user":
		id, ok := unprefix(c.ID, tenant)
		if !ok || c.APIKeyID == 0 || binding == nil {
			return Resolved{}, ErrUnsupportedCaller
		}
		namespace, err := binding(c.TenantID, c.APIKeyID)
		if err != nil {
			return Resolved{}, fmt.Errorf("resolve external identity namespace: %w", err)
		}
		if namespace == "" || strings.TrimSpace(namespace) != namespace {
			return Resolved{}, ErrUnsupportedCaller
		}
		p.Kind, p.ID, p.Namespace = policy.ExternalUser, id, namespace
	case "mcp_endpoint":
		id, ok := unprefix(c.ID, tenant)
		if !ok || c.APIKeyID != 0 {
			return Resolved{}, ErrUnsupportedCaller
		}
		p.Kind, p.ID = policy.MCPEndpoint, id
	default:
		return Resolved{}, ErrUnsupportedCaller
	}
	return Resolved{Principal: p, APIKeyID: c.APIKeyID}, nil
}

func unprefix(value, tenant string) (string, bool) {
	prefix, id, ok := strings.Cut(value, ":")
	return id, ok && prefix == tenant && id != "" && strings.TrimSpace(id) == id
}
