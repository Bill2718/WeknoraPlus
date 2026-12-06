//go:build enterprise

// Package api 提供企业权限管理的 HTTP 接口。
//
// 设计约束（见 docs/架构实现方案-梁承宇.md §3.10）：
//   - 路由挂在 /api/v1/enterprise/*，不改上游路由文件
//   - 错误码语义明确：400 参数非法 / 403 无权 / 404 资源不存在
//     / 409 冲突（版本、条目上限、重名）/ 422 语义错误（前置动作未满足）
//   - 隐匿资源：无权访问与资源不存在返回相同状态，避免通过 403 推断存在性
//   - 全量替换（PUT）必须先返回差异并要求显式确认，防静默删权
package api

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/packages/enterprise/acl"
	"github.com/Tencent/WeKnora/packages/enterprise/store"
)

// Handler 承载企业 ACL 接口。
type Handler struct {
	store      store.ACLStore
	authorizer acl.Authorizer
	auditor    AccessAuditor
}

// AccessAuditor 记录接口层的授权拒绝与变更事件。
type AccessAuditor interface {
	Denied(c *gin.Context, actor acl.ActorIdentity, res acl.Resource, action acl.Action, reason string)
}

// NewHandler 构造 handler。
func NewHandler(s store.ACLStore, az acl.Authorizer, auditor AccessAuditor) *Handler {
	return &Handler{store: s, authorizer: az, auditor: auditor}
}

// Register 挂载 ACL 路由。
//
// 一期范围：entries 的增删查 + 诊断。
// 批量与「我的权限」见 RegisterExtended（二期）。
func (h *Handler) Register(v1 *gin.RouterGroup) {
	g := v1.Group("/enterprise/acl")
	{
		g.GET("/entries", h.ListEntries)
		g.POST("/entries", h.CreateEntry)
		g.DELETE("/entries/:id", h.DeleteEntry)
		g.POST("/diagnose", h.Diagnose)
	}
}

// RegisterExtended 挂载二期扩展路由。
func (h *Handler) RegisterExtended(v1 *gin.RouterGroup) {
	g := v1.Group("/enterprise/acl")
	{
		g.POST("/batch", h.BatchGrant)
		g.GET("/my-permissions", h.MyPermissions)
	}
}

// --- 请求/响应结构 ---

// EntryDTO 是 ACL 条目的对外表示。
//
// 注意：不暴露 Inherited（内部物化标记）与 SubjectKey（数据库生成列）。
type EntryDTO struct {
	ID           uint64  `json:"id"`
	ResourceType string  `json:"resource_type"`
	ResourceID   string  `json:"resource_id"`
	SubjectType  string  `json:"subject_type"`
	SubjectID    string  `json:"subject_id"`
	Action       string  `json:"action"`
	Effect       string  `json:"effect"`
	ExpiresAt    *string `json:"expires_at,omitempty"`
	CreatedAt    string  `json:"created_at"`
}

// CreateEntryRequest 是创建授权条目的请求。
type CreateEntryRequest struct {
	ResourceType string  `json:"resource_type" binding:"required"`
	ResourceID   string  `json:"resource_id" binding:"required"`
	KBID         string  `json:"kb_id" binding:"required"`
	SubjectType  string  `json:"subject_type" binding:"required"`
	SubjectID    string  `json:"subject_id"`
	Action       string  `json:"action" binding:"required"`
	Effect       string  `json:"effect"`
	ExpiresAt    *string `json:"expires_at,omitempty"`
}

// ListEntriesResponse 是条目列表响应。
type ListEntriesResponse struct {
	Items      []EntryDTO `json:"items"`
	ACLVersion uint64     `json:"acl_version"`
}

// CreateEntryResponse 是创建条目的响应。
type CreateEntryResponse struct {
	EntryID    uint64 `json:"entry_id"`
	ACLVersion uint64 `json:"acl_version"`
}

// DiagnoseRequest 是权限诊断请求。
type DiagnoseRequest struct {
	ResourceType string `json:"resource_type" binding:"required"`
	ResourceID   string `json:"resource_id" binding:"required"`
	KBID         string `json:"kb_id" binding:"required"`
	Action       string `json:"action" binding:"required"`
	// TargetUserID 为空时诊断当前调用者。
	TargetUserID string `json:"target_user_id,omitempty"`
}

// TraceStepDTO 是决策链路的一步。
type TraceStepDTO struct {
	Step   int    `json:"step"`
	Layer  string `json:"layer"`
	Result string `json:"result"`
	Detail string `json:"detail"`
}

// DiagnoseResponse 是权限诊断响应。
//
// 五类原因必须可辨识（US-P2-13 / BR-12）：
// no_grant / inherit_broken / deny_hit / role_cap / default_off
type DiagnoseResponse struct {
	Allowed      bool           `json:"allowed"`
	ReasonCode   string         `json:"reason_code"`
	Reason       string         `json:"reason"`
	Source       string         `json:"source"`
	From         string         `json:"from,omitempty"`
	RoleCap      string         `json:"role_cap,omitempty"`
	VersionFence uint64         `json:"version_fence"`
	Trace        []TraceStepDTO `json:"trace"`
}

// --- Handler 实现 ---

// ListEntries 返回资源上的 ACL 条目。
//
// 需要 manage 动作：查看授权配置本身是敏感操作。
func (h *Handler) ListEntries(c *gin.Context) {
	actor, ok := actorFrom(c)
	if !ok {
		abortUnauthorized(c)
		return
	}

	resType := c.Query("resource_type")
	resID := c.Query("resource_id")
	kbID := c.Query("kb_id")
	if resType == "" || resID == "" || kbID == "" {
		abortBadRequest(c, "ACL_INVALID_PARAM", "resource_type / resource_id / kb_id 必填")
		return
	}

	res := acl.Resource{
		Type:     acl.ResourceType(resType),
		ID:       resID,
		TenantID: actor.TenantID,
		KBID:     kbID,
	}
	if !res.Type.Valid() {
		abortBadRequest(c, "ACL_INVALID_RESOURCE_TYPE", "resource_type 非法")
		return
	}

	// 查看授权配置需要 manage 权限。
	if !h.requireAction(c, actor, res, acl.ActionManage) {
		return
	}

	entries, err := h.store.LookupEntries(c.Request.Context(), res)
	if err != nil {
		abortInternal(c, "ACL_STORE_ERROR", err)
		return
	}

	fence, err := h.store.CurrentFence(c.Request.Context(), actor.TenantID, []string{kbID})
	if err != nil {
		abortInternal(c, "ACL_FENCE_ERROR", err)
		return
	}

	items := make([]EntryDTO, 0, len(entries))
	for _, e := range entries {
		items = append(items, toDTO(e))
	}

	c.JSON(http.StatusOK, ListEntriesResponse{Items: items, ACLVersion: fence})
}

// CreateEntry 创建一条授权条目。
//
// 校验链：类型合法 → 动作合法 → 前置动作满足 → 条目上限 → 写入。
func (h *Handler) CreateEntry(c *gin.Context) {
	actor, ok := actorFrom(c)
	if !ok {
		abortUnauthorized(c)
		return
	}

	var req CreateEntryRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		abortBadRequest(c, "ACL_INVALID_BODY", "请求体格式错误")
		return
	}

	res := acl.Resource{
		Type:     acl.ResourceType(req.ResourceType),
		ID:       req.ResourceID,
		TenantID: actor.TenantID,
		KBID:     req.KBID,
	}
	if !res.Type.Valid() {
		abortBadRequest(c, "ACL_INVALID_RESOURCE_TYPE", "resource_type 非法")
		return
	}

	action := acl.Action(req.Action)
	if !action.Valid() {
		abortBadRequest(c, "ACL_INVALID_ACTION", "action 非法")
		return
	}

	subjectType := acl.SubjectType(req.SubjectType)
	if !subjectType.Valid() {
		abortBadRequest(c, "ACL_INVALID_SUBJECT_TYPE", "subject_type 非法")
		return
	}

	effect := req.Effect
	if effect == "" {
		effect = string(acl.EffectAllow)
	}
	if effect != string(acl.EffectAllow) && effect != string(acl.EffectDeny) {
		abortBadRequest(c, "ACL_INVALID_EFFECT", "effect 只能是 allow 或 deny")
		return
	}

	// 授权变更需要 manage 权限。
	if !h.requireAction(c, actor, res, acl.ActionManage) {
		return
	}

	// BR-21：禁止对 tenant_all 写 deny（会导致全员失权）。
	if subjectType == acl.SubjectTenantAll && effect == string(acl.EffectDeny) {
		abortUnprocessable(c, "ACL_TENANT_ALL_DENY_FORBIDDEN",
			"不能对 tenant_all 设置 deny；如需「除某人外全员可见」，请用 tenant_all allow + 该用户 deny")
		return
	}

	// AC-18 / EX-09：前置动作检查。
	// 授予 download 但主体无 view 时返回 422。
	if prereq, need := action.RequiresPrerequisite(); need {
		hasPrereq, err := h.subjectHasAction(c, actor, res, subjectType, req.SubjectID, prereq)
		if err != nil {
			abortInternal(c, "ACL_PREREQ_CHECK_ERROR", err)
			return
		}
		if !hasPrereq {
			abortUnprocessable(c, "ACL_PREREQUISITE_NOT_MET",
				"授予 "+string(action)+" 前需先授予 "+string(prereq))
			return
		}
	}

	// AC-31 / BR-13：条目上限检查（200 硬上限）。
	existing, err := h.store.LookupEntries(c.Request.Context(), res)
	if err != nil {
		abortInternal(c, "ACL_STORE_ERROR", err)
		return
	}
	if len(existing) >= acl.MaxEntriesPerResource {
		abortConflict(c, "ACL_ENTRY_LIMIT_EXCEEDED",
			"该资源的授权条目已达上限 "+strconv.Itoa(acl.MaxEntriesPerResource)+"，请改用用户组")
		return
	}

	// AC-36 / BR-10：同一主体同一动作不可同时存在 allow 与 deny。
	for _, e := range existing {
		if e.SubjectType == req.SubjectType && e.SubjectID == req.SubjectID &&
			e.Action == req.Action && e.Effect != effect {
			abortBadRequest(c, "ACL_CONFLICTING_EFFECT",
				"同一主体对同一动作已存在 "+e.Effect+" 条目，不能同时存在 allow 与 deny")
			return
		}
	}

	entry := store.EntACLEntry{
		TenantID:     actor.TenantID,
		KBID:         req.KBID,
		ResourceType: req.ResourceType,
		ResourceID:   req.ResourceID,
		SubjectType:  req.SubjectType,
		SubjectID:    req.SubjectID,
		Action:       req.Action,
		Effect:       effect,
		CreatedBy:    actor.UserID,
	}

	fence, err := h.store.Grant(c.Request.Context(), entry)
	if err != nil {
		abortInternal(c, "ACL_GRANT_FAILED", err)
		return
	}

	c.JSON(http.StatusOK, CreateEntryResponse{ACLVersion: fence})
}

// DeleteEntry 撤销一条授权条目。
//
// AC-32 / BR-14：任何资源至少保留一个 manage 主体，
// 撤销最后一个 manage 条目被拒绝。
func (h *Handler) DeleteEntry(c *gin.Context) {
	actor, ok := actorFrom(c)
	if !ok {
		abortUnauthorized(c)
		return
	}

	entryID, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil {
		abortBadRequest(c, "ACL_INVALID_ID", "条目 ID 非法")
		return
	}

	kbID := c.Query("kb_id")
	resType := c.Query("resource_type")
	resID := c.Query("resource_id")
	if kbID == "" || resType == "" || resID == "" {
		abortBadRequest(c, "ACL_INVALID_PARAM", "kb_id / resource_type / resource_id 必填")
		return
	}

	res := acl.Resource{
		Type:     acl.ResourceType(resType),
		ID:       resID,
		TenantID: actor.TenantID,
		KBID:     kbID,
	}

	if !h.requireAction(c, actor, res, acl.ActionManage) {
		return
	}

	// 最后一个 manage 主体保护（AC-32）。
	entries, err := h.store.LookupEntries(c.Request.Context(), res)
	if err != nil {
		abortInternal(c, "ACL_STORE_ERROR", err)
		return
	}
	manageCount := 0
	isTargetManage := false
	for _, e := range entries {
		if e.Action == string(acl.ActionManage) && e.Effect == string(acl.EffectAllow) {
			manageCount++
			if e.ID == entryID {
				isTargetManage = true
			}
		}
	}
	if isTargetManage && manageCount <= 1 {
		abortConflict(c, "ACL_LAST_MANAGE_PROTECTED",
			"不能撤销最后一个 manage 主体，否则该资源将无人可管理")
		return
	}

	if err := h.store.Revoke(c.Request.Context(), actor.TenantID, entryID); err != nil {
		abortInternal(c, "ACL_REVOKE_FAILED", err)
		return
	}

	fence, _ := h.store.CurrentFence(c.Request.Context(), actor.TenantID, []string{kbID})
	c.JSON(http.StatusOK, gin.H{"acl_version": fence})
}

// Diagnose 返回权限决策链路。
//
// 解决「用户不知道自己为什么看不到」（RK-10 / US-P1-11 / US-P2-13）。
// 响应必须能区分五类原因：no_grant / inherit_broken / deny_hit /
// role_cap / default_off。
func (h *Handler) Diagnose(c *gin.Context) {
	actor, ok := actorFrom(c)
	if !ok {
		abortUnauthorized(c)
		return
	}

	var req DiagnoseRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		abortBadRequest(c, "ACL_INVALID_BODY", "请求体格式错误")
		return
	}

	res := acl.Resource{
		Type:     acl.ResourceType(req.ResourceType),
		ID:       req.ResourceID,
		TenantID: actor.TenantID,
		KBID:     req.KBID,
	}
	if !res.Type.Valid() {
		abortBadRequest(c, "ACL_INVALID_RESOURCE_TYPE", "resource_type 非法")
		return
	}

	action := acl.Action(req.Action)
	if !action.Valid() {
		abortBadRequest(c, "ACL_INVALID_ACTION", "action 非法")
		return
	}

	// 诊断他人权限需要 manage；诊断自己无需额外权限。
	target := actor
	if req.TargetUserID != "" && req.TargetUserID != actor.UserID {
		if !h.requireAction(c, actor, res, acl.ActionManage) {
			return
		}
		target.UserID = req.TargetUserID
	}

	steps, decision, err := h.authorizer.Trace(c.Request.Context(), target, res, action)
	if err != nil {
		abortInternal(c, "ACL_TRACE_ERROR", err)
		return
	}
	if decision == nil {
		abortInternal(c, "ACL_TRACE_EMPTY", nil)
		return
	}

	fence, _ := h.store.CurrentFence(c.Request.Context(), actor.TenantID, []string{req.KBID})

	trace := make([]TraceStepDTO, 0, len(steps))
	for _, s := range steps {
		trace = append(trace, TraceStepDTO{
			Step: s.Step, Layer: s.Layer, Result: s.Result, Detail: s.Detail,
		})
	}

	c.JSON(http.StatusOK, DiagnoseResponse{
		Allowed:      decision.Allowed,
		ReasonCode:   classifyReason(decision),
		Reason:       decision.Reason,
		Source:       decision.Source,
		From:         decision.From,
		VersionFence: fence,
		Trace:        trace,
	})
}

// BatchGrant 批量授权（二期）。
func (h *Handler) BatchGrant(c *gin.Context) {
	abortNotImplemented(c, "ACL_BATCH_NOT_IMPLEMENTED", "批量授权属二期范围")
}

// MyPermissions 返回当前用户的权限列表（US-P3-02）。
//
// 安全约束（AC-64 / BR-22）：
//   - 只列有权资源
//   - 不返回无权资源计数或列表
//   - 不返回「总共有多少资源」（可推断无权资源存在）
//   - 游标分页，不用 offset（避免总量泄露）
//
// 这是三期唯一不依赖业务决策的功能，故提前实现。
func (h *Handler) MyPermissions(c *gin.Context) {
	actor, ok := actorFrom(c)
	if !ok {
		abortUnauthorized(c)
		return
	}

	// 主体键：用户自身 + 所属用户组 + 所属部门 + 全员。
	subjectKeys := buildSubjectKeys(actor)

	kbID := c.Query("kb_id")
	var kbIDs []string
	if kbID != "" {
		kbIDs = []string{kbID}
	}

	cursor := c.Query("cursor")
	limit := 0
	if l := c.Query("limit"); l != "" {
		if n, err := strconv.Atoi(l); err == nil && n > 0 {
			limit = n
		}
	}

	grants, nextCursor, err := h.store.ListSubjectGrants(
		c.Request.Context(), actor.TenantID, subjectKeys, kbIDs, cursor, limit,
	)
	if err != nil {
		abortInternal(c, "ACL_MY_PERMISSIONS_ERROR", err)
		return
	}

	items := make([]MyPermissionDTO, 0, len(grants))
	for _, g := range grants {
		items = append(items, MyPermissionDTO{
			ResourceType:  g.ResourceType,
			ResourceID:    g.ResourceID,
			KBID:          g.KBID,
			Action:        g.Action,
			Source:        g.Source,
			InheritedFrom: g.InheritedFrom,
		})
	}

	// 响应不含任何"无权资源"信息（AC-64）。
	c.JSON(http.StatusOK, MyPermissionsResponse{
		Items:      items,
		NextCursor: nextCursor,
	})
}

// buildSubjectKeys 构造主体键列表。
//
// 格式与 ent_acl_entries.subject_key 一致：subject_type:subject_id。
func buildSubjectKeys(actor acl.ActorIdentity) []string {
	keys := make([]string, 0, 4+len(actor.GroupIDs)+len(actor.DepartmentIDs))
	if actor.UserID != "" {
		keys = append(keys, string(acl.SubjectUser)+":"+actor.UserID)
	}
	for _, g := range actor.GroupIDs {
		keys = append(keys, string(acl.SubjectGroup)+":"+g)
	}
	for _, d := range actor.DepartmentIDs {
		keys = append(keys, string(acl.SubjectDepartment)+":"+d)
	}
	keys = append(keys, string(acl.SubjectTenantAll)+":")
	return keys
}

// --- 辅助函数 ---

// classifyReason 把决策映射为五类可辨识原因。
//
// 五类原因（US-P2-13）：no_grant / inherit_broken / deny_hit /
// role_cap / default_off。断开继承与 deny 命中必须可辨识。
func classifyReason(d *acl.Decision) string {
	if d.Allowed {
		switch d.Source {
		case "explicit":
			return "explicit_allow"
		case "inherit":
			return "inherited_allow"
		default:
			return "default_allow"
		}
	}

	// 拒绝原因分类
	if d.Effect == acl.EffectDeny {
		return "deny_hit"
	}
	if strings.Contains(d.Reason, "继承") || strings.Contains(d.Source, "inherit") {
		return "inherit_broken"
	}
	if strings.Contains(d.Source, "role") || strings.Contains(d.Reason, "角色") {
		return "role_cap"
	}
	if d.Source == "default" {
		return "default_off"
	}
	if d.Source == "prerequisite" {
		return "prerequisite_not_met"
	}
	return "no_grant"
}

// subjectHasAction 检查主体是否已有某动作的授权。
func (h *Handler) subjectHasAction(
	c *gin.Context, actor acl.ActorIdentity, res acl.Resource,
	subjectType acl.SubjectType, subjectID string, action acl.Action,
) (bool, error) {
	entries, err := h.store.LookupEntries(c.Request.Context(), res)
	if err != nil {
		return false, err
	}
	for _, e := range entries {
		if e.SubjectType != string(subjectType) || e.SubjectID != subjectID {
			continue
		}
		if e.Action != string(action) {
			continue
		}
		// deny 优先：存在 deny 即视为未获授权。
		if e.Effect == string(acl.EffectDeny) {
			return false, nil
		}
		if e.Effect == string(acl.EffectAllow) {
			return true, nil
		}
	}
	// 无条目时按动作默认值（view 默认允许，download 默认关闭）。
	return action.DefaultAllowed(), nil
}

// requireAction 执行授权检查，失败时已写响应并返回 false。
func (h *Handler) requireAction(
	c *gin.Context, actor acl.ActorIdentity, res acl.Resource, action acl.Action,
) bool {
	d, err := h.authorizer.Authorize(c.Request.Context(), actor, res, action)
	if err != nil {
		// 策略层不可用：fail-closed，返回 503（不得降级放行）。
		c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{
			"error":  "ACL_POLICY_UNAVAILABLE",
			"detail": "授权服务暂时不可用，请稍后重试",
		})
		return false
	}
	if d == nil || !d.Allowed {
		if h.auditor != nil {
			reason := ""
			if d != nil {
				reason = d.Reason
			}
			h.auditor.Denied(c, actor, res, action, reason)
		}
		// 隐匿资源：无权与不存在返回相同状态（AC-02 防侧信道）。
		c.AbortWithStatusJSON(http.StatusNotFound, gin.H{
			"error":  "ACL_RESOURCE_NOT_FOUND",
			"detail": "资源不存在或无权访问",
		})
		return false
	}
	return true
}

// actorFrom 从上游 context 派生 ACL 主体。
func actorFrom(c *gin.Context) (acl.ActorIdentity, bool) {
	caller := types.CallerFromContext(c.Request.Context())
	if caller.UserID == "" {
		return acl.ActorIdentity{}, false
	}
	return acl.ActorIdentity{
		TenantID:      int64(caller.TenantID),
		UserID:        caller.UserID,
		IsSystemAdmin: false, // 系统管理员不自动获得内容访问权（PR-05）
	}, true
}

// toDTO 转换为对外表示。
func toDTO(e store.EntACLEntry) EntryDTO {
	dto := EntryDTO{
		ID:           e.ID,
		ResourceType: e.ResourceType,
		ResourceID:   e.ResourceID,
		SubjectType:  e.SubjectType,
		SubjectID:    e.SubjectID,
		Action:       e.Action,
		Effect:       e.Effect,
		CreatedAt:    e.CreatedAt.Format("2006-01-02T15:04:05Z07:00"),
	}
	if e.ExpiresAt != nil {
		s := e.ExpiresAt.Format("2006-01-02T15:04:05Z07:00")
		dto.ExpiresAt = &s
	}
	return dto
}

// --- 统一错误响应 ---

func abortUnauthorized(c *gin.Context) {
	c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{
		"error": "ACL_UNAUTHORIZED", "detail": "未登录或身份无效",
	})
}

func abortBadRequest(c *gin.Context, code, detail string) {
	c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": code, "detail": detail})
}

func abortConflict(c *gin.Context, code, detail string) {
	c.AbortWithStatusJSON(http.StatusConflict, gin.H{"error": code, "detail": detail})
}

func abortUnprocessable(c *gin.Context, code, detail string) {
	c.AbortWithStatusJSON(http.StatusUnprocessableEntity, gin.H{"error": code, "detail": detail})
}

func abortNotImplemented(c *gin.Context, code, detail string) {
	c.AbortWithStatusJSON(http.StatusNotImplemented, gin.H{"error": code, "detail": detail})
}

func abortInternal(c *gin.Context, code string, err error) {
	detail := "内部错误"
	if err != nil {
		// 不暴露原始错误堆栈（可能含内部结构与数据，见 12.1.2）。
		detail = "授权操作失败，请稍后重试"
		_ = err
	}
	c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": code, "detail": detail})
}

// --- 我的权限（US-P3-02）---

// MyPermissionDTO 是一条权限记录。
//
// 不含任何「无权」暗示字段（AC-64）。
type MyPermissionDTO struct {
	ResourceType  string `json:"resource_type"`
	ResourceID    string `json:"resource_id"`
	KBID          string `json:"kb_id"`
	Action        string `json:"action"`
	Source        string `json:"source"`
	InheritedFrom string `json:"inherited_from,omitempty"`
}

// MyPermissionsResponse 是「我的权限」响应。
//
// 安全关键（AC-64 / BR-22）：
// 响应中不含 total / unauthorized_count / inaccessible_count 等
// 任何可推断无权资源存在的字段。
type MyPermissionsResponse struct {
	Items      []MyPermissionDTO `json:"items"`
	NextCursor string            `json:"next_cursor,omitempty"`
}
