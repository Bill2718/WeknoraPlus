// Package service coordinates native authorization with document ACL state.
package service

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/documentacl/policy"
	"github.com/Tencent/WeKnora/internal/documentacl/store"
)

var ErrInvalidRequest = errors.New("invalid document ACL request")

type Repository interface {
	Lookup(context.Context, int64, string) (store.State, error)
	Identities(context.Context, int64, string, time.Time) ([]policy.Identity, error)
}

type Authorizer struct {
	repository Repository
	now        func() time.Time
}

// New constructs the access service. The caller must supply native decisions
// and principals derived from the authenticated upstream context.
func New(repository Repository, now func() time.Time) *Authorizer {
	return &Authorizer{repository: repository, now: now}
}

type Request struct {
	TenantID      int64
	KnowledgeID   string
	NativeAllowed bool
	Principal     policy.Principal
}

// CheckAccess returns false with an error if ACL state cannot be read. A caller
// must not treat an error as permission to fall back to native access.
func (a *Authorizer) CheckAccess(ctx context.Context, request Request) (bool, error) {
	if !request.NativeAllowed {
		return false, nil
	}
	if a == nil || a.repository == nil || a.now == nil || request.TenantID <= 0 || request.Principal.TenantID != request.TenantID || strings.TrimSpace(request.KnowledgeID) == "" {
		return false, ErrInvalidRequest
	}
	now := a.now()
	if now.IsZero() {
		return false, ErrInvalidRequest
	}
	state, err := a.repository.Lookup(ctx, request.TenantID, request.KnowledgeID)
	if err != nil {
		return false, err
	}
	principal := request.Principal
	// Supplied identity lists cannot be treated as proof. Native users obtain
	// mappings from the tenant-scoped store; external group resolution awaits
	// a trusted source adapter.
	principal.Identities = nil
	if principal.Kind == policy.User {
		principal.Identities, err = a.repository.Identities(ctx, request.TenantID, principal.ID, now)
		if err != nil {
			return false, err
		}
	}
	return policy.Allowed(true, request.TenantID, state.Protected, state.Policy, principal, now), nil
}
