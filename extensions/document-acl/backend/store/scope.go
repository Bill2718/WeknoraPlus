package store

import (
	"context"
	"database/sql"
	"strings"

	"github.com/Tencent/WeKnora/internal/documentacl/policy"
	"gorm.io/gorm"
)

// DocumentState is an ACL snapshot for one native knowledge record.
type DocumentState struct {
	KnowledgeID string
	State
}

type scopeKnowledgeRow struct {
	ID           string
	ACLProtected bool `gorm:"column:acl_protected"`
}

// ListForKnowledgeBase reads all document ACL states from a single snapshot.
// The caller must independently check native knowledge-base permission.
func (s *Store) ListForKnowledgeBase(ctx context.Context, tenant int64, knowledgeBaseID string) ([]DocumentState, error) {
	if !validDocument(tenant, knowledgeBaseID) || strings.TrimSpace(knowledgeBaseID) == "" {
		return nil, ErrInvalid
	}
	var documents []DocumentState
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var ks []scopeKnowledgeRow
		if err := tx.Table("knowledges").Select("id, acl_protected").Where("tenant_id = ? AND knowledge_base_id = ? AND deleted_at IS NULL", tenant, knowledgeBaseID).Order("id").Find(&ks).Error; err != nil {
			return err
		}
		documents = make([]DocumentState, len(ks))
		byID := make(map[string]int, len(ks))
		for i, k := range ks {
			documents[i] = DocumentState{KnowledgeID: k.ID, State: State{Protected: k.ACLProtected}}
			byID[k.ID] = i
		}
		var policies []policyRow
		if err := tx.Table("acl_document_policies AS p").Select("p.*").Joins("JOIN knowledges AS k ON k.tenant_id = p.tenant_id AND k.id = p.knowledge_id").Where("k.tenant_id = ? AND k.knowledge_base_id = ? AND k.deleted_at IS NULL", tenant, knowledgeBaseID).Find(&policies).Error; err != nil {
			return err
		}
		for _, p := range policies {
			i, ok := byID[p.KnowledgeID]
			if !ok {
				return ErrInvalid
			}
			documents[i].Version = p.Version
			documents[i].Policy = &policy.Policy{Mode: p.Mode, Status: p.Status, SourceID: p.SourceID, SourceRevision: p.SourceRevision, ExpiresAt: p.ExpiresAt}
		}
		var grants []grantRow
		if err := tx.Table("acl_document_grants AS g").Select("g.*").Joins("JOIN knowledges AS k ON k.tenant_id = g.tenant_id AND k.id = g.knowledge_id").Where("k.tenant_id = ? AND k.knowledge_base_id = ? AND k.deleted_at IS NULL", tenant, knowledgeBaseID).Find(&grants).Error; err != nil {
			return err
		}
		for _, grant := range grants {
			i, ok := byID[grant.KnowledgeID]
			if !ok || documents[i].Policy == nil {
				return ErrInvalid
			}
			documents[i].Policy.Grants = append(documents[i].Policy.Grants, policy.Subject{Type: grant.SubjectType, ID: grant.SubjectID, Namespace: grant.IdentityNamespace})
		}
		return nil
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, err
	}
	return documents, nil
}
