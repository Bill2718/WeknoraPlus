// Package retrieval supplies a fail-closed boundary for document retrieval.
package retrieval

import (
	"context"
	"errors"
	"strings"
)

var ErrInvalidResult = errors.New("retriever returned a document outside its ACL scope")
var ErrInvalidScope = errors.New("invalid document ACL scope")

// Scope is an explicit allowlist; nil and empty both allow nothing.
type Scope struct{ KnowledgeIDs []string }

// Retrieve intersects a native document selection with an ACL allowlist before
// invoking query, then rechecks each hit. Query must apply IDs before ranking
// and TopK. Partial results are discarded if any decision or query fails.
// This helper is not an upstream hook; callers must integrate it at every
// retrieval entry point and retain native knowledge-base permission checks.
func Retrieve[T any](ctx context.Context, scope Scope, requested []string, query func(context.Context, []string) ([]T, error), documentID func(T) string, check func(context.Context, string) (bool, error)) ([]T, error) {
	if query == nil || documentID == nil || check == nil {
		return nil, ErrInvalidScope
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	selected := make(map[string]struct{}, len(requested))
	for _, id := range requested {
		if strings.TrimSpace(id) == "" {
			return nil, ErrInvalidScope
		}
		selected[id] = struct{}{}
	}
	allowed := make([]string, 0, len(scope.KnowledgeIDs))
	seen := make(map[string]struct{}, len(scope.KnowledgeIDs))
	for _, id := range scope.KnowledgeIDs {
		if strings.TrimSpace(id) == "" {
			return nil, ErrInvalidScope
		}
		if len(requested) > 0 {
			if _, ok := selected[id]; !ok {
				continue
			}
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		allowed = append(allowed, id)
	}
	if len(allowed) == 0 {
		return nil, nil
	}
	rows, err := query(ctx, append([]string(nil), allowed...))
	if err != nil {
		return nil, err
	}
	results := make([]T, 0, len(rows))
	for _, row := range rows {
		id := documentID(row)
		if _, ok := seen[id]; !ok {
			return nil, ErrInvalidResult
		}
		permitted, err := check(ctx, id)
		if err != nil {
			return nil, err
		}
		if permitted {
			results = append(results, row)
		}
	}
	return results, nil
}
