//go:build enterprise

package acl

import (
	"context"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// newMockDB 构造带 sqlmock 的 gorm.DB。
//
// 使用 MatchExpectationsInOrder(false)：授权决策的查询顺序由继承链决定，
// 测试关注"最终判定结果"而非严格校验 SQL 执行次序。
func newMockDB(t *testing.T) (*gorm.DB, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatalf("sqlmock: %v", err)
	}
	// 不强制期望顺序：授权决策的查询次序由继承链决定，
	// 测试关注"最终判定结果"而非 SQL 执行次序。
	mock.MatchExpectationsInOrder(false)
	gdb, err := gorm.Open(postgres.New(postgres.Config{Conn: db}), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("gorm open: %v", err)
	}
	return gdb, mock
}

// chainCols 是 loadEntries 查询的列。
var chainCols = []string{"effect"}

// folderCols 是 folderChain 查询的列。
var folderCols = []string{"parent_id", "inherit_acl"}

// --- BR-01：deny 不受继承中断影响（评审 DR-04 发现的越权路径）---

// 场景：F1 有 deny（拒绝 A），F1 下 F2 设置 inherit_acl=false 并显式 allow A。
// 期望：403（父级 deny 仍然生效）。
// 若实现为"停止向上继承连 deny 一起丢弃"，则 A 可访问 → 越权。
func TestBR01_DenySurvivesInheritanceBreak(t *testing.T) {
	gdb, mock := newMockDB(t)
	defer func() { _ = gdb }()

	actor := ActorIdentity{TenantID: 1, UserID: "u-A"}
	res := Resource{Type: ResourceFolder, ID: "F2", TenantID: 1, KBID: "kb-1"}

	// folderChain：F2 → parent F1，inherit_acl=false
	mock.ExpectQuery(`SELECT parent_id, inherit_acl`).
		WithArgs("F2", int64(1), "kb-1").
		WillReturnRows(sqlmock.NewRows(folderCols).AddRow("F1", false))
	mock.ExpectQuery(`SELECT parent_id, inherit_acl`).
		WithArgs("F1", int64(1), "kb-1").
		WillReturnRows(sqlmock.NewRows(folderCols).AddRow("", true))

	// F2 自身的条目：显式 allow A
	mock.ExpectQuery(`SELECT effect`).
		WillReturnRows(sqlmock.NewRows(chainCols).AddRow("allow"))
	// F1 的条目：deny A（父级 deny）
	mock.ExpectQuery(`SELECT effect`).
		WillReturnRows(sqlmock.NewRows(chainCols).AddRow("deny"))
	// KB 的条目：无
	mock.ExpectQuery(`SELECT effect`).
		WillReturnRows(sqlmock.NewRows(chainCols))

	az := &pgAuthorizer{db: gdb}
	d, err := az.Authorize(context.Background(), actor, res, ActionView)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if d.Allowed {
		t.Errorf("BR-01 FAIL: 越权！父级 deny 被继承中断绕过。decision=%+v", d)
	}
	if d.Effect != EffectDeny {
		t.Errorf("BR-01: expected deny effect, got %q (source=%s)", d.Effect, d.Source)
	}
}

// 场景：继承未中断时，deny 正常生效。
func TestBR01_DenyNormalInheritance(t *testing.T) {
	gdb, mock := newMockDB(t)

	actor := ActorIdentity{TenantID: 1, UserID: "u-A"}
	res := Resource{Type: ResourceFolder, ID: "F2", TenantID: 1, KBID: "kb-1"}

	mock.ExpectQuery(`SELECT parent_id, inherit_acl`).
		WithArgs("F2", int64(1), "kb-1").
		WillReturnRows(sqlmock.NewRows(folderCols).AddRow("F1", true))
	mock.ExpectQuery(`SELECT parent_id, inherit_acl`).
		WithArgs("F1", int64(1), "kb-1").
		WillReturnRows(sqlmock.NewRows(folderCols).AddRow("", true))

	mock.ExpectQuery(`SELECT effect`).
		WillReturnRows(sqlmock.NewRows(chainCols).AddRow("allow"))
	mock.ExpectQuery(`SELECT effect`).
		WillReturnRows(sqlmock.NewRows(chainCols).AddRow("deny"))
	mock.ExpectQuery(`SELECT effect`).
		WillReturnRows(sqlmock.NewRows(chainCols))

	az := &pgAuthorizer{db: gdb}
	d, err := az.Authorize(context.Background(), actor, res, ActionView)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if d.Allowed {
		t.Errorf("FAIL: deny 应生效, got allowed (decision=%+v)", d)
	}
}

// --- AC-17：同主体同动作 allow + deny 并存 → deny 生效 ---

// 验证唯一索引含 effect 后，该场景可物理表达。
func TestAC17_SameSubjectAllowAndDenyCoexist(t *testing.T) {
	gdb, mock := newMockDB(t)

	actor := ActorIdentity{TenantID: 1, UserID: "u-A"}
	res := Resource{Type: ResourceKnowledge, ID: "doc-1", TenantID: 1, KBID: "kb-1"}

	// knowledge 查 folder_id
	mock.ExpectQuery(`SELECT folder_id`).
		WillReturnRows(sqlmock.NewRows([]string{"folder_id"}).AddRow(nil))
	// doc-1 自身：allow + deny 并存
	mock.ExpectQuery(`SELECT effect`).
		WillReturnRows(sqlmock.NewRows(chainCols).
			AddRow("allow").
			AddRow("deny"))
	// KB 层：无
	mock.ExpectQuery(`SELECT effect`).
		WillReturnRows(sqlmock.NewRows(chainCols))

	az := &pgAuthorizer{db: gdb}
	d, err := az.Authorize(context.Background(), actor, res, ActionView)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if d.Allowed {
		t.Errorf("AC-17 FAIL: 同主体 allow+deny 并存时应 deny 生效, got allowed")
	}
	if d.Effect != EffectDeny {
		t.Errorf("AC-17: expected deny, got %q", d.Effect)
	}
}

// --- BR-12：仅存在 deny 不应导致全员失权 ---

// 场景：文档只有一条 deny（针对用户 B），用户 A 无任何条目。
// 期望：A 仍可访问（按 view 默认允许），B 被拒。
// 若实现为"存在任何条目即算已配置 → 默认拒绝"，则 A 会失权（运维陷阱）。
func TestBR12_DenyOnlyDoesNotBlockOthers(t *testing.T) {
	gdb, mock := newMockDB(t)

	// 用户 A：无任何条目
	actorA := ActorIdentity{TenantID: 1, UserID: "u-A"}
	res := Resource{Type: ResourceKnowledge, ID: "doc-1", TenantID: 1, KBID: "kb-1"}

	mock.ExpectQuery(`SELECT folder_id`).
		WillReturnRows(sqlmock.NewRows([]string{"folder_id"}).AddRow(nil))
	mock.ExpectQuery(`SELECT effect`).
		WillReturnRows(sqlmock.NewRows(chainCols))
	mock.ExpectQuery(`SELECT effect`).
		WillReturnRows(sqlmock.NewRows(chainCols))

	az := &pgAuthorizer{db: gdb}
	d, err := az.Authorize(context.Background(), actorA, res, ActionView)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !d.Allowed {
		t.Errorf("BR-12 FAIL: 用户 A 无条目应按默认允许（view），got denied: %s", d.Reason)
	}
	if d.Source != "default" {
		t.Errorf("BR-12: expected source=default, got %q", d.Source)
	}
}

// --- 动作默认值 ---

func TestActionDefaults(t *testing.T) {
	// view / edit / retrieve 默认允许（沿用 KB 级，保证存量零行为变更）
	for _, a := range []Action{ActionView, ActionEdit, ActionRetrieve} {
		if !a.DefaultAllowed() {
			t.Errorf("%s 应默认允许", a)
		}
	}
	// download / print / share 默认关闭（关键安全默认值）
	for _, a := range []Action{ActionDownload, ActionPrint, ActionShare} {
		if a.DefaultAllowed() {
			t.Errorf("%s 应默认关闭", a)
		}
	}
}

// --- 前置动作检查（EX-09）---

func TestPrerequisiteCheck(t *testing.T) {
	cases := []struct {
		action    Action
		hasPrereq bool
		prereq    Action
	}{
		{ActionDownload, true, ActionView},
		{ActionPrint, true, ActionView},
		{ActionShare, true, ActionView},
		{ActionEdit, true, ActionView},
		{ActionManage, true, ActionView},
		{ActionView, false, ""},
		{ActionRetrieve, false, ""},
	}
	for _, c := range cases {
		p, ok := c.action.RequiresPrerequisite()
		if ok != c.hasPrereq {
			t.Errorf("%s: hasPrereq=%v, want %v", c.action, ok, c.hasPrereq)
		}
		if ok && p != c.prereq {
			t.Errorf("%s: prereq=%s, want %s", c.action, p, c.prereq)
		}
	}
}

// --- 动作与类型白名单 ---

func TestValidation(t *testing.T) {
	for _, a := range []Action{
		ActionView, ActionDownload, ActionPrint, ActionEdit,
		ActionManage, ActionShare, ActionRetrieve,
	} {
		if !a.Valid() {
			t.Errorf("%s 应合法", a)
		}
	}
	if Action("bogus").Valid() {
		t.Error("非法动作应被拒绝")
	}
	for _, s := range []SubjectType{
		SubjectUser, SubjectGroup, SubjectDepartment, SubjectTenantAll,
	} {
		if !s.Valid() {
			t.Errorf("%s 应合法", s)
		}
	}
	if SubjectType("bogus").Valid() {
		t.Error("非法主体类型应被拒绝")
	}
	for _, r := range []ResourceType{ResourceKB, ResourceFolder, ResourceKnowledge} {
		if !r.Valid() {
			t.Errorf("%s 应合法", r)
		}
	}
	if ResourceType("bogus").Valid() {
		t.Error("非法资源类型应被拒绝")
	}
}

// --- 主体展开 ---

func TestSubjectClauses(t *testing.T) {
	az := &pgAuthorizer{}
	got := az.subjectClauses(ActorIdentity{
		UserID:        "u-1",
		GroupIDs:      []string{"g-1", "g-2"},
		DepartmentIDs: []string{"d-1"},
	})
	want := []string{
		"user:u-1",
		"group:g-1", "group:g-2",
		"department:d-1",
		"tenant_all:",
	}
	if len(got) != len(want) {
		t.Fatalf("subjectClauses: got %d, want %d: %v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("subjectClauses[%d]: got %q, want %q", i, got[i], want[i])
		}
	}
}

// --- 文件夹链防循环引用 ---

func TestFolderChainCycleProtection(t *testing.T) {
	gdb, mock := newMockDB(t)

	// F1 → F2 → F1（循环）
	mock.ExpectQuery(`SELECT parent_id, inherit_acl`).
		WithArgs("F1", int64(1), "kb-1").
		WillReturnRows(sqlmock.NewRows(folderCols).AddRow("F2", true))
	mock.ExpectQuery(`SELECT parent_id, inherit_acl`).
		WithArgs("F2", int64(1), "kb-1").
		WillReturnRows(sqlmock.NewRows(folderCols).AddRow("F1", true))

	az := &pgAuthorizer{db: gdb}
	chain, err := az.folderChain(context.Background(), 1, "kb-1", "F1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// 循环应被 seen 集合截断，深度不超过 2。
	if len(chain) > 2 {
		t.Errorf("FAIL: 循环引用未截断，chain 长度=%d", len(chain))
	}
}
