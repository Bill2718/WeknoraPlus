package service

import (
	"context"
	"strings"

	"github.com/Tencent/WeKnora/internal/documentacl/policy"
	"github.com/Tencent/WeKnora/internal/documentacl/store"
)

type ScopeRequest struct {
	TenantID        int64
	KnowledgeBaseID string
	NativeAllowed   bool
	Principal       policy.Principal
}

// Scope is always an explicit allowlist. A zero value allows no documents.
// It is a snapshot, not a substitute for rechecking results after retrieval.
type Scope struct{ KnowledgeIDs []string }

type scopeRepository interface {
	ListForKnowledgeBase(context.Context, int64, string) ([]store.DocumentState, error)
}

// BuildScope requires independently verified native knowledge-base access. The
// caller must apply the allowlist before any ranking or result limit and must
// recheck access when returning or using each document.
func (a *Authorizer) BuildScope(ctx context.Context, request ScopeRequest) (Scope, error) {
	if !request.NativeAllowed {
		return Scope{}, nil
	}
	if a == nil || a.repository == nil || a.now == nil || request.TenantID <= 0 || request.Principal.TenantID != request.TenantID || strings.TrimSpace(request.KnowledgeBaseID) == "" {
		return Scope{}, ErrInvalidRequest
	}
	repository, ok := a.repository.(scopeRepository)
	if !ok {
		return Scope{}, ErrInvalidRequest
	}
	now := a.now()
	if now.IsZero() {
		return Scope{}, ErrInvalidRequest
	}
	principal := request.Principal
	principal.Identities = nil
	if principal.Kind == policy.User {
		var err error
		principal.Identities, err = a.repository.Identities(ctx, request.TenantID, principal.ID, now)
		if err != nil {
			return Scope{}, err
		}
	}
	documents, err := repository.ListForKnowledgeBase(ctx, request.TenantID, request.KnowledgeBaseID)
	if err != nil {
		return Scope{}, err
	}
	var scope Scope
	for _, doc := range documents {
		if policy.Allowed(true, request.TenantID, doc.Protected, doc.Policy, principal, now) {
			scope.KnowledgeIDs = append(scope.KnowledgeIDs, doc.KnowledgeID)
		}
	}
	return scope, nil
}
