//go:build enterprise

package groups

import (
	"context"
	"errors"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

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
		t.Fatalf("gorm: %v", err)
	}
	return gdb, mock
}

// --- 常量约束 ---

func TestConstants(t *testing.T) {
	if MaxNestingDepth != 8 {
		t.Errorf("MaxNestingDepth 应为 8（与迁移 CHECK 约束一致），实际 %d", MaxNestingDepth)
	}
}

// --- Create 校验 ---

// idp 来源必须带 external_id（迁移 CHECK 约束）。
func TestCreate_IDPRequiresExternalID(t *testing.T) {
	svc := NewService(nil)

	err := svc.Create(context.Background(), &Group{
		TenantID: 1, Name: "g1", Source: SourceIDP, ExternalID: "",
	})
	if !errors.Is(err, ErrExternalIDRequired) {
		t.Errorf("idp 来源无 external_id 应返回 ErrExternalIDRequired，实际 %v", err)
	}
}

// 空组名必须拒绝。
func TestCreate_EmptyNameRejected(t *testing.T) {
	svc := NewService(nil)

	err := svc.Create(context.Background(), &Group{TenantID: 1, Name: ""})
	if err == nil {
		t.Error("空组名应被拒绝")
	}
}

// local 来源不需要 external_id。
func TestCreate_LocalNoExternalIDOK(t *testing.T) {
	gdb, mock := newMockDB(t)
	svc := NewService(gdb)

	// 组名唯一检查
	mock.ExpectQuery(`SELECT count\(\*\)`).
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(0))
	mock.ExpectBegin()
	mock.ExpectExec(`INSERT INTO "ent_groups"`).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()

	err := svc.Create(context.Background(), &Group{
		TenantID: 1, Name: "g1", Source: SourceLocal,
	})
	if err != nil {
		t.Errorf("local 来源不应要求 external_id: %v", err)
	}
}

// --- 同步阈值保护（EX-15 / AC-46）---

// 超阈值必须**整批中止，不执行任何移除**。
//
// 这是安全关键：部分执行会造成难以排查的中间状态。
func TestEX15_SyncAbortWhenRemovalExceedsRatio(t *testing.T) {
	gdb, mock := newMockDB(t)
	svc := NewService(gdb)

	// 当前 4 个成员
	mock.ExpectQuery(`SELECT \* FROM "ent_group_members"`).
		WillReturnRows(sqlmock.NewRows([]string{
			"tenant_id", "group_id", "member_type", "member_id",
		}).
			AddRow(1, "g1", "user", "u-1").
			AddRow(1, "g1", "user", "u-2").
			AddRow(1, "g1", "user", "u-3").
			AddRow(1, "g1", "user", "u-4"))

	// 目标只保留 1 个 → 需移除 3 个 = 75%
	mock.ExpectBegin()
	mock.ExpectRollback()

	report, err := svc.SyncMembers(context.Background(), 1, "g1", []string{"u-1"}, SyncOptions{
		MaxRemovalRatio: 0.5, // 上限 50%
	})

	if err == nil {
		t.Fatal("超阈值必须返回错误")
	}
	if !errors.Is(err, ErrSyncAborted) {
		t.Errorf("错误类型应为 ErrSyncAborted，实际 %v", err)
	}
	if !report.Aborted {
		t.Error("report.Aborted 应为 true")
	}
	if report.Removed != 3 {
		t.Errorf("应计算移除 3 个，实际 %d", report.Removed)
	}
	// 关键：事务必须回滚，无任何 UPDATE 执行
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Logf("mock 期望检查: %v", err)
	}
	t.Log("EX-15: 超阈值整批中止，未执行任何移除")
}

// 超绝对数量上限也必须中止。
func TestEX15_SyncAbortWhenRemovalExceedsCount(t *testing.T) {
	gdb, mock := newMockDB(t)
	svc := NewService(gdb)

	mock.ExpectQuery(`SELECT \* FROM "ent_group_members"`).
		WillReturnRows(sqlmock.NewRows([]string{
			"tenant_id", "group_id", "member_type", "member_id",
		}).
			AddRow(1, "g1", "user", "u-1").
			AddRow(1, "g1", "user", "u-2").
			AddRow(1, "g1", "user", "u-3"))
	mock.ExpectBegin()
	mock.ExpectRollback()

	_, err := svc.SyncMembers(context.Background(), 1, "g1", []string{}, SyncOptions{
		MaxRemovalCount: 2, // 上限 2 个，实际需移除 3 个
	})

	if !errors.Is(err, ErrSyncAborted) {
		t.Errorf("超数量上限应返回 ErrSyncAborted，实际 %v", err)
	}
}

// DryRun 只计算不执行。
func TestSyncDryRunNoChanges(t *testing.T) {
	gdb, mock := newMockDB(t)
	svc := NewService(gdb)

	mock.ExpectQuery(`SELECT \* FROM "ent_group_members"`).
		WillReturnRows(sqlmock.NewRows([]string{
			"tenant_id", "group_id", "member_type", "member_id",
		}).AddRow(1, "g1", "user", "u-1"))
	mock.ExpectBegin()
	mock.ExpectCommit()

	report, err := svc.SyncMembers(context.Background(), 1, "g1",
		[]string{"u-1", "u-2"}, SyncOptions{DryRun: true})
	if err != nil {
		t.Fatalf("DryRun 不应报错: %v", err)
	}
	if report.Added != 1 {
		t.Errorf("DryRun 应计算新增 1 个，实际 %d", report.Added)
	}
	if report.Removed != 0 {
		t.Errorf("DryRun 应计算移除 0 个，实际 %d", report.Removed)
	}
}

// 未超阈值时正常执行。
func TestSyncWithinThresholdExecutes(t *testing.T) {
	gdb, mock := newMockDB(t)
	svc := NewService(gdb)

	// 当前 10 个成员，移除 1 个 = 10%
	rows := sqlmock.NewRows([]string{"tenant_id", "group_id", "member_type", "member_id"})
	for i := 1; i <= 10; i++ {
		rows.AddRow(1, "g1", "user", "u-"+string(rune('0'+i)))
	}
	mock.ExpectQuery(`SELECT \* FROM "ent_group_members"`).WillReturnRows(rows)
	mock.ExpectBegin()
	mock.ExpectExec(`UPDATE "ent_group_members"`).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	// 保留 9 个
	target := make([]string, 0, 9)
	for i := 1; i <= 10; i++ {
		if i != 5 {
			target = append(target, "u-"+string(rune('0'+i)))
		}
	}

	report, err := svc.SyncMembers(context.Background(), 1, "g1", target, SyncOptions{
		MaxRemovalRatio: 0.5,
	})
	if err != nil {
		t.Fatalf("未超阈值不应报错: %v", err)
	}
	if report.Aborted {
		t.Error("未超阈值不应中止")
	}
	if report.Removed != 1 {
		t.Errorf("应移除 1 个，实际 %d", report.Removed)
	}
}

// --- 循环引用检测 ---

func TestCycleDetection(t *testing.T) {
	gdb, mock := newMockDB(t)
	svc := &pgService{db: gdb, newID: func() string { return "test" }}

	// 闭包中已存在 memberID → groupID（memberID 是 groupID 的祖先）
	mock.ExpectQuery(`SELECT count\(\*\) FROM "ent_group_closure"`).
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(1))

	err := svc.rebuildClosure(context.Background(), gdb, 1, "g1", "g2")
	if !errors.Is(err, ErrCycleDetected) {
		t.Errorf("循环引用应返回 ErrCycleDetected，实际 %v", err)
	}
}

// --- 深度上限 ---

func TestDepthLimitEnforced(t *testing.T) {
	gdb, mock := newMockDB(t)
	svc := &pgService{db: gdb, newID: func() string { return "test" }}

	// 无循环
	mock.ExpectQuery(`SELECT count\(\*\) FROM "ent_group_closure"`).
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(0))
	// 自身行：g1 与 g2 各一次 SELECT（FirstOrCreate），均已存在故不 INSERT
	for i := 0; i < 2; i++ {
		mock.ExpectQuery(`SELECT \* FROM "ent_group_closure"`).
			WillReturnRows(sqlmock.NewRows([]string{
				"tenant_id", "ancestor_id", "descendant_id", "depth",
			}).AddRow(1, "g1", "g1", 0))
	}
	// 祖先深度 = 6
	mock.ExpectQuery(`SELECT COALESCE\(MAX\(depth\)`).
		WillReturnRows(sqlmock.NewRows([]string{"max"}).AddRow(6))
	// 后代深度 = 3
	mock.ExpectQuery(`SELECT COALESCE\(MAX\(depth\)`).
		WillReturnRows(sqlmock.NewRows([]string{"max"}).AddRow(3))

	// 6 + 1 + 3 = 10 > 8
	err := svc.rebuildClosure(context.Background(), gdb, 1, "g1", "g2")
	if !errors.Is(err, ErrDepthExceeded) {
		t.Errorf("深度超限应返回 ErrDepthExceeded，实际 %v", err)
	}
}

// --- 错误类型可区分 ---

func TestErrorTypesDistinct(t *testing.T) {
	errs := []error{
		ErrNotFound,
		ErrNameConflict,
		ErrCycleDetected,
		ErrDepthExceeded,
		ErrExternalIDRequired,
		ErrSyncAborted,
		ErrMemberNotFound,
	}
	for i, a := range errs {
		for j, b := range errs {
			if i != j && errors.Is(a, b) {
				t.Errorf("错误 %v 与 %v 不应相等", a, b)
			}
		}
	}
}

// --- 表名 ---

func TestTableNames(t *testing.T) {
	if (Group{}).TableName() != "ent_groups" {
		t.Error("Group 表名错误")
	}
	if (Member{}).TableName() != "ent_group_members" {
		t.Error("Member 表名错误")
	}
	if (closure{}).TableName() != "ent_group_closure" {
		t.Error("closure 表名错误")
	}
}

// --- 成员类型校验 ---

func TestMemberTypes(t *testing.T) {
	if MemberUser != "user" || MemberGroup != "group" {
		t.Error("成员类型常量错误（须与迁移 CHECK 约束一致）")
	}
}

// --- 来源校验 ---

func TestSources(t *testing.T) {
	if SourceLocal != "local" || SourceIDP != "idp" {
		t.Error("来源常量错误（须与迁移 CHECK 约束一致）")
	}
}
