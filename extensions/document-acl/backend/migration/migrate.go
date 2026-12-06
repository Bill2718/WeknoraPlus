// Package migration applies extension migrations independently of WeKnora's
// native migration version, without allowing a changed migration to pass.
package migration

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"gorm.io/gorm"
)

const migrationFile = "000001_document_acl.up.sql"
const migrationVersion = 1

// A dedicated transaction-scoped PostgreSQL advisory lock serializes both
// initial table creation and migrations across application instances.
const advisoryLock int64 = 0x574b41434c000001

type migrationRow struct {
	Version  int
	Checksum string
}

// Apply executes the known extension migration atomically. It is deliberately
// separate from application startup until the extension is integrated.
func Apply(ctx context.Context, db *gorm.DB, files fs.FS) error {
	if db == nil || files == nil {
		return errors.New("ACL migration requires database and files")
	}
	content, err := fs.ReadFile(files, migrationFile)
	if err != nil {
		return fmt.Errorf("read ACL migration: %w", err)
	}
	text := strings.TrimSpace(string(content))
	if !strings.HasPrefix(text, "BEGIN;\n") || !strings.HasSuffix(text, "\nCOMMIT;") {
		return errors.New("invalid ACL migration transaction wrapper")
	}
	body := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(text, "BEGIN;\n"), "\nCOMMIT;"))
	if body == "" {
		return errors.New("empty ACL migration")
	}
	digest := sha256.Sum256(content)
	checksum := hex.EncodeToString(digest[:])
	return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("SELECT pg_advisory_xact_lock(?)", advisoryLock).Error; err != nil {
			return fmt.Errorf("lock ACL migration: %w", err)
		}
		if err := tx.Exec("CREATE TABLE IF NOT EXISTS acl_schema_migrations (version integer PRIMARY KEY, checksum char(64) NOT NULL, applied_at timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP)").Error; err != nil {
			return fmt.Errorf("create ACL migration tracking: %w", err)
		}
		var row migrationRow
		err := tx.Table("acl_schema_migrations").Where("version = ?", migrationVersion).Take(&row).Error
		if err == nil {
			if row.Checksum != checksum {
				return errors.New("ACL migration checksum mismatch")
			}
			return nil
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return fmt.Errorf("read ACL migration tracking: %w", err)
		}
		if err := tx.Exec(body).Error; err != nil {
			return fmt.Errorf("apply ACL migration: %w", err)
		}
		if err := tx.Table("acl_schema_migrations").Create(map[string]interface{}{"version": migrationVersion, "checksum": checksum}).Error; err != nil {
			return fmt.Errorf("record ACL migration: %w", err)
		}
		return nil
	})
}
