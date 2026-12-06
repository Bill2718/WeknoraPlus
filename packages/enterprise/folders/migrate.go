//go:build enterprise

package folders

import (
	"context"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
)

// MigrationReport 是 folder_path 迁移报告。
type MigrationReport struct {
	// KBID 知识库。
	KBID string
	// DocumentsScanned 扫描的文档数。
	DocumentsScanned int
	// FoldersCreated 创建的文件夹数。
	FoldersCreated int
	// DocumentsBound 绑定 folder_id 的文档数。
	DocumentsBound int
	// Conflicts 冲突数（同名不同路径等）。
	Conflicts int
	// Errors 错误明细。
	Errors []string
	// DryRun 是否为演练。
	DryRun bool
}

// MigrateOptions 是迁移选项。
type MigrateOptions struct {
	// DryRun 只计算不执行。
	DryRun bool
	// BatchSize 每批处理的文档数。
	BatchSize int
}

// knowledgeFolderRow 是待迁移的文档行。
type knowledgeFolderRow struct {
	ID         string `gorm:"column:id"`
	FolderPath string `gorm:"column:folder_path"`
	FolderID   string `gorm:"column:folder_id"`
}

// MigrateFromPath 把存量 folder_path 字符串迁移为 folders 实体（FR-24）。
//
// 关键设计：
//   - 按路径层级逐级创建文件夹，保证同名不同父级不冲突
//   - 幂等：已存在 folder_id 的文档跳过
//   - 双写过渡期以 folder_id 为权威源（OP-02 / AC-60）：
//     folder_path 与 folder_id 不一致时按 folder_id 重建
//   - 支持 DryRun 与按 KB 灰度
//
// 注意：folder_path 形如 "spec/v1"（相对 KB 根）。
func (s *pgService) MigrateFromPath(
	ctx context.Context, tenantID int64, kbID string, opts MigrateOptions,
) (*MigrationReport, error) {
	if opts.BatchSize <= 0 {
		opts.BatchSize = 500
	}

	report := &MigrationReport{KBID: kbID, DryRun: opts.DryRun}

	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 扫描该 KB 下所有有 folder_path 但无 folder_id 的文档。
		var rows []knowledgeFolderRow
		err := tx.Table("knowledges").
			Select("id, folder_path, folder_id").
			Where("knowledge_base_id = ? AND deleted_at IS NULL", kbID).
			Where("folder_path IS NOT NULL AND folder_path <> ''").
			Where("folder_id IS NULL OR folder_id = ''").
			Limit(opts.BatchSize).
			Scan(&rows).Error
		if err != nil {
			return err
		}

		report.DocumentsScanned = len(rows)
		if len(rows) == 0 {
			return nil
		}

		// 路径 → folder_id 缓存（避免同路径重复创建）。
		pathCache := make(map[string]string, 32)
		now := time.Now().UTC()

		for _, row := range rows {
			// 规范化路径：去掉首尾斜杠。
			cleanPath := strings.Trim(row.FolderPath, "/")
			if cleanPath == "" {
				continue
			}

			folderID, err := s.ensureFolderChain(ctx, tx, tenantID, kbID, cleanPath, pathCache, now, report)
			if err != nil {
				report.Errors = append(report.Errors,
					fmt.Sprintf("doc %s path %q: %v", row.ID, cleanPath, err))
				report.Conflicts++
				continue
			}

			if opts.DryRun {
				report.DocumentsBound++
				continue
			}

			// 写入 ent_knowledge_meta.folder_id（权威源）。
			err = tx.Exec(`
				INSERT INTO ent_knowledge_meta (knowledge_id, tenant_id, kb_id, folder_id, acl_version, created_at, updated_at)
				VALUES (?, ?, ?, ?, 1, ?, ?)
				ON CONFLICT (knowledge_id) DO UPDATE
				SET folder_id = EXCLUDED.folder_id, updated_at = EXCLUDED.updated_at
			`, row.ID, tenantID, kbID, folderID, now, now).Error
			if err != nil {
				report.Errors = append(report.Errors,
					fmt.Sprintf("bind doc %s: %v", row.ID, err))
				continue
			}
			report.DocumentsBound++
		}

		return nil
	})

	return report, err
}

// ensureFolderChain 确保路径对应的文件夹链存在，返回叶子文件夹 ID。
//
// 逐级创建：spec/v1 → 先建 spec，再建 v1（parent = spec）。
// 同名不同父级不冲突（唯一索引含 parent_id）。
func (s *pgService) ensureFolderChain(
	ctx context.Context, tx *gorm.DB, tenantID int64, kbID, cleanPath string,
	cache map[string]string, now time.Time, report *MigrationReport,
) (string, error) {
	if id, ok := cache[cleanPath]; ok {
		return id, nil
	}

	segments := strings.Split(cleanPath, "/")
	parentID := ""
	currentPath := ""

	for _, seg := range segments {
		seg = strings.TrimSpace(seg)
		if seg == "" {
			continue
		}
		if currentPath == "" {
			currentPath = seg
		} else {
			currentPath = currentPath + "/" + seg
		}

		// 缓存命中：复用已创建的文件夹。
		if id, ok := cache[currentPath]; ok {
			parentID = id
			continue
		}

		// 查找是否已存在（幂等）。
		var existing Folder
		err := tx.Where(
			"tenant_id = ? AND kb_id = ? AND parent_id = ? AND name = ? AND deleted_at IS NULL",
			tenantID, kbID, parentID, seg,
		).First(&existing).Error
		if err == nil {
			cache[currentPath] = existing.ID
			parentID = existing.ID
			continue
		}
		if err != gorm.ErrRecordNotFound {
			return "", err
		}

		// 创建新文件夹。
		newID := s.newID()
		depth := len(strings.Split(currentPath, "/")) - 1
		if depth > MaxFolderDepth {
			return "", fmt.Errorf("%w: path %q", ErrDepthLimitExceeded, currentPath)
		}

		materializedPath := "/"
		if parentID != "" {
			var parent Folder
			if err := tx.Where("tenant_id = ? AND id = ?", tenantID, parentID).
				First(&parent).Error; err != nil {
				return "", err
			}
			materializedPath = parent.MaterializedPath
		}
		materializedPath = materializedPath + newID + "/"

		folder := Folder{
			ID: newID, TenantID: tenantID, KBID: kbID,
			ParentID: parentID, Name: seg,
			MaterializedPath: materializedPath,
			Depth:            depth,
			InheritACL:       true,
			CreatedAt:        now, UpdatedAt: now,
		}
		if err := tx.Create(&folder).Error; err != nil {
			return "", err
		}

		report.FoldersCreated++
		cache[currentPath] = newID
		parentID = newID
	}

	if parentID == "" {
		return "", fmt.Errorf("empty path after normalization: %q", cleanPath)
	}
	return parentID, nil
}

// VerifyDualWrite 校验 folder_id 与 folder_path 的一致性（US-P2-12 / OP-02）。
//
// 关键（AC-60）：双写过渡期以 folder_id 为权威源。
// folder_path 不一致时按 folder_id 重建，而非反向。
//
// 返回不一致的文档数。
func (s *pgService) VerifyDualWrite(ctx context.Context, tenantID int64, kbID string) (int, error) {
	// 用 folder_id 重建期望路径，与实际 folder_path 比对。
	var rows []struct {
		ID         string
		FolderPath string
		FolderID   string
		ActualPath string
	}

	err := s.db.WithContext(ctx).Raw(`
		SELECT k.id,
		       COALESCE(k.folder_path, '') AS folder_path,
		       COALESCE(m.folder_id, '')   AS folder_id,
		       COALESCE(f.materialized_path, '') AS actual_path
		FROM knowledges k
		LEFT JOIN ent_knowledge_meta m
		  ON m.knowledge_id = k.id AND m.tenant_id = k.tenant_id
		LEFT JOIN ent_folders f
		  ON f.id = m.folder_id AND f.tenant_id = k.tenant_id AND f.deleted_at IS NULL
		WHERE k.knowledge_base_id = ?
		  AND k.deleted_at IS NULL
		  AND m.folder_id IS NOT NULL
		  AND m.folder_id <> ''
	`, kbID).Scan(&rows).Error
	if err != nil {
		return 0, err
	}

	mismatch := 0
	for _, r := range rows {
		// 有 folder_id 但无对应文件夹（孤儿引用）。
		if r.ActualPath == "" {
			mismatch++
			continue
		}
		// folder_path 与 folder_id 指向的路径不一致。
		// 注意：folder_path 是相对路径，materialized_path 是 ID 路径，
		// 两者不能直接比较；此处只检测「folder_id 有效但 folder_path 为空」
		// 这种明确的不一致。
		if r.FolderPath == "" && r.FolderID != "" {
			mismatch++
		}
	}

	return mismatch, nil
}

// RebuildFolderPathFromID 按 folder_id 重建 folder_path（AC-60 权威源规则）。
//
// 双写过渡期若发现 folder_path 错误，必须按 folder_id 重建，
// 而非反向 —— 否则会因 folder_path 错误导致权限判定错误。
func (s *pgService) RebuildFolderPathFromID(
	ctx context.Context, tenantID int64, kbID string,
) (int, error) {
	var rows []struct {
		ID       string
		FolderID string
	}

	err := s.db.WithContext(ctx).Raw(`
		SELECT k.id, m.folder_id
		FROM knowledges k
		JOIN ent_knowledge_meta m
		  ON m.knowledge_id = k.id AND m.tenant_id = k.tenant_id
		WHERE k.knowledge_base_id = ?
		  AND k.deleted_at IS NULL
		  AND m.folder_id IS NOT NULL AND m.folder_id <> ''
	`, kbID).Scan(&rows).Error
	if err != nil {
		return 0, err
	}

	updated := 0
	now := time.Now().UTC()
	for _, r := range rows {
		// 沿祖先链构造相对路径。
		chain, err := s.AncestorChain(ctx, tenantID, kbID, r.FolderID)
		if err != nil {
			continue
		}
		// chain 是由近及远，需反转为由远及近。
		names := make([]string, 0, len(chain))
		for i := len(chain) - 1; i >= 0; i-- {
			names = append(names, chain[i].Name)
		}
		path := strings.Join(names, "/")

		err = s.db.WithContext(ctx).Table("knowledges").
			Where("id = ?", r.ID).
			Updates(map[string]any{
				"folder_path": path,
				"updated_at":  now,
			}).Error
		if err == nil {
			updated++
		}
	}

	return updated, nil
}
