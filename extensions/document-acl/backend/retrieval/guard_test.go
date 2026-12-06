package retrieval

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

type result struct {
	id   string
	rank int
}

func TestRetrieveFiltersBeforeTopKAndRechecks(t *testing.T) {
	// The highest-ranked item is not in scope. Post-filtering an unscoped
	// top-1 would return no result instead of the authorized second item.
	dataset := []result{{"denied", 1}, {"allowed", 2}, {"other", 3}}
	query := func(_ context.Context, ids []string) ([]result, error) {
		for _, row := range dataset {
			for _, id := range ids {
				if row.id == id {
					return []result{row}, nil
				}
			}
		}
		return nil, nil
	}
	check := func(_ context.Context, id string) (bool, error) { return id == "allowed", nil }
	got, err := Retrieve(context.Background(), Scope{KnowledgeIDs: []string{"allowed"}}, nil, query, func(r result) string { return r.id }, check)
	if err != nil || !reflect.DeepEqual(got, []result{{"allowed", 2}}) {
		t.Fatalf("got %#v, %v", got, err)
	}
	revoked := func(context.Context, string) (bool, error) { return false, nil }
	got, err = Retrieve(context.Background(), Scope{KnowledgeIDs: []string{"allowed"}}, nil, query, func(r result) string { return r.id }, revoked)
	if err != nil || len(got) != 0 {
		t.Fatalf("revoked result: %#v, %v", got, err)
	}
}

func TestRetrieveEmptyScopeDoesNotCallUnfilteredQuery(t *testing.T) {
	called := false
	query := func(context.Context, []string) ([]result, error) { called = true; return []result{{"secret", 1}}, nil }
	got, err := Retrieve(context.Background(), Scope{}, nil, query, func(r result) string { return r.id }, func(context.Context, string) (bool, error) { return true, nil })
	if err != nil || called || len(got) != 0 {
		t.Fatalf("empty scope called=%v got=%#v err=%v", called, got, err)
	}
}

func TestRetrieveIntersectsRequestedDocumentsAndFailsClosed(t *testing.T) {
	query := func(_ context.Context, ids []string) ([]result, error) {
		if !reflect.DeepEqual(ids, []string{"allowed"}) {
			t.Fatalf("unexpected query IDs: %#v", ids)
		}
		return []result{{"allowed", 1}}, nil
	}
	failed := func(context.Context, string) (bool, error) { return false, errors.New("ACL unavailable") }
	got, err := Retrieve(context.Background(), Scope{KnowledgeIDs: []string{"allowed", "other"}}, []string{"allowed", "secret"}, query, func(r result) string { return r.id }, failed)
	if err == nil || len(got) != 0 {
		t.Fatalf("error leaked results: %#v %v", got, err)
	}
	badQuery := func(context.Context, []string) ([]result, error) { return []result{{"secret", 1}}, nil }
	got, err = Retrieve(context.Background(), Scope{KnowledgeIDs: []string{"allowed"}}, nil, badQuery, func(r result) string { return r.id }, func(context.Context, string) (bool, error) { return true, nil })
	if err == nil || len(got) != 0 {
		t.Fatalf("out of scope result: %#v %v", got, err)
	}
}
