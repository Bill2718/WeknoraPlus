package postgres

import (
	"context"
	"os"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	pg "gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// This tests a generated W00-only predicate, not a production policy.
func TestW00DriverPredicateBeforeTopK(t *testing.T) {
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
	require.NoError(t, tx.Exec("CREATE SCHEMA w00_driver").Error)
	require.NoError(t, tx.Exec("SET LOCAL search_path = w00_driver, public").Error)
	require.NoError(t, tx.Exec(`CREATE TABLE embeddings (
      id serial PRIMARY KEY, source_id text NOT NULL, source_type int NOT NULL,
      chunk_id text, knowledge_id text, knowledge_base_id text, tag_id text,
      content text, dimension int, embedding halfvec(3), is_enabled boolean)`).Error)
	require.NoError(t, tx.Exec(`CREATE TABLE w00_grants (knowledge_id text PRIMARY KEY)`).Error)
	require.NoError(t, tx.Exec(`CREATE INDEX embeddings_bm25_idx ON embeddings USING bm25 (id, content, knowledge_id, knowledge_base_id) WITH (key_field='id')`).Error)
	require.NoError(t, tx.Exec(`INSERT INTO embeddings(source_id,source_type,chunk_id,knowledge_id,knowledge_base_id,content,dimension,embedding,is_enabled) VALUES
      ('secret',0,'s','secret','kb','ubuntu ubuntu ubuntu ubuntu',3,'[1,0,0]',true),
      ('allowed',0,'a','allowed','kb','ubuntu guide',3,'[0.9,0.1,0]',true)`).Error)
	require.NoError(t, tx.Exec(`INSERT INTO w00_grants VALUES ('allowed')`).Error)
	repo := &pgRepository{db: tx}
	ctx := context.Background()
	params := types.RetrieveParams{Query: "ubuntu", Embedding: []float32{1, 0, 0}, TopK: 1, KnowledgeBaseIDs: []string{"kb"}}
	t.Run("keyword", func(t *testing.T) {
		hits, err := repo.KeywordsRetrieve(ctx, params)
		require.NoError(t, err)
		require.Len(t, hits, 1)
		require.Len(t, hits[0].Results, 1)
		require.Equal(t, "allowed", hits[0].Results[0].KnowledgeID)
	})
	t.Run("vector", func(t *testing.T) {
		hits, err := repo.VectorRetrieve(ctx, params)
		require.NoError(t, err)
		require.Len(t, hits, 1)
		require.Len(t, hits[0].Results, 1)
		require.Equal(t, "allowed", hits[0].Results[0].KnowledgeID)
	})
	require.NoError(t, tx.Exec("DELETE FROM w00_grants").Error)
	t.Run("empty", func(t *testing.T) {
		hits, err := repo.KeywordsRetrieve(ctx, params)
		require.NoError(t, err)
		require.Len(t, hits, 1)
		require.Empty(t, hits[0].Results)
		hits, err = repo.VectorRetrieve(ctx, params)
		require.NoError(t, err)
		require.Len(t, hits, 1)
		require.Empty(t, hits[0].Results)
	})
}
