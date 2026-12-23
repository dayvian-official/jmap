package main

import (
	"context"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/dayvian-official/jmap"
)

// store keeps the list in memory. It has one account, so it ignores which one
// is asked for. The state is the length of the log.
type store struct {
	mu    sync.Mutex
	items map[jmap.ID]Todo
	log   []change
}

type change struct {
	id   jmap.ID
	kind byte // 'c'reated, 'u'pdated or 'd'estroyed
}

func state(n int) jmap.State { return jmap.State(strconv.Itoa(n)) }

func (s *store) Get(_ context.Context, _ jmap.ID, ids []jmap.ID, _ []string) ([]Todo, jmap.State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ids == nil {
		ids = slices.Sorted(maps.Keys(s.items))
	}
	var found []Todo
	for _, id := range ids {
		if t, ok := s.items[id]; ok {
			found = append(found, t)
		}
	}
	return found, state(len(s.log)), nil
}

func (s *store) Changes(_ context.Context, _ jmap.ID, since jmap.State, max int) (jmap.Changes, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	from, err := strconv.Atoi(string(since))
	if err != nil || from < 0 || from > len(s.log) {
		return jmap.Changes{}, jmap.ErrCannotCalculateChanges
	}
	// One entry is about one object, so max entries never give too many IDs.
	to := min(len(s.log), from+max)
	first, last := map[jmap.ID]byte{}, map[jmap.ID]byte{}
	for _, c := range s.log[from:to] {
		if first[c.id] == 0 {
			first[c.id] = c.kind
		}
		last[c.id] = c.kind
	}
	out := jmap.Changes{New: state(to), More: to < len(s.log)}
	for _, id := range slices.Sorted(maps.Keys(first)) {
		switch {
		case first[id] == 'c' && last[id] == 'd': // came and went
		case first[id] == 'c':
			out.Created = append(out.Created, id)
		case last[id] == 'd':
			out.Destroyed = append(out.Destroyed, id)
		default:
			out.Updated = append(out.Updated, id)
		}
	}
	return out, nil
}

func (s *store) Query(_ context.Context, _ jmap.ID, q jmap.Query[Filter]) (jmap.Result, error) {
	for _, by := range q.Sort {
		if by.Property != "title" {
			return jmap.Result{}, jmap.ErrUnsupportedSort
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var ids []jmap.ID
	for id, t := range s.items {
		if q.Filter.Match(func(f Filter) bool {
			return (f.Done == nil || *f.Done == t.Done) && strings.Contains(strings.ToLower(t.Title), strings.ToLower(f.Text))
		}) {
			ids = append(ids, id)
		}
	}
	slices.SortFunc(ids, func(a, b jmap.ID) int {
		for _, by := range q.Sort {
			c := strings.Compare(strings.ToLower(s.items[a].Title), strings.ToLower(s.items[b].Title))
			if by.Descending {
				c = -c
			}
			if c != 0 {
				return c
			}
		}
		return strings.Compare(string(a), string(b))
	})
	return q.Page(ids, state(len(s.log)))
}

func (s *store) Write(_ context.Context, _ jmap.ID, fn func(jmap.Tx[Todo]) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := &tx{items: maps.Clone(s.items), log: slices.Clone(s.log)}
	if t.items == nil {
		t.items = map[jmap.ID]Todo{}
	}
	if err := fn(t); err != nil {
		return err
	}
	s.items, s.log = t.items, t.log
	return nil
}

// tx works on a copy, which Write keeps or throws away.
type tx struct {
	items map[jmap.ID]Todo
	log   []change
}

func (t *tx) State() (jmap.State, error) { return state(len(t.log)), nil }

func (t *tx) Create(v *Todo) error {
	if v.Title == "" {
		return jmap.Invalid("a title is required", "title")
	}
	v.ID = jmap.ID("t" + strconv.Itoa(len(t.log)))
	t.save(*v, 'c')
	return nil
}

func (t *tx) Update(id jmap.ID, change func(*Todo) error) error {
	v, ok := t.items[id]
	if !ok {
		return jmap.ErrNotFound
	}
	if err := change(&v); err != nil {
		return err
	}
	if v.Title == "" {
		return jmap.Invalid("a title is required", "title")
	}
	t.save(v, 'u')
	return nil
}

func (t *tx) Destroy(id jmap.ID) error {
	if _, ok := t.items[id]; !ok {
		return jmap.ErrNotFound
	}
	delete(t.items, id)
	t.log = append(t.log, change{id, 'd'})
	return nil
}

func (t *tx) save(v Todo, kind byte) {
	t.items[v.ID] = v
	t.log = append(t.log, change{v.ID, kind})
}
