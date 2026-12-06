//go:build enterprise

// Package publish 实现二期文档版本与发布状态机。
//
// 设计要点（见 docs/企业级权限管理升级方案.md 6.7 / VR-01~VR-08）：
//   - 企业场景 SOP/制度类知识必须「先审核再生效」，旧版需留痕
//   - 草稿与历史版本不进员工端（VR-08）：view 权限不覆盖草稿
//   - 发布指针切换与授权水位更新、审计 outbox 写入在同一事务（VR-03）
//   - 撤回即时退出检索、预览与全部对外句柄（VR-05）
//   - 回滚不直接回退指针，而是创建新的受审发布事件（VR-06）
package publish

import (
	"context"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"
)

// State 是版本状态。
type State string

const (
	// StateDraft 草稿：仅 edit/manage 可见，不进员工端。
	StateDraft State = "draft"
	// StateInReview 待审核：审核中，同样不进员工端。
	StateInReview State = "in_review"
	// StatePublished 已发布：员工端可见。
	StatePublished State = "published"
	// StateSuperseded 已被新版本取代：历史留痕。
	StateSuperseded State = "superseded"
	// StateArchived 已归档。
	StateArchived State = "archived"
	// StateWithdrawn 已撤回：即时退出检索与预览。
	StateWithdrawn State = "withdrawn"
)

// Valid 报告状态是否合法。
func (s State) Valid() bool {
	switch s {
	case StateDraft, StateInReview, StatePublished,
		StateSuperseded, StateArchived, StateWithdrawn:
		return true
	}
	return false
}

// IsEmployeeVisible 报告该状态是否对员工端可见。
//
// 关键（VR-08 / BR-06）：草稿与历史版本不进员工端。
// view 权限不覆盖草稿，草稿可见性由 edit/manage 决定。
func (s State) IsEmployeeVisible() bool { return s == StatePublished }

// 错误定义。
var (
	// ErrInvalidTransition 非法状态转换。
	ErrInvalidTransition = errors.New("publish: invalid state transition")
	// ErrNotFound 版本不存在。
	ErrNotFound = errors.New("publish: revision not found")
	// ErrNoPublishedRevision 当前无发布版本。
	ErrNoPublishedRevision = errors.New("publish: no published revision")
	// ErrFenceMismatch 版本围栏不匹配（并发冲突）。
	ErrFenceMismatch = errors.New("publish: fence mismatch")
	// ErrNotReady 版本未就绪（解析/索引/预览未完成）。
	ErrNotReady = errors.New("publish: revision not ready")
)

// Revision 是一个文档版本。
type Revision struct {
	ID          string `gorm:"column:id;primaryKey;type:varchar(36)"`
	TenantID    int64  `gorm:"column:tenant_id;not null"`
	KBID        string `gorm:"column:kb_id;not null;type:varchar(36)"`
	KnowledgeID string `gorm:"column:knowledge_id;not null;type:varchar(36)"`
	// Generation 加工代次。每次发布递增，用于版本围栏。
	Generation uint64 `gorm:"column:generation;not null"`
	State      State  `gorm:"column:state;not null;type:varchar(16)"`
	// Ready 标记解析、索引、预览、审核是否全部就绪。
	// 未就绪的版本不允许切换发布指针（VR-03）。
	Ready       bool       `gorm:"column:ready;not null"`
	CreatedBy   string     `gorm:"column:created_by;type:varchar(36)"`
	CreatedAt   time.Time  `gorm:"column:created_at"`
	UpdatedAt   time.Time  `gorm:"column:updated_at"`
	PublishedAt *time.Time `gorm:"column:published_at"`
	WithdrawnAt *time.Time `gorm:"column:withdrawn_at"`
}

// TableName 指定表名。
func (Revision) TableName() string { return "ent_revisions" }

// allowedTransitions 是合法状态转换表。
//
// 关键约束：
//   - draft → in_review → published（先审核再生效）
//   - published → superseded（新版本发布时自动转换）
//   - published → withdrawn（撤回，即时退出）
//   - superseded → published 仅通过回滚的新发布事件（VR-06），不直接回退指针
var allowedTransitions = map[State][]State{
	StateDraft:      {StateInReview, StateArchived},
	StateInReview:   {StatePublished, StateDraft, StateArchived},
	StatePublished:  {StateSuperseded, StateWithdrawn, StateArchived},
	StateSuperseded: {StateArchived},
	StateWithdrawn:  {StateDraft, StateArchived},
	StateArchived:   {},
}

// CanTransition 报告状态转换是否合法。
func CanTransition(from, to State) bool {
	for _, allowed := range allowedTransitions[from] {
		if allowed == to {
			return true
		}
	}
	return false
}

// Service 是版本发布服务接口。
type Service interface {
	// CreateDraft 创建草稿版本。
	CreateDraft(ctx context.Context, tenantID int64, kbID, knowledgeID, createdBy string) (*Revision, error)

	// SubmitForReview 送审。
	SubmitForReview(ctx context.Context, tenantID int64, revisionID string) error

	// MarkReady 标记版本就绪（解析/索引/预览/审核全部完成）。
	MarkReady(ctx context.Context, tenantID int64, revisionID string) error

	// Publish 推进到 published 并原子递增 Generation。
	//
	// 关键（VR-03）：发布指针切换与授权水位更新、审计 outbox 写入
	// 必须在同一事务。任一失败则整体回滚，旧版本继续可用。
	Publish(ctx context.Context, tenantID int64, revisionID string) (*Revision, error)

	// Withdraw 撤回当前发布版本。
	//
	// 关键（VR-05）：即时退出检索召回、预览与全部对外句柄。
	Withdraw(ctx context.Context, tenantID int64, knowledgeID string) error

	// Rollback 回滚到历史版本。
	//
	// 关键（VR-06）：不直接回退指针，而是创建新的受审发布事件
	// 并复核当前授权。
	Rollback(ctx context.Context, tenantID int64, knowledgeID, targetRevisionID string) (*Revision, error)

	// Current 返回当前发布版本。
	Current(ctx context.Context, tenantID int64, knowledgeID string) (*Revision, error)

	// Fence 返回版本围栏（当前 Generation）。
	Fence(ctx context.Context, tenantID int64, knowledgeID string) (uint64, error)

	// List 返回文档的全部版本（按代次倒序）。
	List(ctx context.Context, tenantID int64, knowledgeID string) ([]Revision, error)
}

// AuditOutbox 接收发布事件的可靠投递。
type AuditOutbox interface {
	// Enqueue 在同一事务内写入审计事件。
	Enqueue(ctx context.Context, tx *gorm.DB, event PublishEvent) error
}

// PublishEvent 是发布事件。
type PublishEvent struct {
	TenantID    int64
	KBID        string
	KnowledgeID string
	RevisionID  string
	Action      string // publish / withdraw / rollback / submit / ready
	Generation  uint64
	ActorUserID string
	OccurredAt  time.Time
}

// WatermarkBumper 递增授权水位（撤权与版本切换共用）。
//
// 版本切换必须递增 acl_version，否则旧预览句柄仍可用（AC-49）。
type WatermarkBumper interface {
	// Bump 在同一事务内递增授权水位。
	Bump(ctx context.Context, tx *gorm.DB, tenantID int64, kbID, knowledgeID string) (uint64, error)
}

// pgService 是基于 PostgreSQL 的实现。
type pgService struct {
	db      *gorm.DB
	outbox  AuditOutbox
	bump    WatermarkBumper
	newID   func() string
	nowFunc func() time.Time
}

// NewService 构造服务。
func NewService(
	db *gorm.DB, outbox AuditOutbox, bump WatermarkBumper, newID func() string,
) Service {
	if newID == nil {
		newID = newUUID
	}
	return &pgService{
		db:      db,
		outbox:  outbox,
		bump:    bump,
		newID:   newID,
		nowFunc: func() time.Time { return time.Now().UTC() },
	}
}

// CreateDraft 创建草稿版本。
func (s *pgService) CreateDraft(
	ctx context.Context, tenantID int64, kbID, knowledgeID, createdBy string,
) (*Revision, error) {
	// 递增 Generation，保证每次草稿有独立代次。
	var maxGen uint64
	err := s.db.WithContext(ctx).Model(&Revision{}).
		Where("tenant_id = ? AND knowledge_id = ?", tenantID, knowledgeID).
		Select("COALESCE(MAX(generation), 0)").
		Scan(&maxGen).Error
	if err != nil {
		return nil, err
	}

	rev := &Revision{
		ID:          s.newID(),
		TenantID:    tenantID,
		KBID:        kbID,
		KnowledgeID: knowledgeID,
		Generation:  maxGen + 1,
		State:       StateDraft,
		Ready:       false,
		CreatedBy:   createdBy,
		CreatedAt:   s.nowFunc(),
		UpdatedAt:   s.nowFunc(),
	}

	if err := s.db.WithContext(ctx).Create(rev).Error; err != nil {
		return nil, err
	}
	return rev, nil
}

// SubmitForReview 送审。
func (s *pgService) SubmitForReview(ctx context.Context, tenantID int64, revisionID string) error {
	return s.transition(ctx, tenantID, revisionID, StateInReview, "submit")
}

// MarkReady 标记版本就绪。
func (s *pgService) MarkReady(ctx context.Context, tenantID int64, revisionID string) error {
	rev, err := s.get(ctx, tenantID, revisionID)
	if err != nil {
		return err
	}
	if rev.State != StateInReview {
		return fmt.Errorf("%w: 只有待审核版本可标记就绪，当前 %s",
			ErrInvalidTransition, rev.State)
	}

	return s.db.WithContext(ctx).Model(&Revision{}).
		Where("tenant_id = ? AND id = ?", tenantID, revisionID).
		Updates(map[string]any{
			"ready":      true,
			"updated_at": s.nowFunc(),
		}).Error
}

// Publish 发布版本。
//
// 关键（VR-03）：以下操作必须在同一事务：
//  1. 旧 published 版本转 superseded
//  2. 新版本转 published
//  3. 递增授权水位（否则旧预览句柄仍可用）
//  4. 写审计 outbox
//
// 任一失败则整体回滚，旧版本继续可用。
func (s *pgService) Publish(ctx context.Context, tenantID int64, revisionID string) (*Revision, error) {
	var published *Revision

	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var rev Revision
		err := tx.Where("tenant_id = ? AND id = ?", tenantID, revisionID).
			First(&rev).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}

		// 状态转换合法性。
		if !CanTransition(rev.State, StatePublished) {
			return fmt.Errorf("%w: %s -> %s", ErrInvalidTransition, rev.State, StatePublished)
		}

		// 就绪检查：解析/索引/预览/审核必须全部完成（VR-03）。
		if !rev.Ready {
			return fmt.Errorf("%w: 解析/索引/预览/审核未全部完成", ErrNotReady)
		}

		now := s.nowFunc()

		// 1. 旧 published 版本转 superseded。
		err = tx.Model(&Revision{}).
			Where("tenant_id = ? AND knowledge_id = ? AND state = ? AND id <> ?",
				tenantID, rev.KnowledgeID, StatePublished, revisionID).
			Updates(map[string]any{
				"state":      StateSuperseded,
				"updated_at": now,
			}).Error
		if err != nil {
			return err
		}

		// 2. 新版本转 published。
		err = tx.Model(&Revision{}).
			Where("tenant_id = ? AND id = ?", tenantID, revisionID).
			Updates(map[string]any{
				"state":        StatePublished,
				"published_at": now,
				"updated_at":   now,
			}).Error
		if err != nil {
			return err
		}

		// 3. 递增授权水位（版本切换必须使旧预览句柄失效）。
		var fence uint64
		if s.bump != nil {
			fence, err = s.bump.Bump(ctx, tx, tenantID, rev.KBID, rev.KnowledgeID)
			if err != nil {
				return fmt.Errorf("bump watermark: %w", err)
			}
		}

		// 4. 写审计 outbox（同一事务，保证不丢）。
		if s.outbox != nil {
			err = s.outbox.Enqueue(ctx, tx, PublishEvent{
				TenantID:    tenantID,
				KBID:        rev.KBID,
				KnowledgeID: rev.KnowledgeID,
				RevisionID:  revisionID,
				Action:      "publish",
				Generation:  fence,
				OccurredAt:  now,
			})
			if err != nil {
				return fmt.Errorf("enqueue audit: %w", err)
			}
		}

		rev.State = StatePublished
		rev.PublishedAt = &now
		published = &rev
		return nil
	})

	if err != nil {
		return nil, err
	}
	return published, nil
}

// Withdraw 撤回当前发布版本。
//
// 关键（VR-05）：即时退出检索召回、预览与全部对外句柄。
// 异步清理原件、预览、索引、缓存与派生产物。
func (s *pgService) Withdraw(ctx context.Context, tenantID int64, knowledgeID string) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var rev Revision
		err := tx.Where("tenant_id = ? AND knowledge_id = ? AND state = ?",
			tenantID, knowledgeID, StatePublished).
			First(&rev).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrNoPublishedRevision
		}
		if err != nil {
			return err
		}

		now := s.nowFunc()
		err = tx.Model(&Revision{}).
			Where("tenant_id = ? AND id = ?", tenantID, rev.ID).
			Updates(map[string]any{
				"state":        StateWithdrawn,
				"withdrawn_at": now,
				"updated_at":   now,
			}).Error
		if err != nil {
			return err
		}

		// 递增授权水位：撤回应使所有对外句柄失效。
		if s.bump != nil {
			if _, err := s.bump.Bump(ctx, tx, tenantID, rev.KBID, knowledgeID); err != nil {
				return fmt.Errorf("bump watermark: %w", err)
			}
		}

		if s.outbox != nil {
			return s.outbox.Enqueue(ctx, tx, PublishEvent{
				TenantID:    tenantID,
				KBID:        rev.KBID,
				KnowledgeID: knowledgeID,
				RevisionID:  rev.ID,
				Action:      "withdraw",
				OccurredAt:  now,
			})
		}
		return nil
	})
}

// Rollback 回滚到历史版本。
//
// 关键（VR-06）：不直接回退指针，而是创建新的受审发布事件
// 并复核当前授权。直接回退指针会绕过审核流程。
func (s *pgService) Rollback(
	ctx context.Context, tenantID int64, knowledgeID, targetRevisionID string,
) (*Revision, error) {
	var newRev *Revision

	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var target Revision
		err := tx.Where("tenant_id = ? AND id = ?", tenantID, targetRevisionID).
			First(&target).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if target.KnowledgeID != knowledgeID {
			return fmt.Errorf("%w: 版本不属于该文档", ErrInvalidTransition)
		}

		// 创建新的受审发布事件（而非直接回退指针）。
		var maxGen uint64
		err = tx.Model(&Revision{}).
			Where("tenant_id = ? AND knowledge_id = ?", tenantID, knowledgeID).
			Select("COALESCE(MAX(generation), 0)").
			Scan(&maxGen).Error
		if err != nil {
			return err
		}

		now := s.nowFunc()
		rev := &Revision{
			ID:          s.newID(),
			TenantID:    tenantID,
			KBID:        target.KBID,
			KnowledgeID: knowledgeID,
			Generation:  maxGen + 1,
			State:       StateInReview, // 进入审核，而非直接发布
			Ready:       false,
			CreatedBy:   target.CreatedBy,
			CreatedAt:   now,
			UpdatedAt:   now,
		}
		if err := tx.Create(rev).Error; err != nil {
			return err
		}

		if s.outbox != nil {
			err = s.outbox.Enqueue(ctx, tx, PublishEvent{
				TenantID:    tenantID,
				KBID:        target.KBID,
				KnowledgeID: knowledgeID,
				RevisionID:  rev.ID,
				Action:      "rollback",
				Generation:  rev.Generation,
				OccurredAt:  now,
			})
			if err != nil {
				return err
			}
		}

		newRev = rev
		return nil
	})

	if err != nil {
		return nil, err
	}
	return newRev, nil
}

// Current 返回当前发布版本。
func (s *pgService) Current(
	ctx context.Context, tenantID int64, knowledgeID string,
) (*Revision, error) {
	var rev Revision
	err := s.db.WithContext(ctx).
		Where("tenant_id = ? AND knowledge_id = ? AND state = ?",
			tenantID, knowledgeID, StatePublished).
		First(&rev).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrNoPublishedRevision
	}
	if err != nil {
		return nil, err
	}
	return &rev, nil
}

// Fence 返回版本围栏。
func (s *pgService) Fence(ctx context.Context, tenantID int64, knowledgeID string) (uint64, error) {
	var maxGen uint64
	err := s.db.WithContext(ctx).Model(&Revision{}).
		Where("tenant_id = ? AND knowledge_id = ?", tenantID, knowledgeID).
		Select("COALESCE(MAX(generation), 0)").
		Scan(&maxGen).Error
	return maxGen, err
}

// List 返回全部版本（按代次倒序）。
func (s *pgService) List(
	ctx context.Context, tenantID int64, knowledgeID string,
) ([]Revision, error) {
	var out []Revision
	err := s.db.WithContext(ctx).
		Where("tenant_id = ? AND knowledge_id = ?", tenantID, knowledgeID).
		Order("generation DESC").
		Find(&out).Error
	return out, err
}

// transition 执行简单状态转换。
func (s *pgService) transition(
	ctx context.Context, tenantID int64, revisionID string, to State, action string,
) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var rev Revision
		err := tx.Where("tenant_id = ? AND id = ?", tenantID, revisionID).
			First(&rev).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}

		if !CanTransition(rev.State, to) {
			return fmt.Errorf("%w: %s -> %s", ErrInvalidTransition, rev.State, to)
		}

		now := s.nowFunc()
		err = tx.Model(&Revision{}).
			Where("tenant_id = ? AND id = ?", tenantID, revisionID).
			Updates(map[string]any{
				"state":      to,
				"updated_at": now,
			}).Error
		if err != nil {
			return err
		}

		if s.outbox != nil {
			return s.outbox.Enqueue(ctx, tx, PublishEvent{
				TenantID:    tenantID,
				KBID:        rev.KBID,
				KnowledgeID: rev.KnowledgeID,
				RevisionID:  revisionID,
				Action:      action,
				Generation:  rev.Generation,
				OccurredAt:  now,
			})
		}
		return nil
	})
}

// get 查询版本。
func (s *pgService) get(ctx context.Context, tenantID int64, revisionID string) (*Revision, error) {
	var rev Revision
	err := s.db.WithContext(ctx).
		Where("tenant_id = ? AND id = ?", tenantID, revisionID).
		First(&rev).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &rev, nil
}
