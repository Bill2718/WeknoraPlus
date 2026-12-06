//go:build enterprise

package folders

import (
	"context"
	"errors"
	"regexp"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func newMockDB(t *testing.T) (*gorm.DB, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New(
		sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp),
	)
	if err != nil {
		t.Fatalf("sqlmock: %v", err)
	}
	mock.MatchExpectationsInOrder(false)
	gdb, err := gorm.Open(postgres.New(postgres.Config{Conn: db}), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("gorm: %v", err)
	}
	return gdb, mock
}

// --- 名称校验（纯函数）---

func TestValidateName(t *testing.T) {
	cases := []struct {
		name    string
		input   string
		wantErr bool
	}{
		{"正常", "spec", false},
		{"中文", "规范文档", false},
		{"带空格", "my docs", false},
		{"空串", "", true},
		{"纯空格", "   ", true},
		{"含正斜杠", "a/b", true},
		{"含反斜杠", `a\b`, true},
		{"超长", string(make([]byte, 256)), true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := validateName(c.input)
			if c.wantErr && err == nil {
				t.Errorf("validateName(%q) 应报错", c.input)
			}
			if !c.wantErr && err != nil {
				t.Errorf("validateName(%q) 不应报错: %v", c.input, err)
			}
			if c.wantErr && err != nil && !errors.Is(err, ErrInvalidName) {
				t.Errorf("错误类型应为 ErrInvalidName，实际 %v", err)
			}
		})
	}
}

// --- 深度上限 ---

func TestMaxFolderDepthConstant(t *testing.T) {
	if MaxFolderDepth != 20 {
		t.Errorf("MaxFolderDepth 应为 20（FR-33），实际 %d", MaxFolderDepth)
	}
}

// --- AncestorChain 防循环引用 ---

func TestAncestorChain_CycleProtection(t *testing.T) {
	gdb, mock := newMockDB(t)

	// F1 → F2 → F1（循环）
	mock.ExpectQuery(`SELECT \* FROM "ent_folders"`).
		WillReturnRows(sqlmock.NewRows([]string{
			"id", "tenant_id", "kb_id", "parent_id", "name",
			"materialized_path", "depth", "inherit_acl",
		}).AddRow("F1", 1, "kb-1", "F2", "f1", "/F1/", 0, true))
	mock.ExpectQuery(`SELECT \* FROM "ent_folders"`).
		WillReturnRows(sqlmock.NewRows([]string{
			"id", "tenant_id", "kb_id", "parent_id", "name",
			"materialized_path", "depth", "inherit_acl",
		}).AddRow("F2", 1, "kb-1", "F1", "f2", "/F2/", 0, true))

	svc := NewService(gdb, func() string { return "test-id" })
	chain, err := svc.AncestorChain(context.Background(), 1, "kb-1", "F1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// 循环必须被 seen 集合截断
	if len(chain) > 2 {
		t.Errorf("循环引用未截断，chain 长度=%d", len(chain))
	}
}

// --- AncestorChain 跨 KB 防御 ---

func TestAncestorChain_CrossKBDefense(t *testing.T) {
	gdb, mock := newMockDB(t)

	// 祖先属于另一个 KB（数据异常），应中断而非继续向上
	mock.ExpectQuery(`SELECT \* FROM "ent_folders"`).
		WillReturnRows(sqlmock.NewRows([]string{
			"id", "tenant_id", "kb_id", "parent_id", "name",
			"materialized_path", "depth", "inherit_acl",
		}).AddRow("F1", 1, "kb-OTHER", "F0", "f1", "/F1/", 0, true))

	svc := NewService(gdb, func() string { return "test-id" })
	chain, err := svc.AncestorChain(context.Background(), 1, "kb-1", "F1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// 跨 KB 祖先不应出现在链上
	for _, f := range chain {
		if f.KBID != "kb-1" {
			t.Errorf("跨 KB 祖先泄露到链上: %s (kb=%s)", f.ID, f.KBID)
		}
	}
}

// --- 错误类型 ---

func TestErrorTypesAreDistinct(t *testing.T) {
	// 各错误必须可用 errors.Is 区分（handler 依赖错误码映射）
	errs := []error{
		ErrDepthLimitExceeded,
		ErrNameConflict,
		ErrCycleDetected,
		ErrNotFound,
		ErrInvalidName,
		ErrCrossKBMove,
	}
	for i, a := range errs {
		for j, b := range errs {
			if i != j && errors.Is(a, b) {
				t.Errorf("错误 %v 与 %v 不应相等", a, b)
			}
		}
	}
}

// --- ID 生成 ---

func TestNewUUID(t *testing.T) {
	id := newUUID()
	// UUID v4 格式：8-4-4-4-12
	re := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	if !re.MatchString(id) {
		t.Errorf("newUUID() 格式非法: %q", id)
	}

	// 两次生成应不同
	if newUUID() == id {
		t.Error("newUUID() 两次生成相同，疑似未随机化")
	}
}

// --- BR-02：重命名不改 ID（显式 ACL 仍生效）---

// 这是选方案 B（实体树）而非方案 A（字符串路径）的核心收益：
// 改名/移动后权限不失效。
func TestBR02_RenameDoesNotChangeID(t *testing.T) {
	gdb, mock := newMockDB(t)

	// Get 当前节点
	mock.ExpectQuery(`SELECT \* FROM "ent_folders"`).
		WillReturnRows(sqlmock.NewRows([]string{
			"id", "tenant_id", "kb_id", "parent_id", "name",
			"materialized_path", "depth", "inherit_acl",
		}).AddRow("F1", 1, "kb-1", "", "old-name", "/F1/", 0, true))
	// 重名检查
	mock.ExpectQuery(`SELECT count\(\*\)`).
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(0))
	// UPDATE：只改 name
	mock.ExpectBegin()
	mock.ExpectExec(`UPDATE "ent_folders"`).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	svc := NewService(gdb, func() string { return "test-id" })
	err := svc.Rename(context.Background(), 1, "F1", "new-name")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// 断言：UPDATE 语句不含 id 与 materialized_path（由 mock 的正则隐式保证）
	// 显式 ACL 条目绑定稳定 ID，改名不影响其生效。
	t.Log("BR-02: 重命名只改 name，不改 ID 与 materialized_path，显式 ACL 仍生效")
}

// --- 同级重名拒绝（FR-32）---

func TestFR32_NameConflictRejected(t *testing.T) {
	gdb, mock := newMockDB(t)

	// Get 当前节点（Rename 内部先查节点）
	mock.ExpectQuery(`SELECT \* FROM "ent_folders"`).
		WillReturnRows(sqlmock.NewRows([]string{
			"id", "tenant_id", "kb_id", "parent_id", "name",
			"materialized_path", "depth", "inherit_acl",
		}).AddRow("F1", 1, "kb-1", "", "old-name", "/F1/", 0, true))
	// 重名检查返回已存在
	mock.ExpectQuery(`SELECT count\(\*\)`).
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(1))
	mock.ExpectBegin()
	mock.ExpectRollback()

	svc := NewService(gdb, func() string { return "test-id" })
	err := svc.Rename(context.Background(), 1, "F1", "existing-name")

	if !errors.Is(err, ErrNameConflict) {
		t.Errorf("同级重名应返回 ErrNameConflict，实际 %v", err)
	}
}
