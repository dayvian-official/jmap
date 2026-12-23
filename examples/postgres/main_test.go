package main

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dayvian-official/jmap"
	"github.com/dayvian-official/jmap/jmaptest"
)

// open gives each test an empty schema of its own.
func open(t *testing.T) *store {
	t.Helper()
	address := os.Getenv("JMAP_TEST_DATABASE_URL")
	if address == "" {
		t.Skip("JMAP_TEST_DATABASE_URL is not set")
	}
	config, err := pgxpool.ParseConfig(address)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("jmap_test_%x", rand.Uint64())
	config.ConnConfig.RuntimeParams["search_path"] = name
	config.MaxConns = 8
	db, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := db.Exec(context.Background(), "DROP SCHEMA "+name+" CASCADE"); err != nil {
			t.Error(err)
		}
		db.Close()
	})
	if _, err := db.Exec(t.Context(), "CREATE SCHEMA "+name+"; "+schema); err != nil {
		t.Fatal(err)
	}
	return &store{db}
}

func TestStore(t *testing.T) {
	s := open(t)
	// The database itself refuses this one, because the title exists.
	taken := Todo{Title: "taken"}
	if err := s.Write(t.Context(), "demo", func(tx jmap.Tx[Todo]) error { return tx.Create(&taken) }); err != nil {
		t.Fatal(err)
	}
	jmaptest.Storage(t, jmaptest.Config[Todo]{
		Store:   s,
		Account: "demo",
		New:     func(n int) Todo { return Todo{Title: fmt.Sprint("item ", n)} },
		Change:  func(v *Todo) { v.Done = !v.Done },
		Refused: &Todo{Title: "Taken"},
	})
}

func TestQueries(t *testing.T) {
	s := open(t)
	err := s.Write(t.Context(), "demo", func(tx jmap.Tx[Todo]) error {
		for n := range 7 {
			if err := tx.Create(&Todo{Title: fmt.Sprint(n%3, " item ", n), Done: n%2 == 0}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	done := true
	jmaptest.Queries(t, jmaptest.QueryConfig[Filter]{
		Store:   s,
		Account: "demo",
		Sorts:   []string{"title"},
		Filters: []Filter{{Done: &done}, {Text: "1 ITEM"}},
	})
}

// A client that follows the changes ends up with what the server has, also
// while others are writing. This fails if a state can become visible before an
// earlier one, or if Get mixes two moments.
func TestFollowWhileOthersWrite(t *testing.T) {
	s := open(t)
	const writers, rounds = 4, 40
	var wg sync.WaitGroup
	for w := range writers {
		wg.Go(func() {
			var mine []jmap.ID
			for n := range rounds {
				err := s.Write(t.Context(), "demo", func(tx jmap.Tx[Todo]) error {
					v := Todo{Title: fmt.Sprint(w, "-", n)}
					if err := tx.Create(&v); err != nil {
						return err
					}
					mine = append(mine, v.ID)
					if n%3 == 1 {
						if err := tx.Update(mine[n-1], func(v *Todo) error { v.Done = true; return nil }); err != nil {
							return err
						}
					}
					if n%3 == 2 {
						return tx.Destroy(mine[n-2])
					}
					return nil
				})
				if err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	stopped := make(chan struct{})
	go func() { wg.Wait(); close(stopped) }()

	have := map[jmap.ID]Todo{}
	at := jmap.State("0")
	sync := func() {
		for {
			ch, err := s.Changes(t.Context(), "demo", at, 5)
			if err != nil {
				t.Fatal(err)
			}
			for _, id := range ch.Destroyed {
				delete(have, id)
			}
			if ids := append(ch.Created, ch.Updated...); len(ids) > 0 {
				list, _, err := s.Get(t.Context(), "demo", ids, nil)
				if err != nil {
					t.Fatal(err)
				}
				for _, v := range list {
					have[v.ID] = v
				}
			}
			at = ch.New
			if !ch.More {
				return
			}
		}
	}
	for running := true; running; {
		select {
		case <-stopped:
			running = false
		default:
		}
		sync()
		// The list and the state of one Get belong together.
		list, now, err := s.Get(t.Context(), "demo", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		var made, gone int
		err = s.db.QueryRow(t.Context(), "SELECT count(*) FILTER (WHERE kind = 'created'), count(*) FILTER (WHERE kind = 'destroyed') FROM change WHERE account = 'demo' AND state <= $1::text::bigint", now).Scan(&made, &gone)
		if err != nil {
			t.Fatal(err)
		}
		if len(list) != made-gone {
			t.Fatalf("Get returned %d items at state %s, which has %d", len(list), now, made-gone)
		}
	}
	list, now, err := s.Get(t.Context(), "demo", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := map[jmap.ID]Todo{}
	for _, v := range list {
		want[v.ID] = v
	}
	if at != now || !reflect.DeepEqual(have, want) {
		t.Errorf("the client has %d items at %s, the server %d at %s", len(have), at, len(want), now)
	}
}

func TestAccountsAreSeparate(t *testing.T) {
	s := open(t)
	v := Todo{Title: "private"}
	if err := s.Write(t.Context(), "a", func(tx jmap.Tx[Todo]) error { return tx.Create(&v) }); err != nil {
		t.Fatal(err)
	}
	if list, _, err := s.Get(t.Context(), "b", []jmap.ID{v.ID}, nil); err != nil || len(list) != 0 {
		t.Errorf("another account reads %v, %v", list, err)
	}
	err := s.Write(t.Context(), "b", func(tx jmap.Tx[Todo]) error {
		if err := tx.Destroy(v.ID); !errors.Is(err, jmap.ErrNotFound) {
			t.Errorf("another account destroys: %v", err)
		}
		if err := tx.Update(v.ID, func(*Todo) error { return nil }); !errors.Is(err, jmap.ErrNotFound) {
			t.Errorf("another account updates: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := s.db.Query(t.Context(), "SELECT title FROM todo")
	if err != nil {
		t.Fatal(err)
	}
	if titles, err := pgx.CollectRows(rows, pgx.RowTo[string]); err != nil || len(titles) != 1 {
		t.Errorf("left: %v, %v", titles, err)
	}
}

// Everything at once: a refused item in the middle, and text that PostgreSQL or
// SQL could trip over.
func TestServer(t *testing.T) {
	r := httptest.NewRequest("POST", "/jmap/api", strings.NewReader(`{
		"using": ["https://example.com/jmap/todo"],
		"methodCalls": [
			["Todo/set", {"accountId": "demo", "create": {
				"a": {"title": "Buy milk"},
				"b": {"title": "BUY MILK"},
				"c": {"title": "x\u0000y"},
				"d": {"title": "'; DROP TABLE todo; --"}}}, "0"],
			["Todo/query", {"accountId": "demo", "filter": {"text": "'; drop"}}, "1"],
			["Todo/query", {"accountId": "demo", "filter": {"text": "\u0000"}}, "2"],
			["Todo/query", {"accountId": "demo", "filter": {"text": "%"}}, "3"]
		]}`))
	r.Header.Set("Content-Type", "application/json")
	r.SetBasicAuth("demo", "demo")
	w := httptest.NewRecorder()
	newServer("localhost:8080", open(t)).ServeHTTP(w, r)
	got := w.Body.String()
	for _, want := range []string{
		`"created":{"a":{`, `"d":{`,
		`"notCreated":{"b":{"type":"invalidProperties","description":"this title is already on the list","properties":["title"]},"c":{"type":"invalidProperties"`,
		`"ids":["t1"]`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in %s", want, got)
		}
	}
	if n := strings.Count(got, `"ids":[]`); w.Code != 200 || n != 2 {
		t.Errorf("%d with %d empty results: %s", w.Code, n, got)
	}
}
