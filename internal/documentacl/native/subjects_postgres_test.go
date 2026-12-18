package native

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"testing"

	"github.com/Tencent/WeKnora/internal/documentacl/store"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestSharedUserSubjects(t *testing.T) {
	dsn := os.Getenv("WEKNORA_ACL_TEST_DSN")
	if dsn == "" {
		t.Skip("requires PostgreSQL")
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
	tx := db.Begin()
	defer tx.Rollback()
	exec := func(sql string) {
		t.Helper()
		if err := tx.Exec(sql).Error; err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE TEMP TABLE users(id text, username text, email text, is_active bool, deleted_at timestamp);
CREATE TEMP TABLE tenants(id int, status text DEFAULT 'active', deleted_at timestamp);
CREATE TEMP TABLE tenant_members(id serial, tenant_id int, user_id text, status text DEFAULT 'active',
 joined_at timestamp DEFAULT now(), deleted_at timestamp);
CREATE TEMP TABLE organizations(id text, deleted_at timestamp);
CREATE TEMP TABLE organization_tenant_members(organization_id text, tenant_id int, role text DEFAULT 'viewer');
CREATE TEMP TABLE kb_shares(knowledge_base_id text, organization_id text, source_tenant_id int,
 permission text DEFAULT 'viewer', deleted_at timestamp);
INSERT INTO tenants(id) VALUES (1),(2),(3),(4);
INSERT INTO users VALUES ('a','Owner','a',true,NULL),('b','Same','B_1@test',true,NULL),
 ('c','Same','c',true,NULL),('d','Outside','d',true,NULL),('e','Disabled','e',false,NULL),
 ('f','Deleted','f',true,now()),('g','Suspended','g',true,NULL);
INSERT INTO tenant_members(tenant_id,user_id) VALUES (1,'a'),(2,'a'),(2,'b'),(3,'c'),(4,'d'),(2,'e'),(2,'f');
INSERT INTO tenant_members(tenant_id,user_id,status) VALUES (2,'g','suspended');
INSERT INTO organizations VALUES ('x',NULL),('y',NULL),('z',NULL),('deleted',now());
INSERT INTO organization_tenant_members(organization_id,tenant_id) VALUES
 ('x',1),('x',2),('y',1),('y',2),('y',3),('z',1),('z',4),('deleted',1),('deleted',4);
INSERT INTO kb_shares(knowledge_base_id,organization_id,source_tenant_id) VALUES
 ('kb','x',1),('kb','y',1),('another','z',1),('kb','deleted',1)`)

	h := NewManagementHTTP(fakeKnowledgeReader{&types.Knowledge{ID: "doc", TenantID: 1, KnowledgeBaseID: "kb"}},
		&fakeHTTPManager{}, fakeHTTPEffective{})
	h.IdentityStore = store.New(tx)
	router := gin.New()
	h.Register(router.Group("/acl"))
	check := func(params string, more bool, want ...string) {
		t.Helper()
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/acl/subjects?document_id=doc&"+params, nil))
		var result struct {
			Subjects []subjectCandidate `json:"subjects"`
			More     bool               `json:"has_more"`
		}
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &result) != nil {
			t.Fatalf("subjects: %d %s", rec.Code, rec.Body)
		}
		var got []string
		for _, item := range result.Subjects {
			got = append(got, item.ID)
		}
		if !slices.Equal(got, want) || result.More != more {
			t.Fatalf("%s: got %v more=%v, want %v more=%v", params, got, result.More, want, more)
		}
	}
	check("page_size=2", true, "a", "b")
	check("page_size=2&page=2", false, "c")
	check("q=sAME", false, "b", "c")
	check("q=b_1", false, "b")
	check("q=%25", false)
	exec("UPDATE kb_shares SET deleted_at=now() WHERE organization_id='x'")
	check("", false, "a", "b", "c")
	exec("DELETE FROM organization_tenant_members WHERE organization_id='y' AND tenant_id=1")
	check("", false, "a")
	exec("UPDATE kb_shares SET deleted_at=NULL WHERE organization_id='x'")
	check("", false, "a", "b")
	exec("DELETE FROM organization_tenant_members WHERE organization_id='x' AND tenant_id=2")
	check("", false, "a")
}
