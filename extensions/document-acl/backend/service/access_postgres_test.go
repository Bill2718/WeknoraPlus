package service

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/documentacl/policy"
	"github.com/Tencent/WeKnora/internal/documentacl/store"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestPostgresAccessAndRevocation(t *testing.T) {
	dsn := os.Getenv("WEKNORA_ACL_TEST_DSN")
	if dsn == "" {
		t.Skip("run tests/integration/test_repository.sh")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := db.Exec("INSERT INTO knowledges (id,tenant_id,knowledge_base_id,deleted_at) VALUES ('service-doc',1,'service-kb',NULL), ('service-ordinary',1,'service-kb',NULL), ('service-deleted',1,'service-kb',now()), ('service-other-tenant',2,'service-kb',NULL); INSERT INTO users (id) VALUES ('service-user')").Error; err != nil {
		t.Fatal(err)
	}
	repository := store.New(db)
	_, err = repository.ReplaceLocal(context.Background(), 1, "service-doc", 0, policy.Restricted, []policy.Subject{{Type: policy.ExternalGroup, ID: "engineering", Namespace: "corp"}}, "manager")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("INSERT INTO acl_external_identities (tenant_id,user_id,identity_namespace,external_subject_type,external_subject_id,status,verified_at) VALUES (1,'service-user','corp','group','engineering','active',now())").Error; err != nil {
		t.Fatal(err)
	}
	request := Request{TenantID: 1, KnowledgeID: "service-doc", NativeAllowed: true, Principal: policy.Principal{TenantID: 1, Kind: policy.User, ID: "service-user"}}
	authorizer := New(repository, time.Now)
	allowed, err := authorizer.CheckAccess(context.Background(), request)
	if err != nil || !allowed {
		t.Fatalf("expected access: %v, %v", allowed, err)
	}
	shared := request
	shared.Principal.TenantID = 2
	allowed, err = authorizer.CheckAccess(context.Background(), shared)
	if err != nil || !allowed {
		t.Fatalf("shared access: %v, %v", allowed, err)
	}
	shared.NativeAllowed = false
	allowed, err = authorizer.CheckAccess(context.Background(), shared)
	if err != nil || allowed {
		t.Fatalf("shared access without native grant: %v, %v", allowed, err)
	}
	scopeRequest := ScopeRequest{TenantID: 1, KnowledgeBaseID: "service-kb", NativeAllowed: true, Principal: request.Principal}
	scope, err := authorizer.BuildScope(context.Background(), scopeRequest)
	if err != nil || len(scope.KnowledgeIDs) != 2 || scope.KnowledgeIDs[0] != "service-doc" || scope.KnowledgeIDs[1] != "service-ordinary" {
		t.Fatalf("initial scope: %#v, %v", scope, err)
	}
	if err := db.Exec("UPDATE acl_external_identities SET status='revoked' WHERE user_id='service-user'").Error; err != nil {
		t.Fatal(err)
	}
	allowed, err = authorizer.CheckAccess(context.Background(), request)
	if err != nil || allowed {
		t.Fatalf("revocation: %v, %v", allowed, err)
	}
	scope, err = authorizer.BuildScope(context.Background(), scopeRequest)
	if err != nil || len(scope.KnowledgeIDs) != 1 || scope.KnowledgeIDs[0] != "service-ordinary" {
		t.Fatalf("scope after revocation: %#v, %v", scope, err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	allowed, err = authorizer.CheckAccess(context.Background(), request)
	if err == nil || allowed {
		t.Fatalf("database unavailable: %v, %v", allowed, err)
	}
}
