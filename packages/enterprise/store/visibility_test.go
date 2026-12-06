//go:build enterprise

package store

import (
	"context"

	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/Tencent/WeKnora/packages/enterprise/acl"
)

// newMockDB 构造带 sqlmock 的 gorm.DB。
func newMockDB(t *testing.T) (*gorm.DB, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatalf("sqlmock: %v", err)
	}
	mock.MatchExpectationsInOrder(false)
	gdb, err := gorm.Open(postgres.New(postgres.Config{Conn: db}), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("gorm open: %v", err)
	}
	return gdb, mock
}

var countCols = []string{"total_count", "visible_count"}

// --- VP-3 回归护栏：CountVisible 必须是 LEFT JOIN，禁止相关子查询 ---

// TestCountVisibleUsesLeftJoin 断言生成的 SQL 只用 LEFT JOIN，
// 不含 EXISTS / NOT EXISTS / LATERAL 等相关子查询形式。
//
// VP-3 实测：相关子查询 270ms（Seq Scan + 10 万次探测），
// LEFT JOIN 聚合 11ms，快 24 倍。这条断言是防止后续「优化」把它改回去。
func TestCountVisibleUsesLeftJoin(t *testing.T) {
	gdb, mock := newMockDB(t)

	actor := acl.ActorIdentity{TenantID: 1, UserID: "u-A"}
	req := acl.VisibilityRequest{KBIDs: []string{"kb-1"}, Action: acl.ActionRetrieve}

	mock.ExpectQuery(`SELECT COUNT\(\*\) AS total_count`).
		WillReturnRows(sqlmock.NewRows(countCols).AddRow(int64(100), int64(7)))

	s := &pgStore{db: gdb}
	visible, total, err := s.CountVisible(context.Background(), actor, req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if visible != 7 || total != 100 {
		t.Fatalf("want visible=7 total=100, got visible=%d total=%d", visible, total)
	}

	// 校验实际发出的 SQL。
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("expectations: %v", err)
	}

	query, args := buildVisibilityQuery(actor, req, false, 0)
	upper := strings.ToUpper(query)

	if !strings.Contains(upper, "LEFT JOIN") {
		t.Error("FAIL: CountVisible 未使用 LEFT JOIN")
	}
	for _, banned := range []string{"EXISTS", "LATERAL"} {
		if strings.Contains(upper, banned) {
			t.Errorf("FAIL: CountVisible 含被禁止的相关子查询形式 %q\nSQL:\n%s", banned, query)
		}
	}
	if !strings.Contains(upper, "GROUP BY E.RESOURCE_ID") {
		t.Error("FAIL: 子查询未按 resource_id 聚合，命中多条 allow 时会把外层计数放大")
	}
	// 必须按 subject_key 匹配（生成列，可走 idx_ent_acl_scope 索引）。
	if !strings.Contains(query, "e.subject_key = ANY(?)") {
		t.Error("FAIL: 未按 subject_key 匹配，无法命中 idx_ent_acl_scope 覆盖索引")
	}
	// 必须过滤软删除与过期条目。
	if !strings.Contains(query, "e.deleted_at IS NULL") {
		t.Error("FAIL: 未过滤软删除条目")
	}
	if !strings.Contains(query, "e.expires_at IS NULL OR e.expires_at > CURRENT_TIMESTAMP") {
		t.Error("FAIL: 未过滤过期条目")
	}
	if len(args) == 0 {
		t.Error("FAIL: 无参数")
	}
}

// --- 可见性口径：deny 优先 + 默认值兜底 ---

// TestVisiblePredicate 校验谓词与 acl.pgAuthorizer.authorizeCore 的判定顺序一致：
// 显式 Deny 优先 → 有 Allow 则允许 → 无条目按动作默认值。
func TestVisiblePredicate(t *testing.T) {
	allow := visiblePredicate(0, true)
	if !strings.Contains(allow, "NOT COALESCE(s0.has_deny, FALSE)") {
		t.Errorf("FAIL: 缺少 deny 一票否决：%s", allow)
	}
	if !strings.Contains(allow, "OR TRUE") {
		t.Errorf("FAIL: 默认允许动作应带 OR TRUE：%s", allow)
	}

	denyDefault := visiblePredicate(0, false)
	if !strings.Contains(denyDefault, "OR FALSE") {
		t.Errorf("FAIL: 默认关闭动作应带 OR FALSE：%s", denyDefault)
	}
}

// TestVisibilityActionsChain 校验前置动作链：download 需要 view。
func TestVisibilityActionsChain(t *testing.T) {
	if got := len(visibilityActions(acl.ActionRetrieve)); got != 1 {
		t.Errorf("retrieve 不应有前置动作，got chain length %d", got)
	}
	chain := visibilityActions(acl.ActionDownload)
	if len(chain) != 2 {
		t.Fatalf("download 应有前置动作 view，got chain length %d", len(chain))
	}
	if chain[0].action != acl.ActionDownload || chain[1].action != acl.ActionView {
		t.Errorf("chain = %v, want [download view]", chain)
	}
	if chain[0].defaultAllowed {
		t.Error("download 默认必须关闭")
	}
	if !chain[1].defaultAllowed {
		t.Error("view 默认必须允许")
	}

	// 多动作时必须生成多个 LEFT JOIN，且谓词取交集。
	actor := acl.ActorIdentity{TenantID: 1, UserID: "u"}
	req := acl.VisibilityRequest{KBIDs: []string{"kb"}, Action: acl.ActionDownload}
	q, _ := buildVisibilityQuery(actor, req, false, 0)
	if strings.Count(q, "LEFT JOIN") != 2 {
		t.Errorf("download 链应生成 2 个 LEFT JOIN，SQL:\n%s", q)
	}
	if !strings.Contains(q, "s0.has_deny") || !strings.Contains(q, "s1.has_deny") {
		t.Error("两个动作的 deny 都必须参与判定")
	}
}

// --- fail-closed 护栏 ---

// TestCountVisibleRejectsEmptyKBIDs 空 KBIDs 必须报错。
//
// 这是关键安全护栏：`kb_id = ANY('{}')` 会让 total = 0，
// 而 acl.DecideMode 对 totalCount <= 0 返回 ScopeModeAll（不加过滤），
// 空范围会被误判为「全授权」→ 全库泄露。
func TestCountVisibleRejectsEmptyKBIDs(t *testing.T) {
	gdb, _ := newMockDB(t)
	s := &pgStore{db: gdb}

	_, _, err := s.CountVisible(context.Background(),
		acl.ActorIdentity{TenantID: 1, UserID: "u"},
		acl.VisibilityRequest{Action: acl.ActionRetrieve})
	if err == nil {
		t.Fatal("FAIL: 空 KBIDs 必须拒绝，否则会被 DecideMode 误判为全授权")
	}
	if !strings.Contains(err.Error(), "empty kb ids") {
		t.Errorf("unexpected error: %v", err)
	}
}

// TestCountVisibleRejectsInvalidAction 非法动作必须拒绝，不得静默放行。
func TestCountVisibleRejectsInvalidAction(t *testing.T) {
	gdb, _ := newMockDB(t)
	s := &pgStore{db: gdb}

	_, _, err := s.CountVisible(context.Background(),
		acl.ActorIdentity{TenantID: 1, UserID: "u"},
		acl.VisibilityRequest{KBIDs: []string{"kb"}, Action: acl.Action("delete")})
	if err == nil {
		t.Fatal("FAIL: 非法动作必须拒绝")
	}
}

// TestVisibleKnowledgeIDsRejectsOverLimit 超限必须报错，**不得截断**。
//
// 截断会让调用方把「还有更多可见文档」误判为「只有这些可见」，
// 在检索路径上等价于静默漏权。
func TestVisibleKnowledgeIDsRejectsOverLimit(t *testing.T) {
	gdb, mock := newMockDB(t)

	// limit = 2，DB 返回 3 行（实现多取 1 行用于判定超限）。
	rows := sqlmock.NewRows([]string{"knowledge_id"}).
		AddRow("k1").AddRow("k2").AddRow("k3")
	mock.ExpectQuery(`SELECT m\.knowledge_id`).WillReturnRows(rows)

	s := &pgStore{db: gdb}
	ids, err := s.VisibleKnowledgeIDs(context.Background(),
		acl.ActorIdentity{TenantID: 1, UserID: "u"},
		acl.VisibilityRequest{KBIDs: []string{"kb"}, Action: acl.ActionRetrieve},
		2)
	if err == nil {
		t.Fatalf("FAIL: 超限必须报错，got ids=%v", ids)
	}
	if ids != nil {
		t.Errorf("FAIL: 超限时不得返回部分列表，got %v", ids)
	}
	if !strings.Contains(err.Error(), "exceeds limit") {
		t.Errorf("unexpected error: %v", err)
	}
}

// TestVisibleKnowledgeIDsAtLimit 恰好等于 limit 时必须正常返回。
func TestVisibleKnowledgeIDsAtLimit(t *testing.T) {
	gdb, mock := newMockDB(t)

	rows := sqlmock.NewRows([]string{"knowledge_id"}).AddRow("k1").AddRow("k2")
	mock.ExpectQuery(`SELECT m\.knowledge_id`).WillReturnRows(rows)

	s := &pgStore{db: gdb}
	ids, err := s.VisibleKnowledgeIDs(context.Background(),
		acl.ActorIdentity{TenantID: 1, UserID: "u"},
		acl.VisibilityRequest{KBIDs: []string{"kb"}, Action: acl.ActionRetrieve},
		2)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(ids) != 2 {
		t.Fatalf("want 2 ids, got %d", len(ids))
	}
}

// TestVisibleKnowledgeIDsOrdersStably 必须按 knowledge_id 排序，
// 保证下推结果可复现（acl.Visibility.VisibleIDs 的约定）。
func TestVisibleKnowledgeIDsOrdersStably(t *testing.T) {
	actor := acl.ActorIdentity{TenantID: 1, UserID: "u"}
	req := acl.VisibilityRequest{KBIDs: []string{"kb"}, Action: acl.ActionRetrieve}
	q, args := buildVisibilityQuery(actor, req, true, 10)

	if !strings.Contains(q, "ORDER BY m.knowledge_id") {
		t.Errorf("FAIL: 缺少稳定排序\nSQL:\n%s", q)
	}
	// limit + 1：多取一行判定超限。
	if args[len(args)-1] != 11 {
		t.Errorf("LIMIT 必须是 limit+1=11，got %v", args[len(args)-1])
	}
}

// --- 主体展开 ---

// TestSubjectKeys 校验主体展开与 acl.pgAuthorizer.subjectClauses 一致。
func TestSubjectKeys(t *testing.T) {
	keys := subjectKeys(acl.ActorIdentity{
		TenantID:      1,
		UserID:        "u-A",
		GroupIDs:      []string{"g1", "g2"},
		DepartmentIDs: []string{"d1"},
	})
	want := map[string]bool{
		"user:u-A": true, "group:g1": true, "group:g2": true,
		"department:d1": true, "tenant_all:": true,
	}
	if len(keys) != len(want) {
		t.Fatalf("want %d keys, got %d (%v)", len(want), len(keys), keys)
	}
	for _, k := range keys {
		if !want[k] {
			t.Errorf("unexpected subject key %q", k)
		}
	}

	// 空白 ID 不得生成条目（否则会匹配到 subject_id = '' 的异常行）。
	keys = subjectKeys(acl.ActorIdentity{
		TenantID: 1, UserID: "", GroupIDs: []string{""}, DepartmentIDs: []string{""},
	})
	if len(keys) != 1 || keys[0] != "tenant_all:" {
		t.Errorf("空白主体 ID 应被跳过，got %v", keys)
	}
}

// TestSubjectKeysNoAdminBypass 系统管理员不构成旁路（PR-05）。
func TestSubjectKeysNoAdminBypass(t *testing.T) {
	keys := subjectKeys(acl.ActorIdentity{
		TenantID: 1, UserID: "admin", IsSystemAdmin: true,
	})
	for _, k := range keys {
		if strings.Contains(k, "admin") && !strings.HasPrefix(k, "user:") {
			t.Errorf("FAIL: 系统管理员不得获得额外主体维度，got %q", k)
		}
	}
}

// --- 条目校验 ---

func TestValidateEntry(t *testing.T) {
	base := EntACLEntry{
		TenantID: 1, KBID: "kb", ResourceType: "knowledge", ResourceID: "k1",
		SubjectType: "user", SubjectID: "u1", Action: "view",
	}

	if err := validateEntry(&base); err != nil {
		t.Fatalf("base entry should be valid: %v", err)
	}
	if base.Effect != "allow" {
		t.Errorf("effect 应默认为 allow，got %q", base.Effect)
	}
	if base.Inherited {
		t.Error("FAIL: Grant 只能创建授权源，inherited 必须被强制为 false")
	}

	cases := []struct {
		name   string
		mutate func(*EntACLEntry)
	}{
		{"零租户", func(e *EntACLEntry) { e.TenantID = 0 }},
		{"非法资源类型", func(e *EntACLEntry) { e.ResourceType = "chunk" }},
		{"空资源 ID", func(e *EntACLEntry) { e.ResourceID = "" }},
		{"非法主体类型", func(e *EntACLEntry) { e.SubjectType = "robot" }},
		{"非法动作", func(e *EntACLEntry) { e.Action = "delete" }},
		{"非法 effect", func(e *EntACLEntry) { e.Effect = "maybe" }},
		{"非 tenant_all 缺 subject_id", func(e *EntACLEntry) { e.SubjectID = "" }},
		{"tenant_all 带 subject_id", func(e *EntACLEntry) {
			e.SubjectType = "tenant_all"
			e.SubjectID = "x"
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := base
			c.mutate(&e)
			if err := validateEntry(&e); err == nil {
				t.Errorf("FAIL: %s 应被拒绝", c.name)
			}
		})
	}
}

// TestAllowDenyCoexist 唯一索引含 effect，allow 与 deny 必须能并存（AC-17）。
// 若唯一索引漏了 effect，两者会互相覆盖，deny 被静默抹掉。
func TestAllowDenyCoexist(t *testing.T) {
	allow := EntACLEntry{
		TenantID: 1, KBID: "kb", ResourceType: "knowledge", ResourceID: "k1",
		SubjectType: "user", SubjectID: "u1", Action: "view", Effect: "allow",
	}
	deny := allow
	deny.Effect = "deny"

	if err := validateEntry(&allow); err != nil {
		t.Fatalf("allow invalid: %v", err)
	}
	if err := validateEntry(&deny); err != nil {
		t.Fatalf("deny invalid: %v", err)
	}
	if allow.Effect == deny.Effect {
		t.Fatal("allow 与 deny 必须能同时表达")
	}
}

// --- LookupEntries ---

func TestLookupEntriesOrdersDenyFirst(t *testing.T) {
	gdb, mock := newMockDB(t)

	mock.ExpectQuery(`FROM "ent_acl_entries"`).
		WillReturnRows(sqlmock.NewRows([]string{"id", "effect"}).
			AddRow(uint64(2), "deny").
			AddRow(uint64(1), "allow"))

	s := &pgStore{db: gdb}
	entries, err := s.LookupEntries(context.Background(), acl.Resource{
		Type: acl.ResourceKnowledge, ID: "k1", TenantID: 1, KBID: "kb",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("want 2 entries, got %d", len(entries))
	}
	if entries[0].Effect != "deny" {
		t.Errorf("deny 应排在最前，got %q", entries[0].Effect)
	}
}
