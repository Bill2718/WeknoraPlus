package migration

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestPostgresMigrations(t *testing.T) {
	dsn, source := os.Getenv("WEKNORA_ACL_TEST_DSN"), os.Getenv("WEKNORA_ACL_MIGRATION_DIR")
	if dsn == "" || source == "" {
		t.Skip("run tests/integration/test_migration_runner.sh")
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
	sql, err := os.ReadFile(filepath.Join(source, "000001_document_acl.up.sql"))
	if err != nil {
		t.Fatal(err)
	}
	broken := t.TempDir()
	badSQL := strings.Replace(string(sql), "COMMIT;", "SELECT no_such_acl_function();\nCOMMIT;", 1)
	if badSQL == string(sql) {
		t.Fatal("missing migration terminator")
	}
	if err := os.WriteFile(filepath.Join(broken, "000001_document_acl.up.sql"), []byte(badSQL), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Apply(context.Background(), db, os.DirFS(broken)); err == nil {
		t.Fatal("invalid migration unexpectedly succeeded")
	}
	var markerCount int64
	if err := db.Raw("SELECT count(*) FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='knowledges' AND column_name='acl_protected'").Scan(&markerCount).Error; err != nil || markerCount != 0 {
		t.Fatalf("failed migration was not rolled back: %d %v", markerCount, err)
	}
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); results <- Apply(context.Background(), db, os.DirFS(source)) }()
	}
	wg.Wait()
	close(results)
	for err := range results {
		if err != nil {
			t.Fatalf("concurrent apply: %v", err)
		}
	}
	if err := Apply(context.Background(), db, os.DirFS(source)); err != nil {
		t.Fatalf("repeat apply: %v", err)
	}
	var count int64
	if err := db.Raw("SELECT count(*) FROM acl_schema_migrations WHERE version=1").Scan(&count).Error; err != nil || count != 1 {
		t.Fatalf("migration tracking: %d %v", count, err)
	}
	if err := Apply(context.Background(), db, os.DirFS(broken)); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("modified migration accepted: %v", err)
	}
}
