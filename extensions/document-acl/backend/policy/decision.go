// Package policy contains document ACL decisions independent of transport.
package policy

import (
	"strings"
	"time"
)

type Mode string
type Status string
type SubjectType string

const (
	Inherit       Mode        = "inherit"
	Restricted    Mode        = "restricted"
	External      Mode        = "external"
	Active        Status      = "active"
	Pending       Status      = "pending"
	User          SubjectType = "user"
	ExternalUser  SubjectType = "external_user"
	ExternalGroup SubjectType = "external_group"
	ExternalOrg   SubjectType = "external_org"
	APIKey        SubjectType = "api_key"
	MCPEndpoint   SubjectType = "mcp_endpoint"
)

type Subject struct {
	Type      SubjectType
	ID        string
	Namespace string
}

// Identity must come from a trusted, tenant-scoped identity resolver. Revoked
// mappings must be omitted. An expiry is optional for a verified mapping.
type Identity struct {
	Type      SubjectType
	ID        string
	Namespace string
	Verified  bool
	ExpiresAt *time.Time
}

// Principal must be constructed from the authenticated native context, never
// from request parameters. A proxy key uses the represented external user as
// Kind; the caller must separately enforce native key scope.
type Principal struct {
	// TenantID identifies the caller's identity domain. It can differ from
	// the document owner's tenant for a natively shared knowledge base.
	TenantID   int64
	Kind       SubjectType
	ID         string
	Namespace  string
	Identities []Identity
}

type Policy struct {
	Mode           Mode
	Status         Status
	SourceID       string
	SourceRevision string
	ExpiresAt      *time.Time
	Grants         []Subject
}

// Allowed intersects a previously checked native permission with document
// ACL. Repository errors must be handled as denial by the caller; nil policy
// means a successful lookup that found no policy, not a failed lookup.
func Allowed(nativeAllowed bool, tenantID int64, protected bool, p *Policy, principal Principal, now time.Time) bool {
	if !nativeAllowed || tenantID <= 0 || principal.TenantID <= 0 || !validPrincipal(principal) || now.IsZero() {
		return false
	}
	if p == nil {
		return !protected
	}
	if p.Status != Active {
		return false
	}
	switch p.Mode {
	case Inherit:
		return !protected
	case Restricted:
		if !protected {
			return false
		}
	case External:
		if !protected || strings.TrimSpace(p.SourceID) == "" || strings.TrimSpace(p.SourceRevision) == "" || p.ExpiresAt == nil || !now.Before(*p.ExpiresAt) {
			return false
		}
	default:
		return false
	}
	for _, grant := range p.Grants {
		if matches(grant, principal, now) {
			return true
		}
	}
	return false
}

func validPrincipal(p Principal) bool {
	if strings.TrimSpace(p.ID) == "" {
		return false
	}
	switch p.Kind {
	case User, APIKey, MCPEndpoint:
		return p.Namespace == ""
	case ExternalUser:
		return strings.TrimSpace(p.Namespace) != ""
	default:
		return false
	}
}

func matches(g Subject, p Principal, now time.Time) bool {
	if strings.TrimSpace(g.ID) == "" {
		return false
	}
	if g.Type == p.Kind && g.ID == p.ID && g.Namespace == p.Namespace {
		return true
	}
	if p.Kind != User && p.Kind != ExternalUser {
		return false
	}
	switch g.Type {
	case ExternalUser, ExternalGroup, ExternalOrg:
		if strings.TrimSpace(g.Namespace) == "" {
			return false
		}
		for _, identity := range p.Identities {
			if identity.Verified && (identity.ExpiresAt == nil || now.Before(*identity.ExpiresAt)) && identity.Type == g.Type && identity.ID == g.ID && identity.Namespace == g.Namespace {
				return true
			}
		}
	}
	return false
}
