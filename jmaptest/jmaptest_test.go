package jmaptest_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/dayvian-official/jmap"
	"github.com/dayvian-official/jmap/jmaptest"
)

type item struct {
	ID   jmap.ID `json:"id"`
	Name string  `json:"name"`
	N    int     `json:"n"`
}

type entry struct {
	id   jmap.ID
	kind byte
}

// broken is a correct store, unless bug names a mistake.
type broken struct {
	bug string
	m   map[jmap.ID]item
	log []entry
}

func (s *broken) state() jmap.State {
	n := len(s.log)
	if s.bug == "state stays the same" {
		n = 0
	}
	return jmap.State(strconv.Itoa(n))
}

func (s *broken) Get(_ context.Context, _ jmap.ID, ids []jmap.ID, _ []string) (out []item, _ jmap.State, _ error) {
	if ids == nil || s.bug == "empty list means everything" && len(ids) == 0 {
		ids = slices.Sorted(maps.Keys(s.m))
	}
	for _, id := range ids {
		if v, ok := s.m[id]; ok {
			out = append(out, v)
		}
	}
	return out, s.state(), nil
}

func (s *broken) Changes(_ context.Context, _ jmap.ID, since jmap.State, max int) (c jmap.Changes, _ error) {
	from, err := strconv.Atoi(string(since))
	if err != nil || from < 0 || from > len(s.log) {
		if s.bug == "unknown state is empty" {
			return jmap.Changes{New: s.state()}, nil
		}
		return c, jmap.ErrCannotCalculateChanges
	}
	to := min(len(s.log), from+max)
	if s.bug == "max is ignored" {
		to = len(s.log)
	}
	first, last := map[jmap.ID]byte{}, map[jmap.ID]byte{}
	for _, e := range s.log[from:to] {
		if first[e.id] == 0 {
			first[e.id] = e.kind
		}
		last[e.id] = e.kind
	}
	for id := range first {
		if first[id] == 'c' && last[id] != 'd' {
			c.Created = append(c.Created, id)
		}
		if first[id] != 'c' && last[id] == 'd' {
			c.Destroyed = append(c.Destroyed, id)
		}
		if last[id] == 'u' && (first[id] != 'c' || s.bug == "an ID in two lists") {
			c.Updated = append(c.Updated, id)
		}
	}
	c.New, c.More = jmap.State(strconv.Itoa(to)), to < len(s.log)
	if s.bug == "more is not set" {
		c.More = false
	}
	return c, nil
}

func (s *broken) Write(_ context.Context, _ jmap.ID, fn func(jmap.Tx[item]) error) error {
	m, log := maps.Clone(s.m), slices.Clone(s.log)
	if s.m == nil {
		s.m = map[jmap.ID]item{}
	}
	err := fn(&tx{s: s})
	if err != nil && s.bug != "no rollback" {
		s.m, s.log = m, log
	}
	return err
}

type tx struct {
	s       *broken
	aborted bool
}

func (t *tx) State() (jmap.State, error) { return t.s.state(), nil }

func (t *tx) Create(v *item) error {
	if t.aborted {
		return errors.New("current transaction is aborted")
	}
	if v.Name == "" {
		t.aborted = t.s.bug == "missing savepoint"
		return jmap.Invalid("", "name")
	}
	v.ID = jmap.ID(fmt.Sprint("i", len(t.s.log)))
	t.s.m[v.ID] = *v
	t.s.log = append(t.s.log, entry{v.ID, 'c'})
	return nil
}

func (t *tx) Update(id jmap.ID, change func(*item) error) error {
	v, ok := t.s.m[id]
	if !ok {
		return jmap.ErrNotFound
	}
	err := change(&v)
	if err == nil || t.s.bug == "a refused update is stored" {
		t.s.m[id] = v
		t.s.log = append(t.s.log, entry{id, 'u'})
	}
	return err
}

func (t *tx) Destroy(id jmap.ID) error {
	if _, ok := t.s.m[id]; !ok {
		if t.s.bug == "missing objects are ignored" {
			return nil
		}
		return jmap.ErrNotFound
	}
	delete(t.s.m, id)
	t.s.log = append(t.s.log, entry{id, 'd'})
	return nil
}

func check(t *testing.T, bug string) {
	jmaptest.Storage(t, jmaptest.Config[item]{
		Store:   &broken{bug: bug},
		Account: "a",
		New:     func(n int) item { return item{Name: fmt.Sprint(n)} },
		Change:  func(v *item) { v.N++ },
		Refused: &item{},
	})
}

func TestCorrectStore(t *testing.T) { check(t, "") }

func TestBrokenStore(t *testing.T) {
	bug := os.Getenv("JMAPTEST_BUG")
	if bug == "" {
		t.Skip("started by TestMistakesAreFound")
	}
	check(t, bug)
}

// A check has to fail for each mistake, so run them in another process.
func TestMistakesAreFound(t *testing.T) {
	for bug, rule := range map[string]string{
		"state stays the same":        "the_state_changes_with_every_write",
		"empty list means everything": "get_returns_only_what_exists",
		"unknown state is empty":      "an_unknown_state_cannot_calculate_changes",
		"max is ignored":              "changes_respects_max_and_reaches_the_end",
		"more is not set":             "changes_respects_max_and_reaches_the_end",
		"an ID in two lists":          "changes_lists_each_ID_once",
		"no rollback":                 "a_failed_write_undoes_everything",
		"missing savepoint":           "a_refused_object_leaves_the_others",
		"missing objects are ignored": "a_refused_object_leaves_the_others",
		"a refused update is stored":  "a_refused_update_changes_nothing",
	} {
		t.Run(bug, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestBrokenStore$")
			cmd.Env = append(os.Environ(), "JMAPTEST_BUG="+bug)
			out, err := cmd.CombinedOutput()
			if err == nil || !strings.Contains(string(out), "--- FAIL: TestBrokenStore/"+rule) {
				t.Errorf("the rule %s did not fail:\n%s", rule, out)
			}
		})
	}
}
