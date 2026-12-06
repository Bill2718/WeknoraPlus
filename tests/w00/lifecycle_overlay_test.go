package repository

import (
	"context"
	"os"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// A W00 experiment on disposable PostgreSQL. It does not implement ACL.
func TestW00NativeLifecycleKeepsProtectedMarker(t *testing.T) {
	dsn := os.Getenv("WEKNORA_W00_POSTGRES_DSN")
	if dsn == "" {
		t.Fatal("WEKNORA_W00_POSTGRES_DSN must name a disposable database")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	defer sqlDB.Close()
	tx := db.Begin()
	require.NoError(t, tx.Error)
	defer tx.Rollback()
	require.NoError(t, tx.Exec("CREATE SCHEMA w00_lifecycle").Error)
	require.NoError(t, tx.Exec("SET LOCAL search_path = w00_lifecycle, public").Error)
	require.NoError(t, tx.AutoMigrate(&types.Knowledge{}, &types.Chunk{}))
	require.NoError(t, tx.Exec("ALTER TABLE knowledges ADD COLUMN acl_protected boolean NOT NULL DEFAULT false").Error)
	ctx := context.Background()
	knowledge := NewKnowledgeRepository(tx)
	require.NoError(t, knowledge.CreateKnowledge(ctx, &types.Knowledge{ID: "doc", TenantID: 1, KnowledgeBaseID: "kb", Type: "file"}))
	require.NoError(t, tx.Exec("UPDATE knowledges SET acl_protected=true WHERE id='doc'").Error)
	loaded, err := knowledge.GetKnowledgeByID(ctx, 1, "doc")
	require.NoError(t, err)
	loaded.Title = "parsed"
	require.NoError(t, knowledge.UpdateKnowledge(ctx, loaded))
	chunks := NewChunkRepository(tx)
	require.NoError(t, chunks.CreateChunks(ctx, []*types.Chunk{{ID: "chunk", TenantID: 1, KnowledgeID: "doc", KnowledgeBaseID: "kb", Content: "example", IsEnabled: true}}))
	require.NoError(t, chunks.DeleteChunksByKnowledgeID(ctx, 1, "doc"))
	var protected bool
	require.NoError(t, tx.Raw("SELECT acl_protected FROM knowledges WHERE id='doc'").Scan(&protected).Error)
	require.True(t, protected)
	require.NoError(t, knowledge.DeleteKnowledge(ctx, 1, "doc"))
	require.NoError(t, tx.Raw("SELECT acl_protected FROM knowledges WHERE id='doc'").Scan(&protected).Error)
	require.True(t, protected)
}
