// Package jmaptest checks that storage follows the rules of package jmap.
package jmaptest

import (
	"context"
	"encoding/json/v2"
	"errors"
	"slices"
	"testing"

	"github.com/dayvian-official/jmap"
)

// Config describes the storage under test.
type Config[T any] struct {
	// Store must implement [jmap.Reader], and [jmap.Writer] or
	// [jmap.Separate].
	Store jmap.Reader[T]

	// Account is an account that nothing else uses during the test. It may
	// contain objects.
	Account jmap.ID

	// New returns an object that the store accepts. The number is different
	// every time.
	New func(n int) T

	// Change alters the object in a way that the store accepts.
	Change func(*T)

	// Refused is an object that the store refuses with an [*jmap.Error].
	// Choose one that the database itself refuses, such as a duplicate,
	// because that shows whether a savepoint is missing. Without it that
	// check is skipped.
	Refused *T

	// Context is passed to the store. The default is t.Context.
	Context context.Context
}

// Storage runs all checks. Each one is a subtest named after the rule.
func Storage[T any](t *testing.T, c Config[T]) {
	if c.Context == nil {
		c.Context = t.Context()
	}
	h := &harness[T]{Config: c}
	switch s := c.Store.(type) {
	case jmap.Writer[T]:
		h.write = s.Write
	case jmap.Separate[T]:
		h.write = func(ctx context.Context, account jmap.ID, fn func(jmap.Tx[T]) error) error {
			return fn(separate[T]{ctx, account, s})
		}
		h.separate = true
	default:
		t.Fatal("the store implements neither jmap.Writer nor jmap.Separate")
	}
	t.Run("get returns only what exists", h.get)
	t.Run("the state changes with every write", h.state)
	t.Run("changes lists each ID once", h.changes)
	t.Run("changes respects max and reaches the end", h.paging)
	t.Run("an unknown state cannot calculate changes", h.unknownState)
	t.Run("a refused object leaves the others", h.refused)
	t.Run("a refused update changes nothing", h.refusedUpdate)
	t.Run("a failed write undoes everything", h.rollback)
}

type separate[T any] struct {
	ctx     context.Context
	account jmap.ID
	s       jmap.Separate[T]
}

func (t separate[T]) State() (jmap.State, error) { return t.s.State(t.ctx, t.account) }
func (t separate[T]) Create(v *T) error          { return t.s.Create(t.ctx, t.account, v) }
func (t separate[T]) Destroy(id jmap.ID) error   { return t.s.Destroy(t.ctx, t.account, id) }
func (t separate[T]) Update(id jmap.ID, change func(*T) error) error {
	return t.s.Update(t.ctx, t.account, id, change)
}

type harness[T any] struct {
	Config[T]
	write    func(context.Context, jmap.ID, func(jmap.Tx[T]) error) error
	separate bool
	n        int
}

func (h *harness[T]) next() T { h.n++; return h.New(h.n) }

func idOf[T any](t *testing.T, v T) jmap.ID {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var o struct {
		ID jmap.ID `json:"id"`
	}
	if err := json.Unmarshal(b, &o); err != nil {
		t.Fatal(err)
	}
	if !o.ID.Valid() {
		t.Fatalf("%q is not a valid ID", o.ID)
	}
	return o.ID
}

func (h *harness[T]) do(t *testing.T, fn func(jmap.Tx[T]) error) {
	t.Helper()
	if err := h.write(h.Context, h.Account, fn); err != nil {
		t.Fatalf("Write failed: %v", err)
	}
}

func (h *harness[T]) create(t *testing.T) (id jmap.ID) {
	t.Helper()
	v := h.next()
	h.do(t, func(tx jmap.Tx[T]) error { return tx.Create(&v) })
	return idOf(t, v)
}

func (h *harness[T]) update(t *testing.T, id jmap.ID) {
	t.Helper()
	h.do(t, func(tx jmap.Tx[T]) error {
		return tx.Update(id, func(v *T) error { h.Change(v); return nil })
	})
}

func (h *harness[T]) destroy(t *testing.T, id jmap.ID) {
	t.Helper()
	h.do(t, func(tx jmap.Tx[T]) error { return tx.Destroy(id) })
}

// load returns the IDs that exist and the state.
func (h *harness[T]) load(t *testing.T, ids []jmap.ID) ([]jmap.ID, jmap.State) {
	t.Helper()
	list, state, err := h.Store.Get(h.Context, h.Account, ids, nil)
	if err != nil {
		t.Fatalf("Get failed: %v", err)
	}
	var found []jmap.ID
	for _, v := range list {
		found = append(found, idOf(t, v))
	}
	return found, state
}

func (h *harness[T]) now(t *testing.T) jmap.State {
	t.Helper()
	_, s := h.load(t, []jmap.ID{})
	return s
}

func (h *harness[T]) get(t *testing.T) {
	a, b := h.create(t), h.create(t)
	h.destroy(t, b)
	if got, _ := h.load(t, []jmap.ID{a, b}); !slices.Equal(got, []jmap.ID{a}) {
		t.Errorf("Get(%q, %q) returned %q, but only the first exists", a, b, got)
	}
	if got, _ := h.load(t, []jmap.ID{}); len(got) != 0 {
		t.Errorf("Get with an empty list returned %q. Only a nil list means everything", got)
	}
	list, _, err := h.Store.Get(h.Context, h.Account, nil, nil)
	if errors.Is(err, jmap.ErrRequestTooLarge) {
		return // allowed for large types
	}
	if err != nil {
		t.Fatalf("Get of everything failed: %v", err)
	}
	if !slices.ContainsFunc(list, func(v T) bool { return idOf(t, v) == a }) {
		t.Errorf("Get of everything does not contain %q", a)
	}
}

func (h *harness[T]) state(t *testing.T) {
	last := h.now(t)
	if again := h.now(t); again != last {
		t.Errorf("the state went from %q to %q without a write", last, again)
	}
	moved := func(what string) {
		t.Helper()
		s := h.now(t)
		if s == last {
			t.Errorf("the state is still %q after %s", s, what)
		}
		last = s
	}
	id := h.create(t)
	moved("a create")
	h.update(t, id)
	moved("an update")
	h.destroy(t, id)
	moved("a destroy")

	var inside jmap.State
	h.do(t, func(tx jmap.Tx[T]) (err error) {
		v := h.next()
		if err = tx.Create(&v); err == nil {
			inside, err = tx.State()
		}
		return err
	})
	if s := h.now(t); s != inside {
		t.Errorf("State returned %q inside the write, but Get returns %q after it", inside, s)
	}
}

// follow reads all changes in steps and checks the rules on the way.
func (h *harness[T]) follow(t *testing.T, since jmap.State, max int) (created, updated, destroyed map[jmap.ID]bool) {
	t.Helper()
	created, updated, destroyed = map[jmap.ID]bool{}, map[jmap.ID]bool{}, map[jmap.ID]bool{}
	for range 1000 {
		c, err := h.Store.Changes(h.Context, h.Account, since, max)
		if err != nil {
			t.Fatalf("Changes since %q with max %d failed: %v", since, max, err)
		}
		all := slices.Concat(c.Created, c.Updated, c.Destroyed)
		if len(all) > max {
			t.Fatalf("Changes returned %d IDs with max %d", len(all), max)
		}
		slices.Sort(all)
		if len(slices.Compact(slices.Clone(all))) != len(all) {
			t.Fatalf("Changes lists an ID more than once: %+v", c)
		}
		for _, id := range c.Created {
			if updated[id] || destroyed[id] {
				t.Errorf("%q is created after an earlier step updated or destroyed it", id)
			}
			created[id] = true
		}
		for _, id := range c.Updated {
			if destroyed[id] {
				t.Errorf("%q is updated after an earlier step destroyed it", id)
			}
			updated[id] = true
		}
		for _, id := range c.Destroyed {
			destroyed[id] = true
		}
		if !c.More {
			if now := h.now(t); c.New != now {
				t.Errorf("the last step ends at %q, but the state is %q", c.New, now)
			}
			return
		}
		if c.New == since {
			t.Fatalf("Changes says there is more, but stays at %q", since)
		}
		since = c.New
	}
	t.Fatal("Changes does not reach the end in 1000 steps")
	return
}

func (h *harness[T]) changes(t *testing.T) {
	old, gone := h.create(t), h.create(t)
	since := h.now(t)
	fresh, brief := h.create(t), h.create(t)
	h.update(t, fresh)
	h.update(t, old)
	h.update(t, old)
	h.update(t, gone)
	h.destroy(t, gone)
	h.destroy(t, brief)
	c, u, d := h.follow(t, since, 100)
	for _, x := range []struct {
		id      jmap.ID
		what    string
		c, u, d bool
	}{
		{fresh, "created and then updated", true, false, false},
		{old, "updated twice", false, true, false},
		{gone, "updated and then destroyed", false, false, true},
		{brief, "created and then destroyed", false, false, false},
	} {
		if c[x.id] != x.c || u[x.id] != x.u || d[x.id] != x.d {
			t.Errorf("an object that was %s is in created: %t, updated: %t, destroyed: %t. Expected %t, %t, %t",
				x.what, c[x.id], u[x.id], d[x.id], x.c, x.u, x.d)
		}
	}
	if c, u, d := h.follow(t, h.now(t), 100); len(c)+len(u)+len(d) != 0 {
		t.Error("Changes since the current state is not empty")
	}
}

func (h *harness[T]) paging(t *testing.T) {
	since := h.now(t)
	made := []jmap.ID{h.create(t), h.create(t), h.create(t), h.create(t), h.create(t)}
	h.update(t, made[0])
	h.destroy(t, made[1])
	for _, max := range []int{1, 2, 3} {
		c, _, d := h.follow(t, since, max)
		for i, id := range made {
			if exists := c[id] && !d[id]; exists != (i != 1) {
				t.Errorf("max %d: after all steps a client has %q: %t", max, id, exists)
			}
		}
	}

	// One write with several objects may be one step of the log.
	since = h.now(t)
	h.do(t, func(tx jmap.Tx[T]) error {
		for range 3 {
			v := h.next()
			if err := tx.Create(&v); err != nil {
				return err
			}
		}
		return nil
	})
	if _, err := h.Store.Changes(h.Context, h.Account, since, 1); errors.Is(err, jmap.ErrCannotCalculateChanges) {
		return
	}
	if c, _, _ := h.follow(t, since, 1); len(c) != 3 {
		t.Errorf("a write created 3 objects, but the steps with max 1 show %d", len(c))
	}
}

func (h *harness[T]) unknownState(t *testing.T) {
	for _, s := range []jmap.State{"", "no such state", "-1", "99999999999999999999"} {
		if _, err := h.Store.Changes(h.Context, h.Account, s, 10); !errors.Is(err, jmap.ErrCannotCalculateChanges) {
			t.Errorf("Changes since %q returned %v, not jmap.ErrCannotCalculateChanges", s, err)
		}
	}
}

func isRefusal(err error) bool {
	_, ok := errors.AsType[*jmap.Error](err)
	return ok
}

func (h *harness[T]) refused(t *testing.T) {
	missing := h.create(t)
	h.destroy(t, missing)
	var before, after jmap.ID
	h.do(t, func(tx jmap.Tx[T]) error {
		a, b := h.next(), h.next()
		if err := tx.Create(&a); err != nil {
			return err
		}
		if err := tx.Destroy(missing); !errors.Is(err, jmap.ErrNotFound) {
			t.Errorf("Destroy of a missing object returned %v, not jmap.ErrNotFound", err)
		}
		if err := tx.Update(missing, func(*T) error { return nil }); !errors.Is(err, jmap.ErrNotFound) {
			t.Errorf("Update of a missing object returned %v, not jmap.ErrNotFound", err)
		}
		if h.Refused != nil {
			v := *h.Refused
			if err := tx.Create(&v); !isRefusal(err) {
				t.Errorf("Create of the refused object returned %v, not a *jmap.Error", err)
			}
		}
		if err := tx.Create(&b); err != nil {
			t.Errorf("Create after a refused object failed. Is a savepoint missing? %v", err)
			return err
		}
		before, after = idOf(t, a), idOf(t, b)
		return nil
	})
	if got, _ := h.load(t, []jmap.ID{before, after}); len(got) != 2 {
		t.Errorf("%d of the 2 accepted objects were kept", len(got))
	}
}

func (h *harness[T]) refusedUpdate(t *testing.T) {
	id := h.create(t)
	read := func() string {
		list, state, err := h.Store.Get(h.Context, h.Account, []jmap.ID{id}, nil)
		if err != nil {
			t.Fatal(err)
		}
		b, err := json.Marshal(list, json.Deterministic(true))
		if err != nil {
			t.Fatal(err)
		}
		return string(state) + " " + string(b)
	}
	before := read()
	refusal := jmap.Invalid("refused by jmaptest")
	h.do(t, func(tx jmap.Tx[T]) error {
		err := tx.Update(id, func(v *T) error { h.Change(v); return refusal })
		if !errors.Is(err, refusal) {
			t.Errorf("Update returned %v, not the error of change", err)
		}
		return nil
	})
	if after := read(); after != before {
		t.Errorf("the object went from %s to %s", before, after)
	}
}

func (h *harness[T]) rollback(t *testing.T) {
	if h.separate {
		t.Skip("a Separate store has no common transaction")
	}
	old, state := h.create(t), h.now(t)
	stop := errors.New("stopped by jmaptest")
	var made jmap.ID
	err := h.write(h.Context, h.Account, func(tx jmap.Tx[T]) error {
		v := h.next()
		if err := tx.Create(&v); err != nil {
			return err
		}
		made = idOf(t, v)
		if err := tx.Destroy(old); err != nil {
			return err
		}
		return stop
	})
	if !errors.Is(err, stop) {
		t.Errorf("Write returned %v, not the error of its function", err)
	}
	got, now := h.load(t, []jmap.ID{old, made})
	if !slices.Equal(got, []jmap.ID{old}) || now != state {
		t.Errorf("after the failed write %q exist at state %q. Expected only %q at %q", got, now, old, state)
	}
}
