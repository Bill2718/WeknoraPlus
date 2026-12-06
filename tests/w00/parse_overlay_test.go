package service

import (
	"context"
	"os"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	pg "gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// W00 experiment: actual processChunks with native PostgreSQL repositories.
func TestW00ParseKeepsProtectedMarker(t *testing.T) {
	dsn := os.Getenv("WEKNORA_W00_POSTGRES_DSN")
	if dsn == "" {
		t.Fatal("WEKNORA_W00_POSTGRES_DSN must name a disposable database")
	}
	db, err := gorm.Open(pg.Open(dsn), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	defer sqlDB.Close()
	tx := db.Begin()
	require.NoError(t, tx.Error)
	defer tx.Rollback()
	require.NoError(t, tx.Exec("CREATE SCHEMA w00_parse").Error)
	require.NoError(t, tx.Exec("SET LOCAL search_path = w00_parse, public").Error)
	require.NoError(t, tx.AutoMigrate(&types.Knowledge{}, &types.Chunk{}, &types.ChunkRevision{}))
	require.NoError(t, tx.Exec("ALTER TABLE knowledges ADD COLUMN acl_protected boolean NOT NULL DEFAULT false").Error)
	repo := repository.NewKnowledgeRepository(tx)
	ctx := context.WithValue(context.Background(), types.TenantInfoContextKey, &types.Tenant{ID: 1})
	doc := &types.Knowledge{ID: "doc", TenantID: 1, KnowledgeBaseID: "kb", Type: "file", ParseStatus: types.ParseStatusProcessing}
	require.NoError(t, repo.CreateKnowledge(ctx, doc))
	require.NoError(t, tx.Exec("UPDATE knowledges SET acl_protected=true WHERE id='doc'").Error)
	svc := &knowledgeService{repo: repo, chunkRepo: repository.NewChunkRepository(tx), modelService: embedFailureModelService{}, graphEngine: parentChildGraphRepo{}, tenantRepo: parentChildTenantRepo{}, task: parentChildTaskEnqueuer{}}
	kb := &types.KnowledgeBase{ID: "kb", TenantID: 1}
	require.NoError(t, svc.processChunks(ctx, kb, doc, []types.ParsedChunk{{Content: "body", Seq: 0, Start: 0, End: 4}}))
	var count int64
	require.NoError(t, tx.Model(&types.Chunk{}).Where("knowledge_id=?", doc.ID).Count(&count).Error)
	require.EqualValues(t, 1, count)
	// A second parse replaces the first set of chunks.
	require.NoError(t, svc.processChunks(ctx, kb, doc, []types.ParsedChunk{{Content: "updated", Seq: 0, Start: 0, End: 7}}))
	require.NoError(t, tx.Model(&types.Chunk{}).Where("knowledge_id=?", doc.ID).Count(&count).Error)
	require.EqualValues(t, 1, count)
	var protected bool
	require.NoError(t, tx.Raw("SELECT acl_protected FROM knowledges WHERE id=?", doc.ID).Scan(&protected).Error)
	require.True(t, protected)
}
