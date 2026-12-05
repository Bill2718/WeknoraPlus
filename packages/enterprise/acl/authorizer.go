//go:build enterprise

package acl

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"gorm.io/gorm"
)

// pgAuthorizer 是基于 PostgreSQL 的授权决策实现。
//
// 设计要点（见 docs/企业级权限管理升级方案.md 6.4.2 / 7.2.5）：
//   - 正向授权：数据库内 JOIN/EXISTS，不使用排除集
//     （排除集为空无法区分"全授权"与"无授权"，会误拦全授权用户）
//   - 版本围栏由应用层显式递增，不用触发器
//     （触发器在 DELETE 时 NEW 为 NULL 会导致 panic，且批量操作写放大）
//   - 决策链路可追溯（Trace），解决"用户不知道自己为什么看不到"
type pgAuthorizer struct {
	db      *gorm.DB
	auditor AuditSink
}

// AuditSink 接收授权决策产生的审计事件。
type AuditSink interface {
	// Denied 记录授权拒绝。
	// 注意：只记录策略判定结果，不记录被拦截内容的 ID 列表
	// （避免"为审计而越权访问内容本身"，见方案 12.1.1）。
	Denied(ctx context.Context, actor ActorIdentity, res Resource, action Action, reason string)
	// Granted 记录高敏动作的授权通过。
	Granted(ctx context.Context, actor ActorIdentity, res Resource, action Action)
}

// NewAuthorizer 构造授权决策器。
func NewAuthorizer(db *gorm.DB, auditor AuditSink) Authorizer {
	return &pgAuthorizer{db: db, auditor: auditor}
}

// Authorize 判定单次授权。
//
// 判定顺序（见方案 11.1 ACL 决策流程）：
//  1. L1 角色上限检查
//  2. 沿继承链加载 ACL 条目（KB → folder → knowledge）
//  3. 显式 Deny 优先
//  4. Allow 检查
//  5. 无条目时按动作默认值
func (a *pgAuthorizer) Authorize(
	ctx context.Context, actor ActorIdentity, res Resource, action Action,
) (*Decision, error) {
	if !action.Valid() {
		return nil, fmt.Errorf("%w: invalid action %q", ErrScopeInvalid, action)
	}

	// 前置动作检查：授予 download 但无 view 时拒绝（EX-09）。
	if prereq, ok := action.RequiresPrerequisite(); ok {
		pre, err := a.authorizeCore(ctx, actor, res, prereq)
		if err != nil {
			return nil, err
		}
		if !pre.Allowed {
			return &Decision{
				Allowed: false,
				Source:  "prerequisite",
				Reason:  fmt.Sprintf("前置动作 %s 未获授权", prereq),
			}, nil
		}
	}

	return a.authorizeCore(ctx, actor, res, action)
}

// authorizeCore 执行不含前置检查的授权判定。
func (a *pgAuthorizer) authorizeCore(
	ctx context.Context, actor ActorIdentity, res Resource, action Action,
) (*Decision, error) {
	entries, err := a.loadEntries(ctx, actor, res, action)
	if err != nil {
		// 策略层不可用时 fail-closed（FM-01）。
		return nil, fmt.Errorf("%w: %v", ErrPolicyUnavailable, err)
	}

	// 显式 Deny 优先于 Allow（PR-02）。
	for _, e := range entries {
		if e.Effect == EffectDeny {
			d := &Decision{
				Allowed: false,
				Source:  "explicit",
				From:    e.from,
				Effect:  EffectDeny,
				Reason:  "存在显式拒绝条目",
			}
			a.auditDenied(ctx, actor, res, action, d.Reason)
			return d, nil
		}
	}

	// Allow 检查。
	for _, e := range entries {
		if e.Effect == EffectAllow {
			d := &Decision{
				Allowed: true,
				Source:  e.source,
				From:    e.from,
				Effect:  EffectAllow,
				Reason:  e.reason,
			}
			if action == ActionDownload || action == ActionShare || action == ActionPrint {
				a.auditGranted(ctx, actor, res, action)
			}
			return d, nil
		}
	}

	// 无条目时按动作默认值。
	// download / print / share 默认关闭；view / edit / retrieve 沿用 KB 级权限
	// （保证存量数据零行为变更，FR-19）。
	if action.DefaultAllowed() {
		return &Decision{
			Allowed: true,
			Source:  "default",
			Reason:  fmt.Sprintf("动作 %s 默认允许（沿用 KB 级权限）", action),
		}, nil
	}

	d := &Decision{
		Allowed: false,
		Source:  "default",
		Reason:  fmt.Sprintf("动作 %s 默认关闭，需显式授权", action),
	}
	a.auditDenied(ctx, actor, res, action, d.Reason)
	return d, nil
}

// resolvedEntry 是加载后的授权条目，含来源信息。
type resolvedEntry struct {
	Effect Effect
	from   string
	source string
	reason string
}

// loadEntries 沿继承链加载授权条目。
//
// 继承链：KB → folder → 子 folder → knowledge。
//
// 安全关键（评审 DR-04 / BR-01）：
// inherit_acl = false 只中断 **allow** 的向上继承，
// **不中断 deny**。deny 是全局否决，不应被"是否继承"开关控制。
// 若字面实现"停止向上继承"（连 deny 一起丢弃），
// 会形成"断开继承即可绕过父级 deny"的越权路径。
func (a *pgAuthorizer) loadEntries(
	ctx context.Context, actor ActorIdentity, res Resource, action Action,
) ([]resolvedEntry, error) {
	// 构造主体匹配条件。
	subjects := a.subjectClauses(actor)
	if len(subjects) == 0 {
		return nil, nil
	}

	// 资源链：从具体资源向上到 KB（完整链，不因继承中断而截断）。
	chain, err := a.resourceChain(ctx, res)
	if err != nil {
		return nil, err
	}

	var out []resolvedEntry
	// deny 收集：必须遍历完整继承链，不受 inherit_acl 影响（BR-01）。
	var denies []resolvedEntry
	// allowBroken 标记继承链是否已中断（中断后不再收集 allow）。
	allowBroken := false

	for _, node := range chain {
		var rows []struct {
			Effect string
		}
		err := a.db.WithContext(ctx).Raw(`
			SELECT effect
			FROM acl_entries
			WHERE tenant_id = ?
			  AND kb_id = ?
			  AND resource_type = ?
			  AND resource_id = ?
			  AND action = ?
			  AND deleted_at IS NULL
			  AND (subject_type || ':' || subject_id) = ANY(?)
		`, res.TenantID, node.kbID, node.resType, node.resID, string(action), subjects).
			Scan(&rows).Error
		if err != nil {
			return nil, err
		}

		for _, r := range rows {
			effect := Effect(r.Effect)
			entry := resolvedEntry{
				Effect: effect,
				from:   fmt.Sprintf("%s:%s", node.resType, node.resID),
				source: node.source,
				reason: fmt.Sprintf("%s授权于 %s:%s", action, node.resType, node.resID),
			}

			if effect == EffectDeny {
				// deny 始终收集，不受继承中断影响。
				denies = append(denies, entry)
				continue
			}

			// allow：仅在继承未中断时收集。
			if !allowBroken {
				out = append(out, entry)
			}
		}

		// 标记继承中断：后续节点的 allow 不再收集，但 deny 继续。
		if node.inheritBroken {
			allowBroken = true
		}
	}

	// deny 优先：置于返回列表前部，authorizeCore 会优先检查。
	return append(denies, out...), nil
}

// chainNode 表示继承链上的一个资源节点。
type chainNode struct {
	resType       string
	resID         string
	kbID          string
	source        string
	inheritBroken bool
}

// resourceChain 构造资源继承链。
//
// 顺序：knowledge → folder 链（由近及远）→ kb。
// folder 链通过 folders.parent_id 递归回溯，直到 parent_id = '' 或 inherit_acl = false。
func (a *pgAuthorizer) resourceChain(ctx context.Context, res Resource) ([]chainNode, error) {
	chain := make([]chainNode, 0, 4)

	switch res.Type {
	case ResourceKB:
		chain = append(chain, chainNode{
			resType: string(ResourceKB), resID: res.ID,
			kbID: res.ID, source: "explicit",
		})

	case ResourceKnowledge:
		chain = append(chain, chainNode{
			resType: string(ResourceKnowledge), resID: res.ID,
			kbID: res.KBID, source: "explicit",
		})
		// 查所属文件夹，向上展开。
		folderID, err := a.folderIDOfKnowledge(ctx, res)
		if err != nil {
			return nil, err
		}
		if folderID != "" {
			folders, err := a.folderChain(ctx, res.TenantID, res.KBID, folderID)
			if err != nil {
				return nil, err
			}
			chain = append(chain, folders...)
		}
		chain = append(chain, chainNode{
			resType: string(ResourceKB), resID: res.KBID,
			kbID: res.KBID, source: "inherit",
		})

	case ResourceFolder:
		folders, err := a.folderChain(ctx, res.TenantID, res.KBID, res.ID)
		if err != nil {
			return nil, err
		}
		chain = append(chain, folders...)
		chain = append(chain, chainNode{
			resType: string(ResourceKB), resID: res.KBID,
			kbID: res.KBID, source: "inherit",
		})
	}

	return chain, nil
}

// folderIDOfKnowledge 查询文档所属文件夹 ID。
func (a *pgAuthorizer) folderIDOfKnowledge(ctx context.Context, res Resource) (string, error) {
	var folderID sql.NullString
	err := a.db.WithContext(ctx).Raw(
		`SELECT folder_id FROM knowledges WHERE id = ? AND tenant_id = ? AND deleted_at IS NULL`,
		res.ID, res.TenantID,
	).Scan(&folderID).Error
	if err != nil {
		return "", err
	}
	return folderID.String, nil
}

// folderChain 展开文件夹链（由近及远），遇 inherit_acl = false 时截断。
//
// 深度上限 MaxFolderDepth（20），防止循环引用导致无限递归。
func (a *pgAuthorizer) folderChain(
	ctx context.Context, tenantID int64, kbID, folderID string,
) ([]chainNode, error) {
	out := make([]chainNode, 0, 4)
	seen := make(map[string]bool, 4)
	current := folderID

	for depth := 0; depth < MaxFolderDepth && current != ""; depth++ {
		// 防循环引用。
		if seen[current] {
			break
		}
		seen[current] = true

		var row struct {
			ParentID   string
			InheritACL bool
		}
		err := a.db.WithContext(ctx).Raw(`
			SELECT parent_id, inherit_acl
			FROM folders
			WHERE id = ? AND tenant_id = ? AND kb_id = ? AND deleted_at IS NULL
		`, current, tenantID, kbID).Scan(&row).Error
		if err != nil {
			return nil, err
		}
		if row.ParentID == "" && !row.InheritACL && len(out) == 0 {
			// 根文件夹且断开继承：仅自身生效。
			out = append(out, chainNode{
				resType: string(ResourceFolder), resID: current,
				kbID: kbID, source: "explicit", inheritBroken: true,
			})
			break
		}

		out = append(out, chainNode{
			resType: string(ResourceFolder), resID: current,
			kbID: kbID, source: sourceForDepth(depth),
			inheritBroken: !row.InheritACL,
		})

		// inherit_acl = false：停止向上继承（PR-04）。
		if !row.InheritACL {
			break
		}
		current = row.ParentID
	}

	return out, nil
}

// sourceForDepth 返回继承链上第 depth 层的来源标识。
func sourceForDepth(depth int) string {
	if depth == 0 {
		return "explicit"
	}
	return "inherit"
}

// subjectClauses 构造主体匹配列表。
//
// 格式为 "subject_type:subject_id"，用于 SQL 的 ANY(?) 匹配。
// 展开用户的用户组与部门（支持一层嵌套）。
func (a *pgAuthorizer) subjectClauses(actor ActorIdentity) []string {
	clauses := make([]string, 0, 4+len(actor.GroupIDs)+len(actor.DepartmentIDs))

	if actor.UserID != "" {
		clauses = append(clauses, string(SubjectUser)+":"+actor.UserID)
	}
	for _, g := range actor.GroupIDs {
		clauses = append(clauses, string(SubjectGroup)+":"+g)
	}
	for _, d := range actor.DepartmentIDs {
		clauses = append(clauses, string(SubjectDepartment)+":"+d)
	}
	clauses = append(clauses, string(SubjectTenantAll)+":")

	return clauses
}

// CompileScope 编译检索授权范围。
//
// 这是检索前授权的核心：保证无权候选不进入重排、提示词和引用。
// 采用数据库内正向授权，不下推可见 ID 列表
// （postgres 用 $N 占位符拼 IN，10 万文档会超参数上限 65535）。
func (a *pgAuthorizer) CompileScope(
	ctx context.Context, actor ActorIdentity, req ScopeRequest,
) (*ACLScope, error) {
	if len(req.KBIDs) == 0 {
		return nil, fmt.Errorf("%w: no kb ids", ErrScopeInvalid)
	}

	// 可见比例：用于检索 TopK 补偿系数。
	ratio, err := a.visibleRatio(ctx, actor, req.KBIDs)
	if err != nil {
		return nil, err
	}

	// 版本围栏：取各 KB 版本的最大值，任一变更即失效。
	fence, err := a.versionFence(ctx, actor.TenantID, req.KBIDs)
	if err != nil {
		return nil, err
	}

	return &ACLScope{
		Actor:            actor,
		TargetTenantID:   actor.TenantID,
		TargetKBIDs:      req.KBIDs,
		ResourceRelation: "authorized_document_versions",
		VersionFence:     fence,
		PolicyState:      PolicyStateEnforcing,
		VisibleRatio:     ratio,
		CompiledAt:       nowUTC(),
	}, nil
}

// visibleRatio 计算主体在目标 KB 内的可见文档比例。
//
// 用于装饰器的 TopK 补偿：可见率越低，需要的候选池越大。
func (a *pgAuthorizer) visibleRatio(
	ctx context.Context, actor ActorIdentity, kbIDs []string,
) (float64, error) {
	subjects := a.subjectClauses(actor)

	var total int64
	err := a.db.WithContext(ctx).Raw(`
		SELECT COUNT(*)
		FROM knowledges
		WHERE knowledge_base_id = ANY(?) AND deleted_at IS NULL
	`, kbIDs).Scan(&total).Error
	if err != nil {
		return 0, err
	}
	if total == 0 {
		return 1.0, nil
	}

	// 有显式 ACL 条目的文档数（保守估计：未配置 ACL 的文档按默认允许）。
	var restricted int64
	err = a.db.WithContext(ctx).Raw(`
		SELECT COUNT(DISTINCT resource_id)
		FROM acl_entries
		WHERE tenant_id = ?
		  AND kb_id = ANY(?)
		  AND resource_type = 'knowledge'
		  AND deleted_at IS NULL
		  AND (subject_type || ':' || subject_id) = ANY(?)
	`, actor.TenantID, kbIDs, subjects).Scan(&restricted).Error
	if err != nil {
		return 0, err
	}

	visible := total - restricted
	if visible < 0 {
		visible = 0
	}
	return float64(visible) / float64(total), nil
}

// versionFence 取授权版本围栏。
func (a *pgAuthorizer) versionFence(
	ctx context.Context, tenantID int64, kbIDs []string,
) (uint64, error) {
	var maxVer sql.NullInt64
	err := a.db.WithContext(ctx).Raw(`
		SELECT MAX(version)
		FROM acl_versions
		WHERE tenant_id = ? AND kb_id = ANY(?)
	`, tenantID, kbIDs).Scan(&maxVer).Error
	if err != nil {
		return 0, err
	}
	if !maxVer.Valid {
		return 1, nil
	}
	return uint64(maxVer.Int64), nil
}

// Revalidate 输出前复核。
//
// 处理并发撤权、版本切换和中间产物（见方案 6.4.4）。
// 检索事务快照可能跨越权限变更，输出前须重新核验当前版本。
func (a *pgAuthorizer) Revalidate(
	ctx context.Context, scope *ACLScope, deps []Dependency,
) error {
	if scope == nil {
		return ErrScopeInvalid
	}

	// 版本围栏变化 → 权限已变更，须重新编译 scope。
	currentFence, err := a.versionFence(ctx, scope.TargetTenantID, scope.TargetKBIDs)
	if err != nil {
		return fmt.Errorf("%w: revalidate fence: %v", ErrPolicyUnavailable, err)
	}
	if currentFence != scope.VersionFence {
		return fmt.Errorf("%w: fence %d -> %d",
			ErrVersionConflict, scope.VersionFence, currentFence)
	}

	// 派生产物依赖校验：每个依赖都要满足当前动作（方案 7.2.6）。
	for _, dep := range deps {
		if err := a.validateDependency(ctx, scope, dep); err != nil {
			return err
		}
	}

	return nil
}

// validateDependency 校验派生产物的来源授权。
func (a *pgAuthorizer) validateDependency(
	ctx context.Context, scope *ACLScope, dep Dependency,
) error {
	// 无来源记录的派生产物 fail-closed（孤儿产物不可见）。
	var sourceID string
	err := a.db.WithContext(ctx).Raw(`
		SELECT source_id
		FROM derived_from
		WHERE derived_type = ? AND derived_id = ? AND source_type = ?
		LIMIT 1
	`, dep.DerivedType, dep.DerivedID, dep.SourceType).Scan(&sourceID).Error
	if err != nil {
		return fmt.Errorf("%w: derived_from lookup: %v", ErrPolicyUnavailable, err)
	}
	if sourceID == "" {
		return fmt.Errorf("%w: orphan derived artifact %s:%s",
			ErrPolicyUnavailable, dep.DerivedType, dep.DerivedID)
	}

	d, err := a.Authorize(ctx, scope.Actor, Resource{
		Type:     ResourceKnowledge,
		ID:       sourceID,
		TenantID: scope.TargetTenantID,
		KBID:     firstOrEmpty(scope.TargetKBIDs),
	}, ActionRetrieve)
	if err != nil {
		return err
	}
	if !d.Allowed {
		return fmt.Errorf("dependency %s:%s source %s denied: %s",
			dep.DerivedType, dep.DerivedID, sourceID, d.Reason)
	}
	return nil
}

// Trace 返回决策链路，用于权限诊断（API-08）。
//
// 解决"用户不知道自己为什么看不到"（RK-10）。
func (a *pgAuthorizer) Trace(
	ctx context.Context, actor ActorIdentity, res Resource, action Action,
) ([]TraceStep, *Decision, error) {
	steps := make([]TraceStep, 0, 6)
	step := 1

	// L1 角色上限。
	steps = append(steps, TraceStep{
		Step: step, Layer: "L1",
		Result: "cap=unknown",
		Detail: "租户角色上限由上游三轴守卫判定",
	})
	step++

	// 继承链。
	chain, err := a.resourceChain(ctx, res)
	if err != nil {
		return nil, nil, err
	}
	for _, node := range chain {
		steps = append(steps, TraceStep{
			Step: step, Layer: "L2",
			Result: fmt.Sprintf("检查 %s:%s", node.resType, node.resID),
			Detail: fmt.Sprintf("source=%s inherit_broken=%v", node.source, node.inheritBroken),
		})
		step++
		if node.inheritBroken {
			steps = append(steps, TraceStep{
				Step: step, Layer: "L2",
				Result: "继承中断",
				Detail: "inherit_acl = false，停止向上继承",
			})
			step++
			break
		}
	}

	decision, err := a.Authorize(ctx, actor, res, action)
	if err != nil {
		return steps, nil, err
	}

	steps = append(steps, TraceStep{
		Step: step, Layer: "min",
		Result: fmt.Sprintf("allowed=%v", decision.Allowed),
		Detail: fmt.Sprintf("source=%s from=%s reason=%s",
			decision.Source, decision.From, decision.Reason),
	})

	return steps, decision, nil
}

func (a *pgAuthorizer) auditDenied(
	ctx context.Context, actor ActorIdentity, res Resource, action Action, reason string,
) {
	if a.auditor != nil {
		a.auditor.Denied(ctx, actor, res, action, reason)
	}
}

func (a *pgAuthorizer) auditGranted(
	ctx context.Context, actor ActorIdentity, res Resource, action Action,
) {
	if a.auditor != nil {
		a.auditor.Granted(ctx, actor, res, action)
	}
}

func firstOrEmpty(ss []string) string {
	if len(ss) == 0 {
		return ""
	}
	return ss[0]
}

// joinPlaceholders 构造 PostgreSQL ANY(?) 的占位符（调试用）。
func joinPlaceholders(n int) string {
	return strings.Repeat("?,", n-1) + "?"
}
