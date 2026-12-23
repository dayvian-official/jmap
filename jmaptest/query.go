package jmaptest

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/dayvian-official/jmap"
)

// QueryConfig describes a store that can search.
type QueryConfig[F any] struct {
	Store jmap.Querier[F]

	// Account needs at least 3 objects, and nothing may change during the
	// test.
	Account jmap.ID

	// Sorts are the properties that the store can sort on.
	Sorts []string

	// Filters are conditions that the store supports. At least one should
	// match some objects and not others.
	Filters []F

	// Context is passed to the store. The default is t.Context.
	Context context.Context
}

const all = 1 << 20

// Queries checks that every part of a list agrees with the complete list, and
// that filters combine as they should.
func Queries[F any](t *testing.T, c QueryConfig[F]) {
	if c.Context == nil {
		c.Context = t.Context()
	}
	run := func(t *testing.T, q jmap.Query[F]) jmap.Result {
		t.Helper()
		q.Total = true
		r, err := c.Store.Query(c.Context, c.Account, q)
		if err != nil {
			t.Fatalf("Query failed: %v", err)
		}
		return r
	}
	everything := run(t, jmap.Query[F]{Limit: all}).IDs
	if len(everything) < 3 {
		t.Fatalf("the account has %d objects, but the test needs at least 3", len(everything))
	}
	sorts := [][]jmap.Sort{nil}
	for _, p := range c.Sorts {
		sorts = append(sorts, []jmap.Sort{{Property: p}}, []jmap.Sort{{Property: p, Descending: true}})
	}

	t.Run("a part of the list agrees with the whole", func(t *testing.T) {
		for _, sort := range sorts {
			list := run(t, jmap.Query[F]{Sort: sort, Limit: all}).IDs
			n := len(list)
			check := func(q jmap.Query[F], from int) {
				t.Helper()
				q.Sort = sort
				r := run(t, q)
				want := list[min(from, n):min(from+q.Limit, n)]
				if !slices.Equal(r.IDs, want) || r.Position != from || r.Total != n {
					t.Errorf("sort %v, position %d, anchor %q%+d, limit %d gives %q at %d of %d. Expected %q at %d of %d",
						sort, q.Position, q.Anchor, q.Offset, q.Limit, r.IDs, r.Position, r.Total, want, from, n)
				}
			}
			check(jmap.Query[F]{Limit: 0}, 0)
			check(jmap.Query[F]{Limit: 2}, 0)
			check(jmap.Query[F]{Position: 1, Limit: 1}, 1)
			check(jmap.Query[F]{Position: n + 5, Limit: 2}, n+5)
			check(jmap.Query[F]{Position: -2, Limit: all}, n-2)
			check(jmap.Query[F]{Position: -n - 5, Limit: 2}, 0)
			check(jmap.Query[F]{Anchor: list[1], Limit: 2}, 1)
			check(jmap.Query[F]{Anchor: list[1], Offset: 1, Limit: 2}, 2)
			check(jmap.Query[F]{Anchor: list[1], Offset: -1, Limit: 2}, 0)
			check(jmap.Query[F]{Anchor: list[1], Offset: -5, Limit: 2}, 0)
		}
	})
	t.Run("every sort contains everything", func(t *testing.T) {
		want := slices.Sorted(slices.Values(everything))
		for _, sort := range sorts {
			if got := slices.Sorted(slices.Values(run(t, jmap.Query[F]{Sort: sort, Limit: all}).IDs)); !slices.Equal(got, want) {
				t.Errorf("sort %v gives %q, expected %q", sort, got, want)
			}
		}
	})
	t.Run("filters combine", func(t *testing.T) {
		match := func(f *jmap.Filter[F]) map[jmap.ID]bool {
			out := map[jmap.ID]bool{}
			for _, id := range run(t, jmap.Query[F]{Filter: f, Limit: all}).IDs {
				out[id] = true
			}
			return out
		}
		for i := range c.Filters {
			a, b := jmap.Filter[F]{Condition: c.Filters[i]}, jmap.Filter[F]{Condition: c.Filters[(i+1)%len(c.Filters)]}
			inA, inB := match(&a), match(&b)
			for _, x := range []struct {
				operator string
				want     func(a, b bool) bool
			}{
				{"AND", func(a, b bool) bool { return a && b }},
				{"OR", func(a, b bool) bool { return a || b }},
				{"NOT", func(a, b bool) bool { return !a && !b }},
			} {
				got := match(&jmap.Filter[F]{Operator: x.operator, Conditions: []jmap.Filter[F]{a, b}})
				for _, id := range everything {
					if got[id] != x.want(inA[id], inB[id]) {
						t.Errorf("%s of filters %d and %d is wrong for %q", x.operator, i, (i+1)%len(c.Filters), id)
					}
				}
			}
		}
	})
	t.Run("what is impossible is refused", func(t *testing.T) {
		if _, err := c.Store.Query(c.Context, c.Account, jmap.Query[F]{Sort: []jmap.Sort{{Property: "no such property"}}, Limit: 1}); !errors.Is(err, jmap.ErrUnsupportedSort) {
			t.Errorf("an unknown sort returned %v, not jmap.ErrUnsupportedSort", err)
		}
		if _, err := c.Store.Query(c.Context, c.Account, jmap.Query[F]{Anchor: "no-such-id", Limit: 1}); !errors.Is(err, jmap.ErrAnchorNotFound) {
			t.Errorf("an unknown anchor returned %v, not jmap.ErrAnchorNotFound", err)
		}
	})
}
