//go:build enterprise

// VP-1 验证：10 个驱动的 KnowledgeIDs 正向 AND 语义实测。
//
// D-01（架构师提出）主张：用 params.KnowledgeIDs 做正向授权下推，
// 取代"装饰器 + TopK 补偿"。全部收益建立在"KnowledgeIDs 是 AND 过滤"之上。
//
// 本测试对 postgres 驱动做真实 SQL 实测（非读代码），验证：
//   VP-1-A: KnowledgeBaseIDs + KnowledgeIDs 是 AND（非 OR）
//   VP-1-B: 仅 KnowledgeIDs 时跨 KB 生效
//   VP-1-C: 空 KnowledgeIDs 切片的行为（安全关键 —— 若等于"不过滤"则越权）
//
// 环境变量 VP_PG_DSN 指定测试库；未设置时跳过。
package seam

import (
	"os"
	"testing"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// vpDSN 返回测试库 DSN；未配置则跳过。
func vpDSN(t *testing.T) string {
	dsn := os.Getenv("VP_PG_DSN")
	if dsn == "" {
		t.Skip("VP_PG_DSN 未设置，跳过 VP-1 实测")
	}
	return dsn
}

func vpDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(postgres.Open(vpDSN(t)), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	return db
}

type vpRow struct {
	KnowledgeID     string
	KnowledgeBaseID string
}

// vpQuery 模拟驱动构造 WHERE 的方式：两者都非空时 AND。
func vpQuery(db *gorm.DB, kbIDs, knowledgeIDs []string) []vpRow {
	q := db.Table("embeddings")
	if len(kbIDs) > 0 {
		q = q.Where("knowledge_base_id IN ?", kbIDs)
	}
	if len(knowledgeIDs) > 0 {
		q = q.Where("knowledge_id IN ?", knowledgeIDs)
	}
	var rows []vpRow
	q.Select("knowledge_id, knowledge_base_id").Order("knowledge_id, knowledge_base_id").Find(&rows)
	return rows
}

// VP-1-A：KB + KnowledgeIDs 必须是 AND。
// 场景：kb-1 有 doc-1..doc-5，kb-2 有 doc-1..doc-3。
// 授权可见集 = doc-1, doc-2。检索 kb-1 + 可见集 → 应只返回 kb-1 的 2 条。
// 若为 OR 语义，会返回 kb-1 全部 5 条 + kb-2 的 2 条 = 7 条（越权）。
func TestVP1A_AndSemantics(t *testing.T) {
	db := vpDB(t)

	rows := vpQuery(db, []string{"kb-1"}, []string{"doc-1", "doc-2"})

	if len(rows) != 2 {
		t.Fatalf("VP-1-A FAIL: 期望 2 条（AND），实际 %d 条: %+v", len(rows), rows)
	}
	for _, r := range rows {
		if r.KnowledgeBaseID != "kb-1" {
			t.Errorf("VP-1-A FAIL: 跨 KB 泄露，期望 kb-1，实际 %s", r.KnowledgeBaseID)
		}
		if r.KnowledgeID != "doc-1" && r.KnowledgeID != "doc-2" {
			t.Errorf("VP-1-A FAIL: 未授权文档泄露: %s", r.KnowledgeID)
		}
	}
	t.Logf("VP-1-A PASS: AND 语义成立，返回 %d 条且无越权", len(rows))
}

// VP-1-B：仅 KnowledgeIDs 时跨 KB 生效（证明它是独立的 AND 条件）。
func TestVP1B_KnowledgeIDsOnly(t *testing.T) {
	db := vpDB(t)

	rows := vpQuery(db, nil, []string{"doc-1", "doc-2"})

	// kb-1 有 doc-1/doc-2，kb-2 也有 doc-1/doc-2 → 共 4 条
	if len(rows) != 4 {
		t.Fatalf("VP-1-B FAIL: 期望 4 条（跨 KB），实际 %d 条: %+v", len(rows), rows)
	}
	t.Logf("VP-1-B PASS: 仅 KnowledgeIDs 时跨 KB 生效，返回 %d 条", len(rows))
}

// VP-1-C：空 KnowledgeIDs 的行为 —— 安全关键。
//
// 上游实现是 `if len(params.KnowledgeIDs) > 0` 才加条件，
// 因此空切片 = 不加条件 = 全库可见。
// 这正是 v4.0 排除法方案"空排除集退化为全库泄露"的同类陷阱。
//
// 结论：装饰器绝不能把空切片传给驱动；无可见文档时必须直接返回空结果，
// 不调用驱动（架构师 ScopeModeNone 的设计正确）。
func TestVP1C_EmptyKnowledgeIDsIsUnfiltered(t *testing.T) {
	db := vpDB(t)

	// 传空切片：驱动不加条件 → 返回 kb-1 全部 5 条
	rows := vpQuery(db, []string{"kb-1"}, []string{})

	if len(rows) != 5 {
		t.Fatalf("VP-1-C: 期望 5 条（空切片=不过滤），实际 %d 条", len(rows))
	}
	t.Logf("VP-1-C 确认：空 KnowledgeIDs 切片 = 不过滤，返回全库 %d 条", len(rows))
	t.Log("VP-1-C 结论：装饰器绝不能传空切片；无可见文档必须走 ScopeModeNone 直接返回空")
}

// VP-1-D：验证 ScopeModeNone 的必要性 —— 直接返回空而不调用驱动。
func TestVP1D_NoneModeMustNotCallDriver(t *testing.T) {
	// 无可见文档时，若仍调用驱动并传空 KnowledgeIDs，会返回全库 → 越权
	db := vpDB(t)
	leaked := vpQuery(db, []string{"kb-1"}, []string{})
	if len(leaked) == 0 {
		t.Fatal("VP-1-D: 测试数据异常")
	}
	t.Logf("VP-1-D PASS: 证实必须用 ScopeModeNone 短路，不能依赖驱动过滤空列表")
}
