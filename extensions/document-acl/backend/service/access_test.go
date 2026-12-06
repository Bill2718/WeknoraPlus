package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/documentacl/policy"
	"github.com/Tencent/WeKnora/internal/documentacl/store"
)

type fakeRepository struct {
	state          store.State
	lookupErr      error
	identities     []policy.Identity
	identityErr    error
	calls          int
	documents      []store.DocumentState
	identityTenant int64
}

func (r *fakeRepository) Lookup(_ context.Context, _ int64, _ string) (store.State, error) {
	r.calls++
	return r.state, r.lookupErr
}
func (r *fakeRepository) Identities(_ context.Context, tenant int64, _ string, _ time.Time) ([]policy.Identity, error) {
	r.identityTenant = tenant
	return r.identities, r.identityErr
}
func (r *fakeRepository) ListForKnowledgeBase(_ context.Context, _ int64, _ string) ([]store.DocumentState, error) {
	return r.documents, r.lookupErr
}

func TestCheckAccess(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
	principal := policy.Principal{TenantID: 1, Kind: policy.User, ID: "alice"}
	request := Request{TenantID: 1, KnowledgeID: "doc-a", NativeAllowed: true, Principal: principal}
	r := &fakeRepository{}
	a := New(r, func() time.Time { return now })
	allowed, err := a.CheckAccess(ctx, request)
	if err != nil || !allowed {
		t.Fatalf("inherit: %v, %v", allowed, err)
	}
	r.state = store.State{Protected: true, Policy: &policy.Policy{Mode: policy.Restricted, Status: policy.Active, Grants: []policy.Subject{{Type: policy.ExternalGroup, ID: "team", Namespace: "corp"}}}}
	r.identities = []policy.Identity{{Type: policy.ExternalGroup, ID: "team", Namespace: "corp", Verified: true}}
	allowed, err = a.CheckAccess(ctx, request)
	if err != nil || !allowed {
		t.Fatalf("mapped group: %v, %v", allowed, err)
	}
	r.identities = nil
	allowed, err = a.CheckAccess(ctx, request)
	if err != nil || allowed {
		t.Fatalf("revoked group: %v, %v", allowed, err)
	}
	r.identityErr = errors.New("identity store unavailable")
	allowed, err = a.CheckAccess(ctx, request)
	if err == nil || allowed {
		t.Fatalf("identity error: %v, %v", allowed, err)
	}
	r.identityErr = nil
	r.lookupErr = errors.New("policy store unavailable")
	allowed, err = a.CheckAccess(ctx, request)
	if err == nil || allowed {
		t.Fatalf("policy error: %v, %v", allowed, err)
	}
	before := r.calls
	request.NativeAllowed = false
	allowed, err = a.CheckAccess(ctx, request)
	if err != nil || allowed || r.calls != before {
		t.Fatalf("native denied: %v, %v, calls=%d", allowed, err, r.calls)
	}
	request.NativeAllowed = true
	request.Principal.TenantID = 0
	allowed, err = a.CheckAccess(ctx, request)
	if err == nil || allowed || r.calls != before {
		t.Fatalf("missing identity tenant: %v, %v, calls=%d", allowed, err, r.calls)
	}
}

func TestBuildScope(t *testing.T) {
	r := &fakeRepository{documents: []store.DocumentState{
		{KnowledgeID: "ordinary"},
		{KnowledgeID: "missing", State: store.State{Protected: true}},
		{KnowledgeID: "allowed", State: store.State{Protected: true, Policy: &policy.Policy{Mode: policy.Restricted, Status: policy.Active, Grants: []policy.Subject{{Type: policy.User, ID: "alice"}}}}},
		{KnowledgeID: "denied", State: store.State{Protected: true, Policy: &policy.Policy{Mode: policy.Restricted, Status: policy.Active}}},
	}}
	a := New(r, time.Now)
	req := ScopeRequest{TenantID: 1, KnowledgeBaseID: "kb", NativeAllowed: true, Principal: policy.Principal{TenantID: 1, Kind: policy.User, ID: "alice"}}
	scope, err := a.BuildScope(context.Background(), req)
	if err != nil || len(scope.KnowledgeIDs) != 2 || scope.KnowledgeIDs[0] != "ordinary" || scope.KnowledgeIDs[1] != "allowed" {
		t.Fatalf("scope: %#v, %v", scope, err)
	}
	r.lookupErr = errors.New("store failure")
	scope, err = a.BuildScope(context.Background(), req)
	if err == nil || len(scope.KnowledgeIDs) != 0 {
		t.Fatalf("failure opened scope: %#v, %v", scope, err)
	}
	req.NativeAllowed = false
	scope, err = a.BuildScope(context.Background(), req)
	if err != nil || len(scope.KnowledgeIDs) != 0 {
		t.Fatalf("native denied scope: %#v, %v", scope, err)
	}
}

func TestUserCannotInjectMappedIdentities(t *testing.T) {
	r := &fakeRepository{state: store.State{Protected: true, Policy: &policy.Policy{Mode: policy.Restricted, Status: policy.Active, Grants: []policy.Subject{{Type: policy.ExternalGroup, ID: "team", Namespace: "corp"}}}}}
	p := policy.Principal{TenantID: 1, Kind: policy.User, ID: "alice", Identities: []policy.Identity{{Type: policy.ExternalGroup, ID: "team", Namespace: "corp", Verified: true}}}
	allowed, err := New(r, time.Now).CheckAccess(context.Background(), Request{TenantID: 1, KnowledgeID: "doc-a", NativeAllowed: true, Principal: p})
	if err != nil || allowed {
		t.Fatalf("injected mapping: %v, %v", allowed, err)
	}
}

func TestSharedKnowledgeUsesResourceTenantForMappings(t *testing.T) {
	r := &fakeRepository{state: store.State{Protected: true, Policy: &policy.Policy{Mode: policy.Restricted, Status: policy.Active, Grants: []policy.Subject{{Type: policy.ExternalGroup, ID: "team", Namespace: "corp"}}}}, identities: []policy.Identity{{Type: policy.ExternalGroup, ID: "team", Namespace: "corp", Verified: true}}}
	request := Request{TenantID: 1, KnowledgeID: "doc-a", NativeAllowed: true, Principal: policy.Principal{TenantID: 2, Kind: policy.User, ID: "alice"}}
	allowed, err := New(r, time.Now).CheckAccess(context.Background(), request)
	if err != nil || !allowed || r.identityTenant != 1 {
		t.Fatalf("shared resource: allowed=%v identity tenant=%d err=%v", allowed, r.identityTenant, err)
	}
}
