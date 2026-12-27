// Package storage has what the packages for object types share about storage.
package storage

import (
	"context"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"github.com/dayvian-official/jmap"
)

// CanWrite reports whether clients can change the objects.
func CanWrite[T any](store jmap.Reader[T]) bool {
	_, writer := store.(jmap.Writer[T])
	_, separate := store.(jmap.Separate[T])
	return writer || separate
}

// Fold takes away capitals and accents.
func Fold(s string) string {
	return strings.ToLower(strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Mn, r) {
			return -1
		}
		return r
	}, norm.NFD.String(s)))
}

// Search looks at every object, and then returns the ones that match in order.
type Search[T any] interface {
	Add(*T)
	IDs() []jmap.ID
}

// Querier returns the store itself if it can search, and otherwise a
// [jmap.Querier] that loads all objects for each search.
func Querier[T, F any](store jmap.Reader[T], search func(*jmap.Filter[F], []jmap.Sort) (Search[T], error)) jmap.Querier[F] {
	if q, ok := store.(jmap.Querier[F]); ok {
		return q
	}
	return searcher[T, F]{store, search}
}

type searcher[T, F any] struct {
	store  jmap.Reader[T]
	search func(*jmap.Filter[F], []jmap.Sort) (Search[T], error)
}

func (s searcher[T, F]) list(ctx context.Context, account jmap.ID, filter *jmap.Filter[F], sort []jmap.Sort) ([]jmap.ID, jmap.State, error) {
	search, err := s.search(filter, sort)
	if err != nil {
		return nil, "", err
	}
	all, state, err := s.store.Get(ctx, account, nil, nil)
	if err != nil {
		return nil, "", err
	}
	for i := range all {
		search.Add(&all[i])
	}
	return search.IDs(), state, nil
}

func (s searcher[T, F]) Query(ctx context.Context, account jmap.ID, q jmap.Query[F]) (jmap.Result, error) {
	ids, state, err := s.list(ctx, account, q.Filter, q.Sort)
	if err != nil {
		return jmap.Result{}, err
	}
	r, err := q.Page(ids, state)
	r.Changes = true
	return r, err
}

func (s searcher[T, F]) QueryChanges(ctx context.Context, account jmap.ID, q jmap.Since[F]) (jmap.Delta, error) {
	ids, state, err := s.list(ctx, account, q.Filter, q.Sort)
	if err != nil {
		return jmap.Delta{}, err
	}
	ch, err := s.store.Changes(ctx, account, q.State, max(q.Max, 1))
	if err != nil {
		return jmap.Delta{}, err
	}
	if ch.New != state && !ch.More {
		return jmap.Delta{}, jmap.ErrCannotCalculateChanges // something changed in between
	}
	return q.Delta(ids, ch)
}
