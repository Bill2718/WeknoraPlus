// Package store persists document ACL state in PostgreSQL.
package store

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/documentacl/policy"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var (
	ErrNotFound              = errors.New("document not found")
	ErrInvalid               = errors.New("invalid ACL input")
	ErrConflict              = errors.New("ACL version conflict")
	ErrPolicyMissing         = errors.New("protected document has no policy")
	ErrExternalManaged       = errors.New("external ACL is managed by its source")
	ErrTransitionUnsupported = errors.New("transition to inherit is not yet supported")
)

type Store struct{ db *gorm.DB }

func New(db *gorm.DB) *Store { return &Store{db: db} }

type State struct {
	Protected bool
	Version   int64
	Policy    *policy.Policy
}

type knowledgeRow struct {
	ACLProtected bool `gorm:"column:acl_protected"`
}
type policyRow struct {
	TenantID       int64
	KnowledgeID    string
	Mode           policy.Mode
	Status         policy.Status
	SourceID       string
	SourceRevision string
	Version        int64
	ExpiresAt      *time.Time
}
type grantRow struct {
	TenantID          int64
	KnowledgeID       string
	SubjectType       policy.SubjectType
	SubjectID         string
	IdentityNamespace string
	CreatedBy         string
}

type identityRow struct {
	IdentityNamespace   string
	ExternalSubjectType string
	ExternalSubjectID   string
	ExpiresAt           *time.Time
}

// Identities returns only currently verified mappings for this tenant and
// native user. Authentication and tenant membership must be checked by the
// caller; the mapping table does not establish either of them.
func (s *Store) Identities(ctx context.Context, tenant int64, userID string, now time.Time) ([]policy.Identity, error) {
	if !validDocument(tenant, userID) || now.IsZero() {
		return nil, ErrInvalid
	}
	var rows []identityRow
	err := s.db.WithContext(ctx).Table("acl_external_identities").
		Where("tenant_id = ? AND user_id = ? AND status = ? AND verified_at IS NOT NULL AND verified_at <= ? AND (expires_at IS NULL OR expires_at > ?)", tenant, userID, "active", now, now).
		Find(&rows).Error
	if err != nil {
		return nil, err
	}
	identities := make([]policy.Identity, 0, len(rows))
	for _, row := range rows {
		var subjectType policy.SubjectType
		switch row.ExternalSubjectType {
		case "user":
			subjectType = policy.ExternalUser
		case "group":
			subjectType = policy.ExternalGroup
		case "org":
			subjectType = policy.ExternalOrg
		default:
			return nil, ErrInvalid
		}
		identities = append(identities, policy.Identity{Type: subjectType, ID: row.ExternalSubjectID, Namespace: row.IdentityNamespace, Verified: true, ExpiresAt: row.ExpiresAt})
	}
	return identities, nil
}

func validDocument(tenant int64, document string) bool {
	return tenant > 0 && tenant <= math.MaxInt32 && document != "" && strings.TrimSpace(document) == document && len(document) <= 36
}

// Lookup reads the marker, policy and grants from one repeatable-read snapshot.
// An error is distinct from a successfully missing policy and must fail closed.
func (s *Store) Lookup(ctx context.Context, tenant int64, document string) (State, error) {
	if !validDocument(tenant, document) {
		return State{}, ErrInvalid
	}
	var result State
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var k knowledgeRow
		err := tx.Table("knowledges").Select("acl_protected").Where("tenant_id = ? AND id = ? AND deleted_at IS NULL", tenant, document).Take(&k).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		result.Protected = k.ACLProtected
		var p policyRow
		err = tx.Table("acl_document_policies").Where("tenant_id = ? AND knowledge_id = ?", tenant, document).Take(&p).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		var grants []grantRow
		if err := tx.Table("acl_document_grants").Where("tenant_id = ? AND knowledge_id = ?", tenant, document).Find(&grants).Error; err != nil {
			return err
		}
		converted := make([]policy.Subject, 0, len(grants))
		for _, g := range grants {
			converted = append(converted, policy.Subject{Type: g.SubjectType, ID: g.SubjectID, Namespace: g.IdentityNamespace})
		}
		result.Version = p.Version
		result.Policy = &policy.Policy{Mode: p.Mode, Status: p.Status, SourceID: p.SourceID, SourceRevision: p.SourceRevision, ExpiresAt: p.ExpiresAt, Grants: converted}
		return nil
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return State{}, err
	}
	return result, nil
}

// ReplaceLocal only writes restricted policies. It does not authorize the
// caller; the future management service must do so and audit the change.
// Inherit transitions remain unavailable until that service is integrated.
func (s *Store) ReplaceLocal(ctx context.Context, tenant int64, document string, expectedVersion int64, mode policy.Mode, grants []policy.Subject, actor string) (int64, error) {
	if !validDocument(tenant, document) || expectedVersion < 0 || strings.TrimSpace(actor) == "" {
		return 0, ErrInvalid
	}
	if mode == policy.Inherit {
		return 0, ErrTransitionUnsupported
	}
	if mode != policy.Restricted || !validGrants(grants) {
		return 0, ErrInvalid
	}
	var version int64
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var k knowledgeRow
		err := tx.Table("knowledges").Select("acl_protected").Clauses(clause.Locking{Strength: "UPDATE"}).Where("tenant_id = ? AND id = ? AND deleted_at IS NULL", tenant, document).Take(&k).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		var existing policyRow
		err = tx.Table("acl_document_policies").Clauses(clause.Locking{Strength: "UPDATE"}).Where("tenant_id = ? AND knowledge_id = ?", tenant, document).Take(&existing).Error
		missing := errors.Is(err, gorm.ErrRecordNotFound)
		if err != nil && !missing {
			return err
		}
		if missing && k.ACLProtected {
			return ErrPolicyMissing
		}
		if !missing && existing.Mode == policy.External {
			return ErrExternalManaged
		}
		if (missing && expectedVersion != 0) || (!missing && expectedVersion != existing.Version) {
			return ErrConflict
		}
		if !missing && existing.Version == math.MaxInt64 {
			return ErrConflict
		}
		version = 1
		if missing {
			if err := tx.Table("acl_document_policies").Create(map[string]interface{}{"tenant_id": tenant, "knowledge_id": document, "mode": mode, "status": policy.Active, "version": version}).Error; err != nil {
				return err
			}
		} else {
			version = existing.Version + 1
			if err := tx.Table("acl_document_policies").Where("tenant_id = ? AND knowledge_id = ?", tenant, document).Updates(map[string]interface{}{"mode": mode, "status": policy.Active, "version": version, "source_id": nil, "source_revision": nil, "synced_at": nil, "expires_at": nil, "updated_at": time.Now()}).Error; err != nil {
				return err
			}
			if err := tx.Where("tenant_id = ? AND knowledge_id = ?", tenant, document).Delete(&grantRow{}).Error; err != nil {
				return err
			}
		}
		for _, g := range grants {
			row := map[string]interface{}{"tenant_id": tenant, "knowledge_id": document, "subject_type": g.Type, "subject_id": g.ID, "identity_namespace": g.Namespace, "created_by": actor}
			if err := tx.Table("acl_document_grants").Create(row).Error; err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return version, nil
}

func (grantRow) TableName() string { return "acl_document_grants" }
func validGrants(grants []policy.Subject) bool {
	seen := make(map[policy.Subject]struct{}, len(grants))
	for _, g := range grants {
		if g.ID == "" || strings.TrimSpace(g.ID) != g.ID {
			return false
		}
		switch g.Type {
		case policy.User, policy.APIKey, policy.MCPEndpoint:
			if g.Namespace != "" {
				return false
			}
		case policy.ExternalUser, policy.ExternalGroup, policy.ExternalOrg:
			if g.Namespace == "" || strings.TrimSpace(g.Namespace) != g.Namespace {
				return false
			}
		default:
			return false
		}
		if _, exists := seen[g]; exists {
			return false
		}
		seen[g] = struct{}{}
	}
	return true
}
