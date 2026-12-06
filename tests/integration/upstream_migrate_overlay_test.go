package database

import (
	"os"
	"testing"
)

// The runner uses paths relative to the application root, as in the server.
func TestDocumentACLUpstreamSchemaFixture(t *testing.T) {
	dsn := os.Getenv("WEKNORA_ACL_UPSTREAM_DSN")
	if dsn == "" {
		t.Fatal("WEKNORA_ACL_UPSTREAM_DSN must name a disposable database")
	}
	workingDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(workingDir) })
	if err := os.Chdir("../.."); err != nil {
		t.Fatal(err)
	}
	if err := RunMigrationsWithOptions(dsn, MigrationOptions{AutoRecoverDirty: false}); err != nil {
		t.Fatal(err)
	}
}
