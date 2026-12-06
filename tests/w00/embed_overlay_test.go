package router

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestW00EmbedFileRoute(t *testing.T) {
	base := t.TempDir()
	t.Setenv("LOCAL_STORAGE_BASE_DIR", base)
	defer func() { w00Restricted = false }()
	db, err := gorm.Open(sqlite.Open("file:w00-embed?mode=memory&cache=shared"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&types.StoredResource{}, &types.ResourceBinding{}, &types.KnowledgeBase{}, &types.Knowledge{}, &types.EmbedChannel{}))
	ch := &types.EmbedChannel{ID: "ch-w00", TenantID: 7, AgentID: "agent-w00", Enabled: true}
	require.NoError(t, db.Create(ch).Error)
	require.NoError(t, db.Create(&types.KnowledgeBase{ID: "kb-1", TenantID: 7}).Error)
	require.NoError(t, db.Create(&types.Knowledge{ID: "doc-w00", TenantID: 7, KnowledgeBaseID: "kb-1", Type: "file"}).Error)
	catalog := service.NewResourceCatalog(repository.NewResourceRepository(db))
	ref, err := catalog.Register(context.Background(), 7, "local://7/exports/chart.png", interfaces.ResourceRegistration{})
	require.NoError(t, err)
	require.NoError(t, catalog.Bind(context.Background(), ref, types.ResourceOwnerKnowledge, "doc-w00", "extracted_image"))
	full := filepath.Join(base, "7/exports/chart.png")
	require.NoError(t, os.MkdirAll(filepath.Dir(full), 0755))
	require.NoError(t, os.WriteFile(full, []byte("PRIVATE"), 0644))
	engine := embedFilesRouter(t, db, ch, catalog)
	w00Restricted = false
	require.Equal(t, http.StatusOK, embedFilesGet(t, engine, ch.ID, ref).Code)
	w00Restricted = true
	require.Equal(t, http.StatusNotFound, embedFilesGet(t, engine, ch.ID, ref).Code)
}
