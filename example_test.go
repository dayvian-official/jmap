package jmap_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"

	"github.com/dayvian-official/jmap"
)

// Note is an ordinary struct. The tag jmap:"server" marks what clients cannot
// set.
type Note struct {
	ID   jmap.ID `json:"id" jmap:"server"`
	Text string  `json:"text"`
}

// noteStore keeps notes in memory. Clients can read them and add new ones. To
// stay short it refuses other changes, and does not remember older states.
type noteStore struct {
	mu   sync.Mutex
	list []Note
}

func (s *noteStore) state() jmap.State { return jmap.State(strconv.Itoa(len(s.list))) }

// Get implements jmap.Reader.
func (s *noteStore) Get(_ context.Context, _ jmap.ID, ids []jmap.ID, _ []string) ([]Note, jmap.State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ids == nil { // everything
		return append([]Note(nil), s.list...), s.state(), nil
	}
	var found []Note
	for _, id := range ids {
		for _, n := range s.list {
			if n.ID == id {
				found = append(found, n)
			}
		}
	}
	return found, s.state(), nil
}

// Changes implements jmap.Reader.
func (s *noteStore) Changes(_ context.Context, _ jmap.ID, since jmap.State, _ int) (jmap.Changes, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if since != s.state() {
		return jmap.Changes{}, jmap.ErrCannotCalculateChanges
	}
	return jmap.Changes{New: since}, nil
}

// Write implements jmap.Writer. It keeps the new list only if fn succeeds.
func (s *noteStore) Write(_ context.Context, _ jmap.ID, fn func(jmap.Tx[Note]) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx := &noteTx{noteStore{list: append([]Note(nil), s.list...)}}
	if err := fn(tx); err != nil {
		return err
	}
	s.list = tx.s.list
	return nil
}

type noteTx struct{ s noteStore }

func (t *noteTx) State() (jmap.State, error) { return t.s.state(), nil }

func (t *noteTx) Create(n *Note) error {
	if n.Text == "" {
		return jmap.Invalid("a text is required", "text")
	}
	n.ID = jmap.ID("n" + strconv.Itoa(len(t.s.list)))
	t.s.list = append(t.s.list, *n)
	return nil
}

func (t *noteTx) Update(jmap.ID, func(*Note) error) error { return jmap.ErrForbidden }
func (t *noteTx) Destroy(jmap.ID) error                   { return jmap.ErrForbidden }

// A complete server for notes. The request adds one, is refused another, and
// reads the list.
func Example() {
	srv := &jmap.Server{
		URL: "http://localhost:8080",
		Authenticate: func(r *http.Request) (jmap.User, error) {
			name, password, _ := r.BasicAuth()
			if name != "demo" || password != "demo" {
				return jmap.User{}, jmap.ErrUnauthenticated
			}
			return jmap.User{Name: name, Accounts: []jmap.Account{{ID: "demo", Name: "Demo", Personal: true}}}, nil
		},
	}
	jmap.Register(srv, "https://example.com/jmap/note", "Note", &noteStore{})

	// A real program passes srv to http.Server. This one sends itself a request.
	r := httptest.NewRequest("POST", "/jmap/api", strings.NewReader(`{
		"using": ["https://example.com/jmap/note"],
		"methodCalls": [
			["Note/set", {"accountId": "demo", "create": {"a": {"text": "Hello"}, "b": {"text": ""}}}, "0"],
			["Note/get", {"accountId": "demo", "ids": null}, "1"]
		]}`))
	r.Header.Set("Content-Type", "application/json")
	r.SetBasicAuth("demo", "demo")
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, r)
	for _, part := range []string{
		`"created":{"a":{"id":"n0"}}`,
		`"notCreated":{"b":{"type":"invalidProperties","description":"a text is required","properties":["text"]}}`,
		`"list":[{"id":"n0","text":"Hello"}]`,
	} {
		fmt.Println(w.Code, strings.Contains(w.Body.String(), part))
	}
	// Output:
	// 200 true
	// 200 true
	// 200 true
}
