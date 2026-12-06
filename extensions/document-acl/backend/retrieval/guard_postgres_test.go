package retrieval

import (
	"context"
	"os"
	"testing"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestPostgresPrefilterBeforeLimit(t *testing.T) {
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
	if err := db.Exec("CREATE TABLE retrieval_test_rows (knowledge_id text, score integer); INSERT INTO retrieval_test_rows VALUES ('secret', 100), ('permitted', 90), ('other',80)").Error; err != nil {
		t.Fatal(err)
	}
	type row struct {
		KnowledgeID string
		Score       int
	}
	query := func(ctx context.Context, ids []string) ([]row, error) {
		var rows []row
		err := db.WithContext(ctx).Table("retrieval_test_rows").Where("knowledge_id IN ?", ids).Order("score DESC").Limit(1).Find(&rows).Error
		return rows, err
	}
	check := func(_ context.Context, id string) (bool, error) { return id == "permitted", nil }
	got, err := Retrieve(context.Background(), Scope{KnowledgeIDs: []string{"permitted"}}, nil, query, func(r row) string { return r.KnowledgeID }, check)
	if err != nil || len(got) != 1 || got[0].KnowledgeID != "permitted" {
		t.Fatalf("authorized top result: %#v, %v", got, err)
	}
	var baseline []row
	if err := db.Table("retrieval_test_rows").Order("score DESC").Limit(1).Find(&baseline).Error; err != nil || len(baseline) != 1 || baseline[0].KnowledgeID != "secret" {
		t.Fatalf("fixture baseline: %#v, %v", baseline, err)
	}
}
