//go:build enterprise

package store_test

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/Tencent/WeKnora/packages/enterprise/acl"
	entmigrations "github.com/Tencent/WeKnora/packages/enterprise/migrations"
	"github.com/Tencent/WeKnora/packages/enterprise/store"
)

// 集成测试需要真实 PostgreSQL。通过 ENT_TEST_DSN 开启：
//
//	ENT_TEST_DSN="host=127.0.0.1 port=55432 user=postgres dbname=weknora_ent sslmode=disable" \
//	  go test -tags enterprise ./packages/enterprise/store/... -run Integration -v
//
// 未设置 DSN 时全部跳过——单元测试（sqlmock）不依赖数据库。
func testDSN(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("ENT_TEST_DSN")
	if dsn == "" {
		t.Skip("ENT_TEST_DSN 未设置，跳过集成测试")
	}
	return dsn
}

func openDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(postgres.Open(testDSN(t)), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("gorm open: %v", err)
	}
	return db
}

// mustExec 执行 SQL，失败即 Fatal。
func mustExec(t *testing.T, db *gorm.DB, sql string, args ...any) {
	t.Helper()
	if err := db.Exec(sql, args...).Error; err != nil {
		t.Fatalf("exec %q: %v", firstLine(sql), err)
	}
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// seedBase 准备基线数据：1 个租户、1 个 KB、10 万篇文档。
func seedBase(t *testing.T, db *gorm.DB) {
	t.Helper()
	ctx := context.Background()
	_ = ctx

	mustExec(t, db, `TRUNCATE ent_acl_entries, ent_knowledge_meta,
	                          ent_folders, ent_knowledge_folder_map,
	                          ent_groups, ent_group_members, ent_group_closure,
	                          ent_revisions, ent_derived_from, knowledges,
	                          knowledge_bases RESTART IDENTITY CASCADE`)

	mustExec(t, db, `INSERT INTO knowledge_bases
	                     (id, name, tenant_id, creator_id,
	                      embedding_model_id, summary_model_id, rerank_model_id)
	                 VALUES ('kb-1', 'KB One', 1, 'owner-1', 'emb', 'sum', 'rerank')`)

	// 10 万篇文档。id 形如 k-0000001，便于按区间构造场景。
	mustExec(t, db, `INSERT INTO knowledges
	                     (id, tenant_id, knowledge_base_id, type, title, source)
	                 SELECT 'k-' || lpad(i::text, 7, '0'), 1, 'kb-1', 'file',
	                        'doc ' || i, 'local'
	                 FROM generate_series(1, 100000) AS i`)
}

// ---------------------------------------------------------------------------
// 1) 迁移执行器
// ---------------------------------------------------------------------------

func TestIntegration_MigrationsUpAndIdempotent(t *testing.T) {
	db := openDB(t)
	runner := entmigrations.NewRunner(db)

	applied, err := runner.Up(context.Background())
	if err != nil {
		t.Fatalf("first Up: %v", err)
	}
	if len(applied) != 6 {
		t.Fatalf("want 6 migrations applied, got %d (%v)", len(applied), applied)
	}

	// 幂等重跑：必须 0 个被再次应用。
	applied2, err := runner.Up(context.Background())
	if err != nil {
		t.Fatalf("second Up: %v", err)
	}
	if len(applied2) != 0 {
		t.Fatalf("FAIL: 幂等重跑不应再应用任何版本，got %v", applied2)
	}

	status, err := runner.Status(context.Background())
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	for _, st := range status {
		if !st.Applied {
			t.Errorf("version %s 未应用", st.Version)
		}
		if st.Drift {
			t.Errorf("version %s checksum 漂移", st.Version)
		}
	}
}

// TestIntegration_NoUpstreamAlter 断言企业迁移没有改动任何上游表结构（D-06）。
func TestIntegration_NoUpstreamAlter(t *testing.T) {
	db := openDB(t)

	// 上游 knowledges 不应出现企业字段。
	for _, col := range []string{"creator_id", "folder_id", "security_level", "acl_version"} {
		var cnt int64
		if err := db.Raw(
			`SELECT COUNT(*) FROM information_schema.columns
			 WHERE table_name = 'knowledges' AND column_name = ?`, col,
		).Scan(&cnt).Error; err != nil {
			t.Fatalf("query columns: %v", err)
		}
		if cnt != 0 {
			t.Errorf("FAIL(D-06): 上游 knowledges 出现了企业列 %s", col)
		}
	}

	// 企业表必须全部带 ent_ 前缀。
	var tables []string
	if err := db.Raw(
		`SELECT tablename FROM pg_tables
		 WHERE schemaname = 'public' AND tablename LIKE '%acl%'`,
	).Scan(&tables).Error; err != nil {
		t.Fatalf("query tables: %v", err)
	}
	for _, tb := range tables {
		if !strings.HasPrefix(tb, "ent_") {
			t.Errorf("FAIL: 非 ent_ 前缀的 ACL 表 %s", tb)
		}
	}
}

// TestIntegration_UniqueIndexIncludesEffect 唯一索引必须含 effect（AC-17）。
func TestIntegration_UniqueIndexIncludesEffect(t *testing.T) {
	db := openDB(t)

	var cols string
	if err := db.Raw(
		`SELECT array_to_string(array_agg(a.attname ORDER BY a.attnum), ',')
		 FROM pg_index i
		 JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = ANY(i.indkey)
		 WHERE i.indrelid = 'ent_acl_entries'::regclass AND i.indisunique`,
	).Scan(&cols).Error; err != nil {
		t.Fatalf("query index: %v", err)
	}
	if !strings.Contains(cols, "effect") {
		t.Fatalf("FAIL(AC-17): 唯一索引不含 effect，无法表达 allow+deny 并存。索引列：%s", cols)
	}
}

// ---------------------------------------------------------------------------
// 2) 存量回填
// ---------------------------------------------------------------------------

func TestIntegration_BackfillCreator(t *testing.T) {
	db := openDB(t)
	seedBase(t, db)

	s := store.NewACLStore(db)
	processed, err := s.BackfillCreator(context.Background(), 20000)
	if err != nil {
		t.Fatalf("backfill: %v", err)
	}
	if processed != 100000 {
		t.Fatalf("want 100000 processed, got %d", processed)
	}

	// 幂等：再跑一次应为 0。
	again, err := s.BackfillCreator(context.Background(), 20000)
	if err != nil {
		t.Fatalf("backfill again: %v", err)
	}
	if again != 0 {
		t.Fatalf("FAIL: 回填应幂等，第二次 got %d", again)
	}

	// creator_id 取自 KB 的 creator_id。
	var withCreator, pending int64
	if err := db.Raw(
		`SELECT COUNT(*) FILTER (WHERE creator_id = 'owner-1'),
		        COUNT(*) FILTER (WHERE claim_pending)
		 FROM ent_knowledge_meta`,
	).Scan(&[]struct {
		Count1 int64 `gorm:"column:count"`
	}{}).Error; err != nil {
		// 扫描到匿名结构不可靠，改用两次查询。
		_ = err
	}
	if err := db.Raw(
		`SELECT COUNT(*) FROM ent_knowledge_meta WHERE creator_id = 'owner-1'`,
	).Scan(&withCreator).Error; err != nil {
		t.Fatalf("count creator: %v", err)
	}
	if err := db.Raw(
		`SELECT COUNT(*) FROM ent_knowledge_meta WHERE claim_pending`,
	).Scan(&pending).Error; err != nil {
		t.Fatalf("count pending: %v", err)
	}
	if withCreator != 100000 {
		t.Errorf("want 100000 docs with creator, got %d", withCreator)
	}
	if pending != 0 {
		t.Errorf("KB 有 creator_id 时不应有 claim_pending，got %d", pending)
	}
}

// ---------------------------------------------------------------------------
// 3) 可见性口径
// ---------------------------------------------------------------------------

// TestIntegration_DefaultAllowKeepsBehavior 验证 AC-15 / FR-19：
// 未配置任何 ACL 时，retrieve 默认允许 → visible == total → DecideMode = ScopeModeAll，
// 行为与改造前完全一致。
func TestIntegration_DefaultAllowKeepsBehavior(t *testing.T) {
	db := openDB(t)
	seedBase(t, db)
	s := store.NewACLStore(db)
	if _, err := s.BackfillCreator(context.Background(), 50000); err != nil {
		t.Fatalf("backfill: %v", err)
	}

	visible, total, err := s.CountVisible(context.Background(),
		acl.ActorIdentity{TenantID: 1, UserID: "u-A"},
		acl.VisibilityRequest{KBIDs: []string{"kb-1"}, Action: acl.ActionRetrieve})
	if err != nil {
		t.Fatalf("count: %v", err)
	}
	if total != 100000 {
		t.Fatalf("want total=100000, got %d", total)
	}
	if visible != total {
		t.Fatalf("FAIL(AC-15): 未配置 ACL 时必须全可见，got visible=%d total=%d", visible, total)
	}

	mode := acl.DecideMode(visible, total, acl.DefaultModeConfig())
	if mode != acl.ScopeModeAll {
		t.Fatalf("FAIL(AC-15): 期望 ScopeModeAll，got %s", mode)
	}
}

// TestIntegration_DenyWinsAndDefaultClosed 验证：
//   - download 默认关闭：只有显式 allow 的文档可见
//   - 显式 deny 一票否决（AC-17 / PR-02）
func TestIntegration_DenyWinsAndDefaultClosed(t *testing.T) {
	db := openDB(t)
	seedBase(t, db)
	s := store.NewACLStore(db)
	if _, err := s.BackfillCreator(context.Background(), 50000); err != nil {
		t.Fatalf("backfill: %v", err)
	}

	// 1000 篇文档显式 allow download（用户 u-A）。
	mustExec(t, db, `INSERT INTO ent_acl_entries
	                     (tenant_id, kb_id, resource_type, resource_id,
	                      subject_type, subject_id, action, effect, inherited)
	                 SELECT 1, 'kb-1', 'knowledge', 'k-' || lpad(i::text, 7, '0'),
	                        'user', 'u-A', 'download', 'allow', FALSE
	                 FROM generate_series(1, 1000) AS i`)
	// 其中前 10 篇同时有 deny（allow + deny 并存，唯一索引含 effect 使其可表达）。
	mustExec(t, db, `INSERT INTO ent_acl_entries
	                     (tenant_id, kb_id, resource_type, resource_id,
	                      subject_type, subject_id, action, effect, inherited)
	                 SELECT 1, 'kb-1', 'knowledge', 'k-' || lpad(i::text, 7, '0'),
	                        'user', 'u-A', 'download', 'deny', FALSE
	                 FROM generate_series(1, 10) AS i`)
	// 前置动作 view 也必须满足（download 需要 view）：给同一批授权 view。
	mustExec(t, db, `INSERT INTO ent_acl_entries
	                     (tenant_id, kb_id, resource_type, resource_id,
	                      subject_type, subject_id, action, effect, inherited)
	                 SELECT 1, 'kb-1', 'knowledge', 'k-' || lpad(i::text, 7, '0'),
	                        'user', 'u-A', 'view', 'allow', FALSE
	                 FROM generate_series(1, 1000) AS i`)

	actor := acl.ActorIdentity{TenantID: 1, UserID: "u-A"}

	visible, total, err := s.CountVisible(context.Background(), actor,
		acl.VisibilityRequest{KBIDs: []string{"kb-1"}, Action: acl.ActionDownload})
	if err != nil {
		t.Fatalf("count: %v", err)
	}
	if total != 100000 {
		t.Fatalf("want total=100000, got %d", total)
	}
	if visible != 990 {
		t.Fatalf("FAIL: want visible=990 (1000 allow - 10 deny), got %d", visible)
	}

	// retrieve 默认允许：只有 deny 的 10 篇不可见。
	visible, _, err = s.CountVisible(context.Background(), actor,
		acl.VisibilityRequest{KBIDs: []string{"kb-1"}, Action: acl.ActionRetrieve})
	if err != nil {
		t.Fatalf("count retrieve: %v", err)
	}
	// download 的 deny 不影响 retrieve（动作独立），因此应为全可见。
	if visible != 100000 {
		t.Fatalf("FAIL: retrieve 的 deny 来自 download 动作，不应影响 retrieve，got %d", visible)
	}

	// 物化可见 ID（download 口径）：990 个，必须稳定升序。
	ids, err := s.VisibleKnowledgeIDs(context.Background(), actor,
		acl.VisibilityRequest{KBIDs: []string{"kb-1"}, Action: acl.ActionDownload}, 2000)
	if err != nil {
		t.Fatalf("materialize: %v", err)
	}
	if len(ids) != 990 {
		t.Fatalf("want 990 ids, got %d", len(ids))
	}
	for i := 1; i < len(ids); i++ {
		if ids[i-1] >= ids[i] {
			t.Fatalf("FAIL: 可见 ID 必须严格升序（稳定可复现），%s >= %s", ids[i-1], ids[i])
		}
	}

	// 超限必须报错，不得截断。
	if _, err := s.VisibleKnowledgeIDs(context.Background(), actor,
		acl.VisibilityRequest{KBIDs: []string{"kb-1"}, Action: acl.ActionDownload}, 100); err == nil {
		t.Fatal("FAIL: 超限必须报错")
	}
}

// ---------------------------------------------------------------------------
// 4) 继承物化与 BR-01
// ---------------------------------------------------------------------------

// TestIntegration_FolderInheritanceAndBR01 验证：
//   - 文件夹级授权物化到文档级（读路径只 JOIN 文档级条目）
//   - inherit_acl = false 只中断 allow 的继承，不中断 deny（BR-01）
func TestIntegration_FolderInheritanceAndBR01(t *testing.T) {
	db := openDB(t)
	seedBase(t, db)
	s := store.NewACLStore(db)
	if _, err := s.BackfillCreator(context.Background(), 50000); err != nil {
		t.Fatalf("backfill: %v", err)
	}

	mustExec(t, db, `INSERT INTO ent_folders
	                     (id, tenant_id, kb_id, parent_id, name, materialized_path, depth)
	                 VALUES ('F1', 1, 'kb-1', '', 'root', '/F1/', 0),
	                        ('F2', 1, 'kb-1', 'F1', 'sub', '/F1/F2/', 1)`)
	// F1 下 100 篇，F2 下 100 篇。
	mustExec(t, db, `UPDATE ent_knowledge_meta SET folder_id = 'F1'
	                 WHERE knowledge_id IN (
	                     SELECT 'k-' || lpad(i::text, 7, '0') FROM generate_series(1, 100) AS i)`)
	mustExec(t, db, `UPDATE ent_knowledge_meta SET folder_id = 'F2'
	                 WHERE knowledge_id IN (
	                     SELECT 'k-' || lpad(i::text, 7, '0') FROM generate_series(101, 200) AS i)`)

	actor := acl.ActorIdentity{TenantID: 1, UserID: "u-A"}

	// F1 授予用户组 g1 的 download（默认关闭，便于观察继承效果）。
	if _, err := s.Grant(context.Background(), store.EntACLEntry{
		TenantID: 1, KBID: "kb-1", ResourceType: "folder", ResourceID: "F1",
		SubjectType: "group", SubjectID: "g1", Action: "download", Effect: "allow",
	}); err != nil {
		t.Fatalf("grant folder: %v", err)
	}

	// 物化结果：F1 子树内 200 篇文档都应有 inherited 条目。
	var derived int64
	if err := db.Raw(
		`SELECT COUNT(DISTINCT resource_id) FROM ent_acl_entries
		 WHERE resource_type = 'knowledge' AND inherited = TRUE AND deleted_at IS NULL`,
	).Scan(&derived).Error; err != nil {
		t.Fatalf("count derived: %v", err)
	}
	if derived != 200 {
		t.Fatalf("FAIL: F1 子树应物化 200 篇，got %d", derived)
	}

	withGroup := acl.ActorIdentity{TenantID: 1, UserID: "u-A", GroupIDs: []string{"g1"}}
	visible, _, err := s.CountVisible(context.Background(), withGroup,
		acl.VisibilityRequest{KBIDs: []string{"kb-1"}, Action: acl.ActionDownload})
	if err != nil {
		t.Fatalf("count: %v", err)
	}
	if visible != 200 {
		t.Fatalf("want visible=200 (F1 子树), got %d", visible)
	}

	// 不在 g1 的用户看不到任何文档（download 默认关闭）。
	visible, _, err = s.CountVisible(context.Background(), actor,
		acl.VisibilityRequest{KBIDs: []string{"kb-1"}, Action: acl.ActionDownload})
	if err != nil {
		t.Fatalf("count: %v", err)
	}
	if visible != 0 {
		t.Fatalf("FAIL: 非 g1 成员应可见 0 篇，got %d", visible)
	}

	// --- BR-01：F2 断开继承，但 F1 的 deny 仍然生效 ---
	if _, err := s.Grant(context.Background(), store.EntACLEntry{
		TenantID: 1, KBID: "kb-1", ResourceType: "folder", ResourceID: "F2",
		SubjectType: "group", SubjectID: "g1", Action: "download", Effect: "allow",
	}); err != nil {
		t.Fatalf("grant F2 allow: %v", err)
	}
	// F1 显式 deny g1。
	if _, err := s.Grant(context.Background(), store.EntACLEntry{
		TenantID: 1, KBID: "kb-1", ResourceType: "folder", ResourceID: "F1",
		SubjectType: "group", SubjectID: "g1", Action: "download", Effect: "deny",
	}); err != nil {
		t.Fatalf("grant F1 deny: %v", err)
	}
	// F2 断开继承。
	if _, err := s.SetInheritACL(context.Background(),
		acl.Resource{Type: acl.ResourceFolder, ID: "F2", TenantID: 1, KBID: "kb-1"},
		false); err != nil {
		t.Fatalf("set inherit false: %v", err)
	}

	// 期望：F1 的 deny 是全局否决，不受 F2 继承中断影响 → 200 篇全部不可见。
	// 若实现为「停止继承连 deny 一起丢弃」，F2 的 100 篇会重新可见 → 越权。
	visible, _, err = s.CountVisible(context.Background(), withGroup,
		acl.VisibilityRequest{KBIDs: []string{"kb-1"}, Action: acl.ActionDownload})
	if err != nil {
		t.Fatalf("count after break: %v", err)
	}
	if visible != 0 {
		t.Fatalf("FAIL(BR-01): 越权！父级 deny 被继承中断绕过，visible=%d（应为 0）", visible)
	}
}

// ---------------------------------------------------------------------------
// 5) 版本围栏
// ---------------------------------------------------------------------------

func TestIntegration_FenceBumpsOnMutation(t *testing.T) {
	db := openDB(t)
	seedBase(t, db)
	s := store.NewACLStore(db)
	if _, err := s.BackfillCreator(context.Background(), 50000); err != nil {
		t.Fatalf("backfill: %v", err)
	}

	ctx := context.Background()
	before, err := s.CurrentFence(ctx, 1, []string{"kb-1"})
	if err != nil {
		t.Fatalf("fence: %v", err)
	}
	if before != 1 {
		t.Fatalf("初始围栏应为 1，got %d", before)
	}

	fence, err := s.Grant(ctx, store.EntACLEntry{
		TenantID: 1, KBID: "kb-1", ResourceType: "knowledge", ResourceID: "k-0000001",
		SubjectType: "user", SubjectID: "u-A", Action: "view", Effect: "allow",
	})
	if err != nil {
		t.Fatalf("grant: %v", err)
	}
	if fence <= before {
		t.Fatalf("FAIL: Grant 必须递增围栏，before=%d after=%d", before, fence)
	}

	// Revoke 也必须递增。
	var entryID uint64
	if err := db.Raw(
		`SELECT id FROM ent_acl_entries
		 WHERE resource_id = 'k-0000001' AND deleted_at IS NULL LIMIT 1`,
	).Scan(&entryID).Error; err != nil {
		t.Fatalf("find entry: %v", err)
	}
	if err := s.Revoke(ctx, 1, entryID); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	after, err := s.CurrentFence(ctx, 1, []string{"kb-1"})
	if err != nil {
		t.Fatalf("fence after revoke: %v", err)
	}
	if after <= fence {
		t.Fatalf("FAIL: Revoke 必须递增围栏，before=%d after=%d", fence, after)
	}

	// 撤销不存在的条目必须报错（fail-closed），不得静默成功。
	if err := s.Revoke(ctx, 1, 999999999); err == nil {
		t.Fatal("FAIL: 撤销不存在的条目必须报错，否则调用方会误以为撤权已生效")
	}
}

// ---------------------------------------------------------------------------
// 6) 性能：LEFT JOIN 与执行计划
// ---------------------------------------------------------------------------

// TestIntegration_CountVisiblePlan 断言执行计划走 Hash Left Join，
// 且耗时在 G-08 目标（≤100ms）之内。
func TestIntegration_CountVisiblePlan(t *testing.T) {
	db := openDB(t)
	seedBase(t, db)
	s := store.NewACLStore(db)
	if _, err := s.BackfillCreator(context.Background(), 50000); err != nil {
		t.Fatalf("backfill: %v", err)
	}

	// 1% 可见率：1000 条文档级 allow。
	mustExec(t, db, `INSERT INTO ent_acl_entries
	                     (tenant_id, kb_id, resource_type, resource_id,
	                      subject_type, subject_id, action, effect, inherited)
	                 SELECT 1, 'kb-1', 'knowledge', 'k-' || lpad(i::text, 7, '0'),
	                        'user', 'u-A', 'download', 'allow', FALSE
	                 FROM generate_series(1, 1000) AS i`)
	mustExec(t, db, `ANALYZE ent_knowledge_meta`)
	mustExec(t, db, `ANALYZE ent_acl_entries`)

	actor := acl.ActorIdentity{TenantID: 1, UserID: "u-A"}
	req := acl.VisibilityRequest{KBIDs: []string{"kb-1"}, Action: acl.ActionDownload}

	// 计时（多次取中位数，避免首次规划的冷启动干扰）。
	const rounds = 5
	durations := make([]time.Duration, 0, rounds)
	for i := 0; i < rounds; i++ {
		start := time.Now()
		if _, _, err := s.CountVisible(context.Background(), actor, req); err != nil {
			t.Fatalf("count: %v", err)
		}
		durations = append(durations, time.Since(start))
	}
	median := durations[len(durations)/2]
	t.Logf("CountVisible 耗时（中位数，10 万文档 / 1%% 可见率）: %s", median)

	// G-08 目标 ≤100ms；VP-3 实测 LEFT JOIN 方案 11ms。
	if median > 100*time.Millisecond {
		t.Errorf("FAIL(G-08): CountVisible 耗时 %s 超出 100ms 目标", median)
	}

	// 打印执行计划，便于人工复核。
	plan, err := explainCountVisible(db, actor, req)
	if err != nil {
		t.Fatalf("explain: %v", err)
	}
	t.Logf("EXPLAIN (ANALYZE, BUFFERS):\n%s", plan)

	if !strings.Contains(plan, "Left Join") {
		t.Errorf("FAIL: 执行计划未出现 Left Join\n%s", plan)
	}
	if strings.Contains(plan, "SubPlan") {
		t.Errorf("FAIL: 执行计划出现 SubPlan（相关子查询），违反 VP-3 约束\n%s", plan)
	}
}

// explainCountVisible 用与 CountVisible 相同的 SQL 跑 EXPLAIN ANALYZE。
//
// 复刻 store 内部 SQL 的关键结构（LEFT JOIN 预聚合子查询），
// 避免为测试导出内部函数。
func explainCountVisible(
	db *gorm.DB, actor acl.ActorIdentity, req acl.VisibilityRequest,
) (string, error) {
	const sql = `
EXPLAIN (ANALYZE, BUFFERS)
SELECT COUNT(*) AS total_count,
       COUNT(*) FILTER (WHERE
           (NOT COALESCE(s0.has_deny, FALSE) AND (COALESCE(s0.has_allow, FALSE) OR FALSE))
       ) AS visible_count
FROM ent_knowledge_meta m
LEFT JOIN (
    SELECT e.resource_id,
           BOOL_OR(e.effect = 'allow') AS has_allow,
           BOOL_OR(e.effect = 'deny')  AS has_deny
    FROM ent_acl_entries e
    WHERE e.tenant_id = ?
      AND e.resource_type = 'knowledge'
      AND e.action = ?
      AND e.deleted_at IS NULL
      AND (e.expires_at IS NULL OR e.expires_at > CURRENT_TIMESTAMP)
      AND e.subject_key = ANY(?)
    GROUP BY e.resource_id
) s0 ON s0.resource_id = m.knowledge_id
WHERE m.tenant_id = ?
  AND m.kb_id = ANY(?)
  AND m.deleted_at IS NULL`

	keys := []string{"user:" + actor.UserID, "tenant_all:"}
	var rows []struct {
		Line string `gorm:"column:QUERY PLAN"`
	}
	if err := db.Raw(sql, actor.TenantID, string(req.Action), keys,
		actor.TenantID, req.KBIDs).Scan(&rows).Error; err != nil {
		return "", err
	}
	var sb strings.Builder
	for _, r := range rows {
		sb.WriteString(r.Line)
		sb.WriteString("\n")
	}
	return sb.String(), nil
}

// TestIntegration_MigrationsAreIdempotentOnRerun 校验「版本表丢失后重跑」也安全：
// SQL 全部使用 IF NOT EXISTS，重跑不报错。
func TestIntegration_MigrationsAreIdempotentOnRerun(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()

	runner := entmigrations.NewRunner(db)
	if _, err := runner.Up(ctx); err != nil {
		t.Fatalf("up: %v", err)
	}

	// 模拟版本表丢失（运维误操作）。
	mustExec(t, db, `DELETE FROM ent_schema_migrations`)

	applied, err := runner.Up(ctx)
	if err != nil {
		t.Fatalf("FAIL: 版本表丢失后重跑必须成功（SQL 全用 IF NOT EXISTS），got %v", err)
	}
	if len(applied) != 6 {
		t.Fatalf("want 6 re-applied, got %d", len(applied))
	}
}

// TestIntegration_LoadRejectsBadFileNames 校验 Load 的命名校验。
func TestIntegration_LoadRejectsBadFileNames(t *testing.T) {
	all, err := entmigrations.Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(all) != 6 {
		t.Fatalf("want 6 migrations, got %d", len(all))
	}
	for i, m := range all {
		if m.Checksum == "" {
			t.Errorf("migration %s 缺少 checksum", m.Version)
		}
		if m.DownSQL == "" {
			t.Errorf("migration %s 缺少 down 脚本", m.Version)
		}
		if i > 0 && all[i-1].Version >= m.Version {
			t.Errorf("迁移必须按版本升序，%s 出现在 %s 之后", all[i-1].Version, m.Version)
		}
	}
	// 编号段必须 ≥ 900001，与上游 000143+ 隔离。
	if all[0].Version < "900001" {
		t.Errorf("FAIL: 企业迁移编号必须 ≥ 900001，got %s", all[0].Version)
	}
	if got := fmt.Sprintf("%s_%s", all[0].Version, all[0].Name); !strings.Contains(got, "ent_") {
		t.Errorf("迁移名称应体现 ent_ 侧表，got %s", got)
	}
}
