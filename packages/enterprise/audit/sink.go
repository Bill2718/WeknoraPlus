//go:build enterprise

// Package audit 实现企业级访问类审计。
//
// 设计要点（见 docs/企业级权限管理升级方案.md 12.1）：
//   - 禁止记录文档正文、完整提问、模型提示词、原始 URL 令牌、数据源凭据、
//     原始错误堆栈（审计日志本身不能成为泄露面）
//   - search.denied 只记录策略判定结果，不记录被拦截内容的 ID 列表
//     （避免"为审计而越权访问内容本身"）
//   - 高敏访问（原件交付）先持久化再交付
package audit

import (
	"context"
	"encoding/json"
	"time"

	"gorm.io/gorm"
)

// Action 是审计动作常量。
//
// 命名对齐上游 AuditAction 风格（domain.verb），
// 但放在企业包内以避免修改上游 internal/types/audit_log.go。
type Action string

const (
	// ActionKnowledgePreview 预览会话签发。
	ActionKnowledgePreview Action = "knowledge.preview"
	// ActionKnowledgeDownload 原件交付（先持久化再交付）。
	ActionKnowledgeDownload Action = "knowledge.download"
	// ActionKnowledgeExport 批量导出 / 打印版交付。
	ActionKnowledgeExport Action = "knowledge.export"
	// ActionSearchHit 检索召回。
	ActionSearchHit Action = "search.hit"
	// ActionSearchDenied 策略判定拒绝。
	//
	// 关键：只记录 actor / action / reason / policy_version，
	// 不记录被拦截内容的 ID 列表（见 12.1.1）。
	ActionSearchDenied Action = "search.denied"
	// ActionACLGrant 授权条目新增。
	ActionACLGrant Action = "acl.grant"
	// ActionACLRevoke 授权条目移除。
	ActionACLRevoke Action = "acl.revoke"
	// ActionACLInheritBreak 继承开关变更。
	ActionACLInheritBreak Action = "acl.inherit_break"
	// ActionFolderCreate 文件夹创建。
	ActionFolderCreate Action = "folder.create"
	// ActionFolderMove 文件夹移动。
	ActionFolderMove Action = "folder.move"
	// ActionFolderRename 文件夹重命名。
	ActionFolderRename Action = "folder.rename"
	// ActionFolderDelete 文件夹删除。
	ActionFolderDelete Action = "folder.delete"
	// ActionShareGrant 跨 BG 分享许可授予。
	ActionShareGrant Action = "share.grant"
	// ActionShareRevoke 跨 BG 分享许可撤销。
	ActionShareRevoke Action = "share.revoke"
	// ActionPublish 版本发布。
	ActionPublish Action = "publish"
	// ActionWithdraw 版本撤回。
	ActionWithdraw Action = "withdraw"
	// ActionIdentityBind 企业身份绑定。
	ActionIdentityBind Action = "identity.bind"
	// ActionIdentityDisable 企业身份停用。
	ActionIdentityDisable Action = "identity.disable"
	// ActionEmergencyAccess 紧急受审授权。
	ActionEmergencyAccess Action = "emergency_access"
	// ActionInternalBypass 内部路径绕过（白名单）。
	ActionInternalBypass Action = "internal.bypass"
	// ActionAuthzFailed 授权决策异常（fail-closed）。
	ActionAuthzFailed Action = "authz.failed"
)

// RetentionDays 返回该动作的建议保留天数。
//
// 管理类（权限变更、发布、身份）保留 1 年；
// 访问类（预览、下载、检索）保留 180 天。
// 最终以集团内部标准为准。
func (a Action) RetentionDays() int {
	switch a {
	case ActionACLGrant, ActionACLRevoke, ActionACLInheritBreak,
		ActionFolderCreate, ActionFolderMove, ActionFolderRename, ActionFolderDelete,
		ActionShareGrant, ActionShareRevoke,
		ActionPublish, ActionWithdraw,
		ActionIdentityBind, ActionIdentityDisable,
		ActionEmergencyAccess, ActionSearchDenied, ActionAuthzFailed:
		return 365
	}
	return 180
}

// IsHighSensitivity 报告该动作是否需先持久化再交付。
//
// 原件下载与导出是低频高敏操作，值得同步落盘；
// 预览页级请求与检索命中为高频操作，须异步批量（否则成性能瓶颈）。
func (a Action) IsHighSensitivity() bool {
	switch a {
	case ActionKnowledgeDownload, ActionKnowledgeExport,
		ActionACLGrant, ActionACLRevoke, ActionACLInheritBreak,
		ActionPublish, ActionWithdraw, ActionEmergencyAccess:
		return true
	}
	return false
}

// Event 是一条审计事件。
//
// 字段设计遵循"最小必要"：不含正文、提问、提示词、令牌、凭据、堆栈。
type Event struct {
	// TenantID 租户。
	TenantID int64
	// ActorUserID 执行主体用户。
	ActorUserID string
	// ActorGroups 主体所属用户组（脱敏后的 ID 列表）。
	ActorGroups []string
	// RealCallerUserID 真实调用人（共享场景下与 Actor 不同）。
	RealCallerUserID string
	// Channel 调用渠道：web / api / mcp / agent / im / embed / cli。
	Channel string
	// Action 审计动作。
	Action Action
	// ResourceType 资源类型。
	ResourceType string
	// ResourceID 资源 ID。
	ResourceID string
	// ResourceVersion 资源版本 ID（版本发布后必需）。
	ResourceVersion string
	// KBID 所属知识库。
	KBID string
	// PolicyVersion 判定时的策略版本。
	PolicyVersion uint64
	// Outcome 结果：success / denied / error。
	Outcome string
	// Reason 判定理由（不含敏感内容）。
	Reason string
	// RequestID 请求关联 ID。
	RequestID string
	// ClientIP 客户端 IP。
	ClientIP string
	// UserAgent 客户端 UA（截断）。
	UserAgent string
	// Extra 扩展字段（不得含敏感内容）。
	Extra map[string]any
	// OccurredAt 发生时刻。
	OccurredAt time.Time
}

// Sink 是审计事件的写入接口。
type Sink interface {
	// Append 追加事件。高敏事件须同步落盘后返回。
	Append(ctx context.Context, ev Event) error
	// AppendBatch 批量追加（异步路径）。
	AppendBatch(ctx context.Context, evs []Event) error
}

// pgSink 基于 PostgreSQL 的审计实现。
//
// 复用上游 audit_logs 表（schema 通用：action / target_type / target_id /
// details JSONB），不修改表结构，仅新增 action 常量。
type pgSink struct {
	db *gorm.DB
}

// NewSink 构造审计写入器。
func NewSink(db *gorm.DB) Sink { return &pgSink{db: db} }

// auditRow 对应上游 audit_logs 表结构。
type auditRow struct {
	TenantID      int64
	ActorUserID   string
	ActorRole     string
	Action        string
	TargetType    string
	TargetID      string
	TargetUserID  string
	RequestPath   string
	RequestMethod string
	Outcome       string
	Details       []byte
	CreatedAt     time.Time
}

// TableName 指定表名（复用上游）。
func (auditRow) TableName() string { return "audit_logs" }

// Append 追加单条事件。
func (s *pgSink) Append(ctx context.Context, ev Event) error {
	details, err := s.buildDetails(ev)
	if err != nil {
		return err
	}
	occurred := ev.OccurredAt
	if occurred.IsZero() {
		occurred = time.Now().UTC()
	}
	row := auditRow{
		TenantID:     ev.TenantID,
		ActorUserID:  ev.ActorUserID,
		ActorRole:    ev.Channel,
		Action:       string(ev.Action),
		TargetType:   ev.ResourceType,
		TargetID:     ev.ResourceID,
		TargetUserID: ev.RealCallerUserID,
		Outcome:      s.outcome(ev),
		Details:      details,
		CreatedAt:    occurred,
	}
	return s.db.WithContext(ctx).Create(&row).Error
}

// AppendBatch 批量追加。
func (s *pgSink) AppendBatch(ctx context.Context, evs []Event) error {
	if len(evs) == 0 {
		return nil
	}
	rows := make([]auditRow, 0, len(evs))
	for _, ev := range evs {
		details, err := s.buildDetails(ev)
		if err != nil {
			return err
		}
		occurred := ev.OccurredAt
		if occurred.IsZero() {
			occurred = time.Now().UTC()
		}
		rows = append(rows, auditRow{
			TenantID:     ev.TenantID,
			ActorUserID:  ev.ActorUserID,
			ActorRole:    ev.Channel,
			Action:       string(ev.Action),
			TargetType:   ev.ResourceType,
			TargetID:     ev.ResourceID,
			TargetUserID: ev.RealCallerUserID,
			Outcome:      s.outcome(ev),
			Details:      details,
			CreatedAt:    occurred,
		})
	}
	return s.db.WithContext(ctx).CreateInBatches(rows, 100).Error
}

// outcome 推导结果标识。
func (s *pgSink) outcome(ev Event) string {
	if ev.Outcome != "" {
		return ev.Outcome
	}
	return "success"
}

// buildDetails 构造 details JSONB。
//
// 安全约束：只写入白名单字段，不写入正文、提问、提示词、令牌、凭据、堆栈。
func (s *pgSink) buildDetails(ev Event) ([]byte, error) {
	d := map[string]any{
		"kb_id":          ev.KBID,
		"policy_version": ev.PolicyVersion,
		"retention_days": ev.Action.RetentionDays(),
	}
	if ev.ResourceVersion != "" {
		d["resource_version"] = ev.ResourceVersion
	}
	if ev.Reason != "" {
		d["reason"] = truncate(ev.Reason, 512)
	}
	if ev.RequestID != "" {
		d["request_id"] = ev.RequestID
	}
	if ev.ClientIP != "" {
		d["client_ip"] = ev.ClientIP
	}
	if ev.UserAgent != "" {
		d["user_agent"] = truncate(ev.UserAgent, 256)
	}
	if len(ev.ActorGroups) > 0 {
		d["actor_groups"] = ev.ActorGroups
	}
	// 扩展字段：调用方负责确保不含敏感内容。
	for k, v := range ev.Extra {
		if isAllowedExtraKey(k) {
			d[k] = v
		}
	}
	return json.Marshal(d)
}

// allowedExtraKeys 是扩展字段白名单。
//
// 显式白名单而非黑名单：新增字段须评审后才能记录，
// 防止实现者无意间写入敏感内容。
var allowedExtraKeys = map[string]bool{
	"affected_subject_count": true, // 继承断开时受影响主体数
	"watermark_applied":      true, // 是否叠加水印
	"transfer_outcome":       true, // 传输结局
	"filtered_count":         true, // 被过滤的命中数量（不含 ID）
	"share_grant_id":         true,
	"expires_at":             true,
	"generation":             true,
	"visible_ratio":          true,
	"topk_expanded":          true,
	"engine_type":            true,
	"channel":                true,
}

// isAllowedExtraKey 报告扩展键是否在白名单内。
func isAllowedExtraKey(k string) bool { return allowedExtraKeys[k] }

// truncate 截断字符串，防止超长内容写入审计。
func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "...(truncated)"
}
