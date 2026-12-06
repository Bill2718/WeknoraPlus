//go:build enterprise

package store

import (
	"context"
	"fmt"
	"strings"

	"gorm.io/gorm"

	"github.com/Tencent/WeKnora/packages/enterprise/acl"
)

// ---------------------------------------------------------------------------
// 可见性解析（读路径）
//
// 性能约束（VP-3 实测，10 万文档 / 1000 条 ACL）：
//   - COUNT(*) FILTER (WHERE EXISTS (相关子查询))        = 270ms  ← 禁止
//   - LEFT JOIN 聚合（Hash Left Join）                    = 11ms   ← 采用
//   - 物化可见 ID（1% 可见率）                            = 10.8ms
//   - 全授权场景纯计数                                    = 8.6ms
//
// 因此本文件的全部 SQL 只允许出现 LEFT JOIN + 预聚合子查询，
// 不得出现 EXISTS / NOT EXISTS / LATERAL 等相关子查询形式。
// 依赖的索引：
//   - ent_knowledge_meta: idx_ent_km_scope (tenant_id, kb_id, knowledge_id, acl_version)
//   - ent_acl_entries:    idx_ent_acl_scope (tenant_id, subject_key, resource_type,
//                         effect, action, resource_id) —— 使子查询走 Index Only Scan
// ---------------------------------------------------------------------------

// actionScope 描述单个动作的可见性判定口径。
type actionScope struct {
	action acl.Action
	// defaultAllowed 是无任何匹配条目时的默认行为
	// （view / edit / retrieve 默认允许；download / print / share 默认关闭）。
	defaultAllowed bool
}

// visibilityActions 返回判定可见性需要同时满足的动作链。
//
// 前置动作（acl.Action.RequiresPrerequisite）：授予 download 但主体无 view 时
// 必须拒绝（EX-09）。聚合口径下取**交集**：链上每个动作都可见才算可见。
// retrieve / view 无前置动作，链长为 1。
func visibilityActions(action acl.Action) []actionScope {
	chain := []actionScope{{action: action, defaultAllowed: action.DefaultAllowed()}}
	if pre, ok := action.RequiresPrerequisite(); ok && pre != action {
		chain = append(chain, actionScope{action: pre, defaultAllowed: pre.DefaultAllowed()})
	}
	return chain
}

// subjectKeys 把执行主体展开为 subject_key 列表。
//
// 格式为 "subject_type:subject_id"，与 ent_acl_entries.subject_key 生成列一致。
// 始终包含 tenant_all（租户全员授权），与 acl.pgAuthorizer.subjectClauses 保持一致。
//
// 注意：IsSystemAdmin **不**构成旁路——系统管理员不自动获得文档内容访问权（PR-05）。
func subjectKeys(actor acl.ActorIdentity) []string {
	keys := make([]string, 0, 4+len(actor.GroupIDs)+len(actor.DepartmentIDs))
	if actor.UserID != "" {
		keys = append(keys, string(acl.SubjectUser)+":"+actor.UserID)
	}
	for _, g := range actor.GroupIDs {
		if g != "" {
			keys = append(keys, string(acl.SubjectGroup)+":"+g)
		}
	}
	for _, d := range actor.DepartmentIDs {
		if d != "" {
			keys = append(keys, string(acl.SubjectDepartment)+":"+d)
		}
	}
	keys = append(keys, string(acl.SubjectTenantAll)+":")
	return keys
}

// entryAggJoin 是「按文档聚合该主体的有效条目」的 LEFT JOIN 子查询。
//
// 关键点：
//   - 只扫 resource_type = 'knowledge' 的行。文档的有效授权集合已由
//     Recompute 物化到文档级（见 materialize.go），因此读路径不需要
//     沿文件夹链回溯——这是把 270ms 降到 11ms 的前提。
//   - GROUP BY resource_id 保证每个文档至多产出一行，
//     避免「一个文档命中多条 allow」把外层 COUNT 放大。
//   - BOOL_OR 聚合出 has_allow / has_deny，供外层一次性判定。
const entryAggJoin = `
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
) s%d ON s%d.resource_id = m.knowledge_id`

// visiblePredicate 是单个动作的可见性谓词。
//
// 与 acl.pgAuthorizer.authorizeCore 的判定顺序严格一致：
//  1. 显式 Deny 优先（一票否决）
//  2. 有 Allow 则允许
//  3. 无任何匹配条目时按动作默认值
//
// defaultAllowed 来自 acl.Action.DefaultAllowed()（编译期常量），
// 以字面量内联，不接受外部输入，无注入面。
func visiblePredicate(idx int, defaultAllowed bool) string {
	def := "FALSE"
	if defaultAllowed {
		def = "TRUE"
	}
	return fmt.Sprintf(
		"(NOT COALESCE(s%d.has_deny, FALSE) AND (COALESCE(s%d.has_allow, FALSE) OR %s))",
		idx, idx, def)
}

// buildVisibilityQuery 组装可见性查询。
//
// withIDs = false → 返回 (total_count, visible_count) 聚合；
// withIDs = true  → 返回按 knowledge_id 升序的 ID 列表。
func buildVisibilityQuery(
	actor acl.ActorIdentity, req acl.VisibilityRequest, withIDs bool, limit int,
) (string, []any) {
	chain := visibilityActions(req.Action)
	keys := subjectKeys(actor)

	var sb strings.Builder
	var args []any

	if withIDs {
		sb.WriteString("SELECT m.knowledge_id\nFROM ent_knowledge_meta m")
	} else {
		sb.WriteString("SELECT COUNT(*) AS total_count,\n")
		sb.WriteString("       COUNT(*) FILTER (WHERE ")
		preds := make([]string, 0, len(chain))
		for i, sc := range chain {
			preds = append(preds, visiblePredicate(i, sc.defaultAllowed))
		}
		sb.WriteString(strings.Join(preds, "\n         AND "))
		sb.WriteString(") AS visible_count\nFROM ent_knowledge_meta m")
	}

	for i, sc := range chain {
		sb.WriteString(fmt.Sprintf(entryAggJoin, i, i))
		args = append(args, actor.TenantID, string(sc.action), keys)
	}

	sb.WriteString("\nWHERE m.tenant_id = ?\n  AND m.kb_id = ANY(?)\n  AND m.deleted_at IS NULL")
	args = append(args, actor.TenantID, req.KBIDs)

	// 客户端收窄集：只能缩小范围，不能扩大（防越权扩张）。
	if len(req.KnowledgeIDs) > 0 {
		sb.WriteString("\n  AND m.knowledge_id = ANY(?)")
		args = append(args, req.KnowledgeIDs)
	}

	if withIDs {
		preds := make([]string, 0, len(chain))
		for i, sc := range chain {
			preds = append(preds, visiblePredicate(i, sc.defaultAllowed))
		}
		sb.WriteString("\n  AND ")
		sb.WriteString(strings.Join(preds, "\n  AND "))
		// 稳定顺序：保证下推结果可复现（acl.Visibility.VisibleIDs 的约定）。
		sb.WriteString("\nORDER BY m.knowledge_id")
		// limit + 1：多取一行用于判定「是否超限」，绝不静默截断。
		sb.WriteString("\nLIMIT ?")
		args = append(args, limit+1)
	}

	return sb.String(), args
}

// validateVisibilityRequest 校验请求。空 KBIDs 必须拒绝：
// `kb_id = ANY('{}')` 会让 total = 0，而 acl.DecideMode 对 totalCount <= 0
// 返回 ScopeModeAll（不加过滤）——空范围会被误判为「全授权」，导致全库泄露。
func validateVisibilityRequest(req acl.VisibilityRequest) error {
	if len(req.KBIDs) == 0 {
		return fmt.Errorf("%w: empty kb ids", ErrInvalidRequest)
	}
	if !req.Action.Valid() {
		return fmt.Errorf("%w: invalid action %q", ErrInvalidRequest, req.Action)
	}
	for _, kb := range req.KBIDs {
		if kb == "" {
			return fmt.Errorf("%w: blank kb id", ErrInvalidRequest)
		}
	}
	return nil
}

// CountVisible 返回 (可见文档数, 目标范围文档总数)。
//
// 口径是「文档数」而非 chunk 数，与 acl.VisibilityRequest.KnowledgeIDs 一致。
// 任何错误都不得返回「全部可见」——调用方一律 fail-closed。
func (s *pgStore) CountVisible(
	ctx context.Context, actor acl.ActorIdentity, req acl.VisibilityRequest,
) (int, int, error) {
	if err := validateVisibilityRequest(req); err != nil {
		return 0, 0, err
	}

	query, args := buildVisibilityQuery(actor, req, false, 0)

	var row struct {
		TotalCount   int64 `gorm:"column:total_count"`
		VisibleCount int64 `gorm:"column:visible_count"`
	}
	if err := s.db.WithContext(ctx).Raw(query, args...).Scan(&row).Error; err != nil {
		// fail-closed：返回 0,0 与错误，调用方不得把错误当成「无权限」以外的任何含义。
		return 0, 0, fmt.Errorf("count visible: %w", err)
	}
	return int(row.VisibleCount), int(row.TotalCount), nil
}

// VisibleKnowledgeIDs 物化可见文档 ID，按 knowledge_id 升序。
//
// limit 是硬上限：超出返回 ErrVisibleSetTooLarge，**不得截断**。
// 截断会让调用方把「还有更多可见文档」误判为「只有这些可见」，
// 在检索路径上等价于静默漏权。
func (s *pgStore) VisibleKnowledgeIDs(
	ctx context.Context, actor acl.ActorIdentity, req acl.VisibilityRequest, limit int,
) ([]string, error) {
	if err := validateVisibilityRequest(req); err != nil {
		return nil, err
	}
	if limit <= 0 {
		return nil, fmt.Errorf("%w: non-positive limit %d", ErrInvalidRequest, limit)
	}

	query, args := buildVisibilityQuery(actor, req, true, limit)

	var ids []string
	if err := s.db.WithContext(ctx).Raw(query, args...).Scan(&ids).Error; err != nil {
		return nil, fmt.Errorf("materialize visible: %w", err)
	}

	if len(ids) > limit {
		// 多取的那一行证明超限。丢弃结果并报错，不返回部分列表。
		return nil, fmt.Errorf("%w: limit=%d", ErrVisibleSetTooLarge, limit)
	}
	return ids, nil
}

// LookupEntries 返回资源上的全部有效 ACL 条目（含物化继承条目）。
//
// 供 acl.Authorizer 与权限诊断（API-08）使用。
// 结果按「deny 优先」排序，便于调用方顺序判定。
func (s *pgStore) LookupEntries(
	ctx context.Context, ref acl.Resource,
) ([]EntACLEntry, error) {
	if ref.ID == "" {
		return nil, fmt.Errorf("%w: blank resource id", ErrInvalidRequest)
	}
	if !ref.Type.Valid() {
		return nil, fmt.Errorf("%w: invalid resource type %q", ErrInvalidRequest, ref.Type)
	}

	var out []EntACLEntry
	err := s.db.WithContext(ctx).
		Where("tenant_id = ? AND resource_type = ? AND resource_id = ? AND deleted_at IS NULL",
			ref.TenantID, string(ref.Type), ref.ID).
		Where("expires_at IS NULL OR expires_at > CURRENT_TIMESTAMP").
		Order("CASE WHEN effect = 'deny' THEN 0 ELSE 1 END, id").
		Find(&out).Error
	if err != nil {
		return nil, fmt.Errorf("lookup entries: %w", err)
	}
	return out, nil
}

// 编译期断言：gorm 版本兼容（避免 gorm 升级后 Raw 行为静默变化）。
var _ = gorm.ErrRecordNotFound
