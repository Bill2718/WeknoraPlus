//go:build enterprise

package seam

import (
	"testing"
)

// AC-11：10 个检索驱动的 KnowledgeIDs 语义一致性矩阵。
//
// 这是 D-01（正向下推）的正确性前提：把可见集写进 params.KnowledgeIDs 后，
// 过滤必须发生在 WHERE 内、LIMIT 之前，且是 AND 语义。
//
// 本测试是**源码契约审计**——记录每个驱动的实现方式与验证状态。
// 真正的运行时验证需要各驱动的实例（ES/Qdrant/Milvus 等），
// 见 TestAC11_RuntimeVerificationRequired。
//
// 核实方法：逐驱动读取 WHERE 构造代码，确认条件如何组合。
type driverSemantics struct {
	// Name 驱动名。
	Name string
	// File 源码位置。
	File string
	// Mechanism 条件组合机制。
	Mechanism string
	// IsAND 是否为 AND 语义。
	IsAND bool
	// Evidence 源码证据。
	Evidence string
	// RuntimeVerified 是否已运行时验证。
	RuntimeVerified bool
}

// driverMatrix 是 10 个驱动的语义核实结果（v0.9.1 逐行核实）。
var driverMatrix = []driverSemantics{
	{
		Name:      "postgres",
		File:      "postgres/repository.go:252-256",
		Mechanism: "注释明确 + WHERE 条件叠加",
		IsAND:     true,
		Evidence: `// KnowledgeBaseIDs and KnowledgeIDs use AND logic
// - If both: search specific documents within the knowledge bases (AND)`,
		RuntimeVerified: true, // VP-1 已实测
	},
	{
		Name:            "sqlite",
		File:            "sqlite/repository.go:879-884",
		Mechanism:       "append 到 parts 切片，最终 AND 拼接",
		IsAND:           true,
		Evidence:        `parts = append(parts, whereClause{clause: tableAlias + ".knowledge_id IN (...)"})`,
		RuntimeVerified: false,
	},
	{
		Name:      "qdrant",
		File:      "qdrant/repository.go:646-650",
		Mechanism: "must 数组（Qdrant 的 must = AND）",
		IsAND:     true,
		Evidence: `// KnowledgeBaseIDs and KnowledgeIDs use AND logic
must = append(must, ...)`,
		RuntimeVerified: false,
	},
	{
		Name:      "milvus",
		File:      "milvus/repository.go:677-683",
		Mechanism: "append 到 filters 切片",
		IsAND:     true,
		Evidence: `filters = append(filters, &universalFilterCondition{
    Field: fieldKnowledgeID, Operator: operatorIn, Value: params.KnowledgeIDs,
})`,
		RuntimeVerified: false,
	},
	{
		Name:      "weaviate",
		File:      "weaviate/repository.go:519-524, 547",
		Mechanism: "operands 数组 + WithOperator(filters.And)",
		IsAND:     true,
		Evidence: `operands = append(operands, filters.Where()....WithOperator(filters.ContainsAny))
// 最终：WithOperator(filters.And).WithOperands(operands)`,
		RuntimeVerified: false,
	},
	{
		Name:            "elasticsearch v7",
		File:            "elasticsearch/v7/repository.go:532",
		Mechanism:       "bool query 的 must 子句",
		IsAND:           true,
		Evidence:        "bool.must 数组（ES 的 must = AND）",
		RuntimeVerified: false,
	},
	{
		Name:            "elasticsearch v8",
		File:            "elasticsearch/v8/repository.go:357",
		Mechanism:       "bool query 的 must 子句",
		IsAND:           true,
		Evidence:        "bool.must 数组（ES 的 must = AND）",
		RuntimeVerified: false,
	},
	{
		Name:      "doris",
		File:      "doris/query.go:131-133, 118",
		Mechanism: "whereBuilder.addIn + strings.Join(parts, \" AND \")",
		IsAND:     true,
		Evidence: `// 每个 add* 方法对应一种 IN / NOT IN / = 算子；最终 build() 用 AND 拼接。
return strings.Join(parts, " AND "), args`,
		RuntimeVerified: false,
	},
	{
		Name:            "opensearch",
		File:            "opensearch/query.go:61",
		Mechanism:       "bool query 的 must 子句",
		IsAND:           true,
		Evidence:        "bool.must 数组（OpenSearch 的 must = AND）",
		RuntimeVerified: false,
	},
	{
		Name:            "tencentvectordb",
		File:            "tencentvectordb/repository.go:516-518",
		Mechanism:       "append 到 conditions 切片",
		IsAND:           true,
		Evidence:        `conditions = append(conditions, tcvectordb.In(fieldKnowledgeID, params.KnowledgeIDs))`,
		RuntimeVerified: false,
	},
}

// TestAC11_AllDriversUseAndSemantics 验证全部 10 个驱动都是 AND 语义。
//
// 这是 D-01 的正确性前提。若某驱动是 OR 语义，
// 则「KB 范围 ∩ 可见集」会变成并集 → 越权。
func TestAC11_AllDriversUseAndSemantics(t *testing.T) {
	if len(driverMatrix) != 10 {
		t.Fatalf("驱动矩阵应覆盖 10 个驱动，实际 %d 个", len(driverMatrix))
	}

	for _, d := range driverMatrix {
		t.Run(d.Name, func(t *testing.T) {
			if !d.IsAND {
				t.Errorf("AC-11 违规：%s 不是 AND 语义（%s）—— 会导致越权",
					d.Name, d.Mechanism)
			}
			if d.Evidence == "" {
				t.Errorf("%s 缺少源码证据", d.Name)
			}
			if d.File == "" {
				t.Errorf("%s 缺少源码位置", d.Name)
			}
		})
	}

	t.Logf("AC-11 源码契约：10/10 驱动均为 AND 语义")
}

// TestAC11_RuntimeVerificationRequired 说明运行时验证的覆盖状态。
//
// 源码契约审计不等于运行时验证。
// 读代码看到 `IN (...)` 不等于运行时语义正确
// （可能有隐式 OR、长度截断、某驱动在 KnowledgeIDs 非空时忽略 KnowledgeBaseIDs）。
func TestAC11_RuntimeVerificationRequired(t *testing.T) {
	verified := 0
	unverified := []string{}

	for _, d := range driverMatrix {
		if d.RuntimeVerified {
			verified++
		} else {
			unverified = append(unverified, d.Name)
		}
	}

	t.Logf("运行时验证覆盖：%d/10", verified)
	t.Logf("未验证驱动：%v", unverified)
	t.Log("")
	t.Log("未验证驱动的风险（架构师 R-01）：")
	t.Log("  - 隐式 OR（append 到切片后用 OR 拼接）")
	t.Log("  - 长度截断（超长 IN 列表被静默截断）")
	t.Log("  - KnowledgeIDs 非空时忽略 KnowledgeBaseIDs")
	t.Log("")
	t.Log("验证方法（需要各驱动实例）：")
	t.Log("  构造「KB 有 5 文档、授权 2 文档」，断言只返回授权文档")
	t.Log("  构造「授权 0 文档」，断言返回空")
	t.Log("  参数化驱动类型，覆盖 10 个驱动")

	if verified < 10 {
		t.Log("")
		t.Logf("⚠️  %d 个驱动需运行时验证才能确认 AC-11", 10-verified)
	}
}

// TestAC11_PostgresRuntimeVerified 记录 postgres 已通过 VP-1 实测。
func TestAC11_PostgresRuntimeVerified(t *testing.T) {
	// VP-1 实测结果（见 vp1_test.go）：
	//   VP-1-A: KB + KnowledgeIDs 是 AND → 2 条，无越权
	//   VP-1-B: 仅 KnowledgeIDs 时跨 KB 生效 → 4 条
	//   VP-1-C: 空切片 = 不过滤 → 全库 5 条（安全陷阱）
	//
	// 结论：D-01 前提成立；空切片必须由 ScopeModeNone 短路规避。
	for _, d := range driverMatrix {
		if d.Name == "postgres" {
			if !d.RuntimeVerified {
				t.Error("postgres 应标记为已运行时验证（VP-1 实测）")
			}
			t.Logf("postgres 已通过 VP-1 实测：%s", d.Evidence)
			return
		}
	}
	t.Error("驱动矩阵缺少 postgres")
}
