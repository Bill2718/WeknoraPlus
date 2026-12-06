//go:build enterprise

// Package migrations 执行企业发行版数据库迁移。
//
// 设计要点（见架构决策 D-05）：
//   - 用注入的 *gorm.DB + //go:embed 的 SQL + 自有版本表 ent_schema_migrations 执行，
//     **不改上游 internal/database/migration.go**（其硬编码 file://migrations/versioned，
//     且 golang-migrate 单实例只支持单一 source）。
//   - SQL 权威副本在本包 sql/ 目录（go:embed 不能跨包）。
//     仓库根的 migrations/enterprise/ 只保留 README 指向前者，不放 SQL 副本
//     ——双份 SQL 必然漂移。
//   - 编号段 900001+，与上游 000143+ 隔离，上游升级不会与本段冲突。
//   - 幂等：已应用的版本跳过；SQL 本身全部使用 IF NOT EXISTS / IF EXISTS，
//     因此即使版本表丢失后重跑也不会报错。
package migrations

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"

	"gorm.io/gorm"
)

//go:embed sql/*.sql
var sqlFS embed.FS

// 迁移文件命名：<6 位版本号>_<名称>.<up|down>.sql
var fileNameRE = regexp.MustCompile(`^(\d{6})_([A-Za-z0-9_]+)\.(up|down)\.sql$`)

// advisoryLockKey 是企业迁移的互斥锁键。
// 多副本同时启动时，必须只有一个实例执行迁移，否则会出现
// 「两个实例都认为版本未应用」的竞态（CREATE TABLE IF NOT EXISTS 会掩盖
// 这个问题，但索引创建与数据回填会互相踩踏）。
const advisoryLockKey int64 = 0x454E54_4D4947 // "ENTMIG"

// ErrChecksumDrift 表示已应用迁移的 SQL 内容与当前文件不一致。
// 这意味着有人改了已上线的迁移文件——必须人工介入，不能自动重跑。
var ErrChecksumDrift = errors.New("enterprise migrations: checksum drift")

// ErrNoDownMigration 表示某个版本没有提供回滚脚本。
var ErrNoDownMigration = errors.New("enterprise migrations: no down migration")

// Migration 是一个迁移版本（up + 可选 down）。
type Migration struct {
	// Version 是 6 位版本号，如 "900001"。
	Version string
	// Name 是文件名中的名称部分，如 "ent_knowledge_meta"。
	Name string
	// UpSQL 是正向迁移 SQL。
	UpSQL string
	// DownSQL 是回滚 SQL，为空表示不支持回滚。
	DownSQL string
	// Checksum 是 UpSQL 的 SHA-256（hex），用于漂移检测。
	Checksum string
}

// AppliedMigration 是 ent_schema_migrations 中的一行。
type AppliedMigration struct {
	Version     string    `gorm:"column:version;primaryKey"`
	Name        string    `gorm:"column:name"`
	Checksum    string    `gorm:"column:checksum"`
	AppliedAt   time.Time `gorm:"column:applied_at"`
	ExecutionMS int64     `gorm:"column:execution_ms"`
}

// TableName 指定版本表名。
func (AppliedMigration) TableName() string { return "ent_schema_migrations" }

// Status 是单个版本的当前状态。
type Status struct {
	Version   string
	Name      string
	Applied   bool
	AppliedAt time.Time
	// Drift 为 true 表示已应用但文件内容已变。
	Drift bool
}

// Runner 执行企业迁移。
type Runner struct {
	db *gorm.DB
	// AllowDrift 为 true 时，checksum 不一致只告警不报错。
	// 仅用于本地开发，生产环境必须为 false。
	AllowDrift bool
	// Logger 接收执行日志，可为 nil。
	Logger func(format string, args ...any)
}

// NewRunner 构造执行器。db 必须是主库连接。
func NewRunner(db *gorm.DB) *Runner {
	return &Runner{db: db}
}

func (r *Runner) logf(format string, args ...any) {
	if r.Logger != nil {
		r.Logger(format, args...)
	}
}

// versionTableDDL 是版本表定义。
// 用 gorm 管理（而非 golang-migrate），因此不依赖 schema_migrations 表结构。
const versionTableDDL = `
CREATE TABLE IF NOT EXISTS ent_schema_migrations (
    version      VARCHAR(32)  PRIMARY KEY,
    name         VARCHAR(128) NOT NULL,
    checksum     VARCHAR(64)  NOT NULL,
    applied_at   TIMESTAMPTZ  NOT NULL DEFAULT CURRENT_TIMESTAMP,
    execution_ms BIGINT       NOT NULL DEFAULT 0
)`

// ensureVersionTable 创建版本表（幂等）。
func (r *Runner) ensureVersionTable(ctx context.Context) error {
	return r.db.WithContext(ctx).Exec(versionTableDDL).Error
}

// Load 从 embed FS 解析全部迁移，按版本号升序返回。
//
// 解析规则：
//   - 只接受 <版本号>_<名称>.<up|down>.sql
//   - 缺少 up 文件的版本直接报错（迁移不可执行）
//   - 同一版本出现多个 up 文件报错（命名冲突）
func Load() ([]Migration, error) {
	entries, err := fs.ReadDir(sqlFS, "sql")
	if err != nil {
		return nil, fmt.Errorf("read sql dir: %w", err)
	}

	byVersion := make(map[string]*Migration, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		m := fileNameRE.FindStringSubmatch(e.Name())
		if m == nil {
			return nil, fmt.Errorf("invalid migration file name %q "+
				"(want <6-digit-version>_<name>.<up|down>.sql)", e.Name())
		}
		version, name, dir := m[1], m[2], m[3]

		body, err := sqlFS.ReadFile(path.Join("sql", e.Name()))
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", e.Name(), err)
		}

		mig, ok := byVersion[version]
		if !ok {
			mig = &Migration{Version: version, Name: name}
			byVersion[version] = mig
		} else if mig.Name != name {
			return nil, fmt.Errorf("version %s has conflicting names: %q vs %q",
				version, mig.Name, name)
		}

		switch dir {
		case "up":
			if mig.UpSQL != "" {
				return nil, fmt.Errorf("version %s has multiple up files", version)
			}
			mig.UpSQL = string(body)
			mig.Checksum = checksumOf(body)
		case "down":
			mig.DownSQL = string(body)
		}
	}

	out := make([]Migration, 0, len(byVersion))
	for _, mig := range byVersion {
		if mig.UpSQL == "" {
			return nil, fmt.Errorf("version %s (%s) has no up migration", mig.Version, mig.Name)
		}
		out = append(out, *mig)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Version < out[j].Version })
	return out, nil
}

// checksumOf 计算 SQL 内容的 SHA-256。
// 先做归一化（去首尾空白、统一换行），避免编辑器换行符差异造成误报漂移。
func checksumOf(body []byte) string {
	normalized := strings.ReplaceAll(string(body), "\r\n", "\n")
	normalized = strings.TrimSpace(normalized)
	sum := sha256.Sum256([]byte(normalized))
	return hex.EncodeToString(sum[:])
}

// Up 应用全部未应用的迁移。
//
// 返回本次实际应用的版本列表（幂等重跑时返回空切片）。
// 整个过程持有 advisory lock，多副本并发启动时只有一个实例执行。
func (r *Runner) Up(ctx context.Context) ([]string, error) {
	all, err := Load()
	if err != nil {
		return nil, err
	}

	release, err := r.acquireLock(ctx)
	if err != nil {
		return nil, err
	}
	defer release()

	if err := r.ensureVersionTable(ctx); err != nil {
		return nil, fmt.Errorf("ensure version table: %w", err)
	}

	applied, err := r.appliedMap(ctx)
	if err != nil {
		return nil, err
	}

	var done []string
	for _, mig := range all {
		if rec, ok := applied[mig.Version]; ok {
			if rec.Checksum != mig.Checksum {
				if !r.AllowDrift {
					return done, fmt.Errorf("%w: version %s applied with checksum %s, file is %s",
						ErrChecksumDrift, mig.Version, rec.Checksum, mig.Checksum)
				}
				r.logf("[enterprise-migrations] WARN drift on %s (allowed)", mig.Version)
			}
			continue
		}

		start := time.Now()
		if err := r.runOne(ctx, mig); err != nil {
			return done, fmt.Errorf("apply %s_%s: %w", mig.Version, mig.Name, err)
		}
		elapsed := time.Since(start)
		r.logf("[enterprise-migrations] applied %s_%s in %s", mig.Version, mig.Name, elapsed)
		done = append(done, mig.Version)
	}

	return done, nil
}

// runOne 在单个事务内执行一个迁移并登记版本。
//
// 事务保证：SQL 与版本登记要么都成功要么都回滚，
// 不会出现「SQL 执行了但版本没记」导致重跑时重复执行的情况。
func (r *Runner) runOne(ctx context.Context, mig Migration) error {
	start := time.Now()
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec(mig.UpSQL).Error; err != nil {
			return err
		}
		rec := AppliedMigration{
			Version:     mig.Version,
			Name:        mig.Name,
			Checksum:    mig.Checksum,
			AppliedAt:   time.Now().UTC(),
			ExecutionMS: time.Since(start).Milliseconds(),
		}
		return tx.Create(&rec).Error
	})
}

// DownTo 回滚到 targetVersion 之前（不含 targetVersion 本身）。
//
// 例：DownTo(ctx, "900001") 会回滚 900006 → 900002，保留 900001。
// 回滚同样持有 advisory lock，且按版本降序执行。
func (r *Runner) DownTo(ctx context.Context, targetVersion string) ([]string, error) {
	all, err := Load()
	if err != nil {
		return nil, err
	}

	release, err := r.acquireLock(ctx)
	if err != nil {
		return nil, err
	}
	defer release()

	if err := r.ensureVersionTable(ctx); err != nil {
		return nil, fmt.Errorf("ensure version table: %w", err)
	}

	applied, err := r.appliedMap(ctx)
	if err != nil {
		return nil, err
	}

	var reverted []string
	// 降序：先回滚高版本，再回滚低版本（依赖顺序）。
	for i := len(all) - 1; i >= 0; i-- {
		mig := all[i]
		if mig.Version < targetVersion {
			break
		}
		if _, ok := applied[mig.Version]; !ok {
			continue
		}
		if mig.DownSQL == "" {
			return reverted, fmt.Errorf("%w: version %s (%s)",
				ErrNoDownMigration, mig.Version, mig.Name)
		}

		start := time.Now()
		err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := tx.Exec(mig.DownSQL).Error; err != nil {
				return err
			}
			return tx.Where("version = ?", mig.Version).
				Delete(&AppliedMigration{}).Error
		})
		if err != nil {
			return reverted, fmt.Errorf("revert %s_%s: %w", mig.Version, mig.Name, err)
		}
		r.logf("[enterprise-migrations] reverted %s_%s in %s",
			mig.Version, mig.Name, time.Since(start))
		reverted = append(reverted, mig.Version)
	}

	return reverted, nil
}

// Status 返回全部版本的应用状态。
func (r *Runner) Status(ctx context.Context) ([]Status, error) {
	all, err := Load()
	if err != nil {
		return nil, err
	}
	if err := r.ensureVersionTable(ctx); err != nil {
		return nil, fmt.Errorf("ensure version table: %w", err)
	}
	applied, err := r.appliedMap(ctx)
	if err != nil {
		return nil, err
	}

	out := make([]Status, 0, len(all))
	for _, mig := range all {
		st := Status{Version: mig.Version, Name: mig.Name}
		if rec, ok := applied[mig.Version]; ok {
			st.Applied = true
			st.AppliedAt = rec.AppliedAt
			st.Drift = rec.Checksum != mig.Checksum
		}
		out = append(out, st)
	}
	return out, nil
}

// Pending 返回尚未应用的迁移版本号。
func (r *Runner) Pending(ctx context.Context) ([]string, error) {
	all, err := Load()
	if err != nil {
		return nil, err
	}
	if err := r.ensureVersionTable(ctx); err != nil {
		return nil, fmt.Errorf("ensure version table: %w", err)
	}
	applied, err := r.appliedMap(ctx)
	if err != nil {
		return nil, err
	}

	var pending []string
	for _, mig := range all {
		if _, ok := applied[mig.Version]; !ok {
			pending = append(pending, mig.Version)
		}
	}
	return pending, nil
}

// appliedMap 读取已应用版本。
func (r *Runner) appliedMap(ctx context.Context) (map[string]AppliedMigration, error) {
	var rows []AppliedMigration
	if err := r.db.WithContext(ctx).Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("read ent_schema_migrations: %w", err)
	}
	out := make(map[string]AppliedMigration, len(rows))
	for _, row := range rows {
		out[row.Version] = row
	}
	return out, nil
}

// acquireLock 获取会话级 advisory lock，返回释放函数。
//
// 用独立连接持有锁：迁移 SQL 本身在 r.db 的其他连接上执行，
// 锁只起互斥作用，不影响事务边界。
func (r *Runner) acquireLock(ctx context.Context) (func(), error) {
	sqlDB, err := r.db.DB()
	if err != nil {
		return nil, fmt.Errorf("get *sql.DB: %w", err)
	}

	conn, err := sqlDB.Conn(ctx)
	if err != nil {
		return nil, fmt.Errorf("acquire conn: %w", err)
	}

	if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_lock($1)`, advisoryLockKey); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("acquire advisory lock: %w", err)
	}

	released := false
	release := func() {
		if released {
			return
		}
		released = true
		// 用独立超时 context：调用方的 ctx 可能已取消，但锁必须释放。
		unlockCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_, _ = conn.ExecContext(unlockCtx, `SELECT pg_advisory_unlock($1)`, advisoryLockKey)
		_ = conn.Close()
	}
	return release, nil
}

// Ping 校验数据库连接可用（供启动自检使用）。
func (r *Runner) Ping(ctx context.Context) error {
	sqlDB, err := r.db.DB()
	if err != nil {
		return err
	}
	var one int
	if err := sqlDB.QueryRowContext(ctx, `SELECT 1`).Scan(&one); err != nil {
		return err
	}
	if one != 1 {
		return fmt.Errorf("unexpected ping result %d", one)
	}
	return nil
}

// 确保 *sql.Conn 被引用（避免 sql 包在未使用时被裁剪）。
var _ = (*sql.Conn)(nil)
