package jmap_test

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/dayvian-official/jmap"
)

const using = "https://example.com/node"

// Node has every kind of property that matters to the library.
type Node struct {
	ID     jmap.ID          `json:"id" jmap:"server"`
	Name   string           `json:"name"`
	Parent *jmap.ID         `json:"parent"`
	In     map[jmap.ID]bool `json:"in"`
	Meta   map[string]any   `json:"meta"`
	Kind   string           `json:"kind" jmap:"immutable"`
	Color  string           `json:"color"`
	Size   int              `json:"size" jmap:"server"`
}

func (n *Node) SetDefaults() { n.Color = "blue" }

type nodes struct {
	mu     sync.Mutex
	m      map[jmap.ID]Node
	n      int
	twice  bool // run every transaction two times
	failed bool // fail with an internal error
	asked  []string
	user   string
}

func (s *nodes) Get(ctx context.Context, _ jmap.ID, ids []jmap.ID, props []string) (out []Node, _ jmap.State, _ error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failed {
		return nil, "", errors.New("secret database address")
	}
	s.asked, s.user = props, jmap.UserFrom(ctx).Name
	if ids == nil {
		ids = slices.Sorted(maps.Keys(s.m))
	}
	for _, id := range ids {
		if v, ok := s.m[id]; ok {
			out = append(out, v)
		}
	}
	return out, s.state(), nil
}

func (s *nodes) state() jmap.State { return jmap.State(fmt.Sprint("s", s.n)) }

func (s *nodes) Changes(_ context.Context, _ jmap.ID, since jmap.State, max int) (jmap.Changes, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if since == "bad" { // breaks the rules
		return jmap.Changes{Created: []jmap.ID{"a"}, Updated: []jmap.ID{"a"}, New: "x"}, nil
	}
	if since != "s0" {
		return jmap.Changes{}, jmap.ErrCannotCalculateChanges
	}
	ids := slices.Sorted(maps.Keys(s.m))
	return jmap.Changes{Created: ids[:min(max, len(ids))], New: s.state()}, nil
}

func (s *nodes) Write(_ context.Context, _ jmap.ID, fn func(jmap.Tx[Node]) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	old, n := maps.Clone(s.m), s.n
	if s.twice {
		if err := fn(nodeTx{s}); err != nil {
			return err
		}
		s.m, s.n = maps.Clone(old), n
	}
	if err := fn(nodeTx{s}); err != nil {
		s.m, s.n = old, n
		return fmt.Errorf("write: %w", err)
	}
	return nil
}

type nodeTx struct{ s *nodes }

func (t nodeTx) State() (jmap.State, error) { return t.s.state(), nil }
func (t nodeTx) Create(v *Node) error {
	if v.Name == "forbidden" {
		return jmap.ErrForbidden
	}
	if v.Name == "crash" {
		return errors.New("secret database address")
	}
	if v.Name == "panic" {
		panic("secret")
	}
	t.s.n++
	v.ID, v.Size = jmap.ID(fmt.Sprint("n", t.s.n)), len(v.Name)
	if t.s.m == nil {
		t.s.m = map[jmap.ID]Node{}
	}
	t.s.m[v.ID] = *v
	return nil
}
func (t nodeTx) Update(id jmap.ID, change func(*Node) error) error {
	v, ok := t.s.m[id]
	if !ok {
		return jmap.ErrNotFound
	}
	if err := change(&v); err != nil {
		return err
	}
	t.s.n++
	v.Size = len(v.Name)
	t.s.m[id] = v
	return nil
}
func (t nodeTx) Destroy(id jmap.ID) error {
	if _, ok := t.s.m[id]; !ok {
		return jmap.ErrNotFound
	}
	t.s.n++
	delete(t.s.m, id)
	return nil
}

func newServer(s jmap.Reader[Node], log *[]string) *jmap.Server {
	srv := &jmap.Server{
		URL: "https://jmap.test",
		Authenticate: func(r *http.Request) (jmap.User, error) {
			if r.Header.Get("Authorization") == "" {
				return jmap.User{}, jmap.ErrUnauthenticated
			}
			return jmap.User{Name: "kim", Accounts: []jmap.Account{
				{ID: "a", Name: "Kim", Personal: true},
				{ID: "ro", Name: "Archive", ReadOnly: true},
				{ID: "none", Name: "Other", Capabilities: []string{}},
			}}, nil
		},
		Limits: jmap.Limits{SizeRequest: 100_000, CallsInRequest: 6, ObjectsInGet: 5, ObjectsInSet: 5},
		OnError: func(_ *http.Request, method string, err error) {
			if log != nil {
				*log = append(*log, method+": "+err.Error())
			}
		},
	}
	jmap.Register(srv, using, "Node", s)
	return srv
}

func post(h http.Handler, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/jmap/api", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "yes")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// calls sends method calls and returns the responses as canonical JSON.
func calls(t *testing.T, h http.Handler, methods string) string {
	t.Helper()
	w := post(h, `{"using":["urn:ietf:params:jmap:core","`+using+`"],"methodCalls":[`+methods+`]}`)
	if w.Code != 200 {
		t.Fatalf("got %d %s", w.Code, w.Body)
	}
	var out struct {
		MethodResponses any `json:"methodResponses"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(out.MethodResponses, json.Deterministic(true))
	return string(b)
}

func expect(t *testing.T, got string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("missing %s\nin %s", w, got)
		}
	}
}

func seed() *nodes {
	p := jmap.ID("n1")
	return &nodes{n: 2, m: map[jmap.ID]Node{
		"n1": {ID: "n1", Name: "root", Kind: "dir", Color: "red", Size: 4},
		"n2": {ID: "n2", Name: "leaf", Kind: "file", Color: "red", Size: 4, Parent: &p, In: map[jmap.ID]bool{"n1": true}, Meta: map[string]any{"a/b": map[string]any{"c": 1.0}, "list": []any{1.0}}},
	}}
}

func TestSession(t *testing.T) {
	srv := newServer(seed(), nil)
	r := httptest.NewRequest("GET", "/.well-known/jmap", nil)
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, r)
	if w.Code != 401 || w.Header().Get("WWW-Authenticate") == "" {
		t.Fatalf("without credentials: %d %v", w.Code, w.Header())
	}
	r.Header.Set("Authorization", "yes")
	w = httptest.NewRecorder()
	srv.ServeHTTP(w, r)
	expect(t, w.Body.String(), `"maxObjectsInGet":5`, `"apiUrl":"https://jmap.test/jmap/api"`,
		`"primaryAccounts":{"https://example.com/node":"a"}`, `"none":{"name":"Other","isPersonal":false,"isReadOnly":false,"accountCapabilities":{}}`, `"username":"kim"`)
	var session struct {
		State string `json:"state"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &session); err != nil {
		t.Fatal(err)
	}
	expect(t, w.Header().Get("Cache-Control"), "no-store")
	expect(t, post(srv, `{"using":[],"methodCalls":[]}`).Body.String(), `"sessionState":"`+session.State+`"`)
}

func TestRequestErrors(t *testing.T) {
	srv := newServer(seed(), nil)
	for _, x := range []struct{ body, want string }{
		{`{`, "notJSON"},
		{`{"using":[],"using":[],"methodCalls":[]}`, "notJSON"},
		{"{\"using\":[\"\xff\"],\"methodCalls\":[]}", "notJSON"},
		{`[]`, "notRequest"},
		{`{"using":[]}`, "notRequest"},
		{`{"using":[],"methodCalls":[["Core/echo",{}]]}`, "notRequest"},
		{`{"using":[],"methodCalls":[["Core/echo",[],"a"]]}`, "notRequest"},
		{`{"using":["urn:nope"],"methodCalls":[]}`, "unknownCapability"},
		{`{"using":[],"methodCalls":[` + strings.Repeat(`["x",{},"a"],`, 6) + `["x",{},"a"]]}`, `"limit":"maxCallsInRequest"`},
		{`{"using":[],"methodCalls":[],"x":"` + strings.Repeat("x", 100_000) + `"}`, `"limit":"maxSizeRequest"`},
	} {
		w := post(srv, x.body)
		if w.Code != 400 || !strings.Contains(w.Body.String(), x.want) || w.Header().Get("Content-Type") != "application/problem+json" {
			t.Errorf("%.80s gives %d %s, expected %s", x.body, w.Code, w.Body, x.want)
		}
	}
	if w := post(srv, `{"using":[],"methodCalls":[],"future":1}`); w.Code != 200 {
		t.Errorf("an unknown property must be ignored, got %s", w.Body)
	}
}

func TestMethodErrors(t *testing.T) {
	var log []string
	s := seed()
	srv := newServer(s, &log)
	for _, x := range []struct{ call, want string }{
		{`["Node/nope",{},"0"]`, "unknownMethod"},
		{`["Node/get",{},"0"]`, "invalidArguments"},
		{`["Node/get",{"accountId":"x"},"0"]`, "accountNotFound"},
		{`["Node/get",{"accountId":"none"},"0"]`, "accountNotSupportedByMethod"},
		{`["Node/set",{"accountId":"ro"},"0"]`, "accountReadOnly"},
		{`["Node/get",{"accountId":"a","ids":"n1"},"0"]`, "invalidArguments"},
		{`["Node/get",{"accountId":"a","extra":1},"0"]`, "invalidArguments"},
		{`["Node/get",{"accountId":"a","properties":["nope"]},"0"]`, "invalidArguments"},
		{`["Node/get",{"accountId":"a","ids":["1","2","3","4","5","6"]},"0"]`, "requestTooLarge"},
		{`["Node/set",{"accountId":"a","destroy":["1","2","3","4","5","6"]},"0"]`, "requestTooLarge"},
		{`["Node/set",{"accountId":"a","ifInState":"old"},"0"]`, "stateMismatch"},
		{`["Node/set",{"accountId":"a","create":{"a b":{}}},"0"]`, "invalidArguments"},
		{`["Node/changes",{"accountId":"a"},"0"]`, "invalidArguments"},
		{`["Node/changes",{"accountId":"a","sinceState":"s0","maxChanges":0},"0"]`, "invalidArguments"},
		{`["Node/changes",{"accountId":"a","sinceState":"old"},"0"]`, "cannotCalculateChanges"},
		{`["Node/changes",{"accountId":"a","sinceState":"bad"},"0"]`, "serverFail"},
		{`["Node/set",{"accountId":"a","create":{"k":{"name":"crash"}}},"0"]`, "serverFail"},
		{`["Node/set",{"accountId":"a","create":{"j":{"name":"fine"},"k":{"name":"panic"}}},"0"]`, "serverFail"},
	} {
		got := calls(t, srv, x.call+`,["Core/echo",{"still":"works"},"1"]`)
		expect(t, got, `"type":"`+x.want+`"`, `["Core/echo",{"still":"works"},"1"]`)
		if strings.Contains(got, "secret") {
			t.Errorf("an internal error reached the client: %s", got)
		}
	}
	if len(log) != 3 {
		t.Errorf("reported %q, expected 3 internal errors", log)
	}
	// A type needs its capability.
	expect(t, post(srv, `{"using":[],"methodCalls":[["Node/get",{"accountId":"a"},"0"]]}`).Body.String(), "unknownMethod")
}

func TestGet(t *testing.T) {
	s := seed()
	got := calls(t, newServer(s, nil), `["Node/get",{"accountId":"a","ids":["n2","n2","zz","b ad"],"properties":["name"]},"0"]`)
	expect(t, got, `"list":[{"id":"n2","name":"leaf"}]`, `"notFound":["b ad","zz"]`, `"state":"s2"`)
	if !slices.Equal(s.asked, []string{"id", "name"}) || s.user != "kim" {
		t.Errorf("the store was asked for %q by %q", s.asked, s.user)
	}
}

func TestReferences(t *testing.T) {
	srv := newServer(seed(), nil)
	ref := func(path string) string {
		return `["Core/echo",{"list":[{"ids":["n1","n2"]},{"ids":["zz"]}],"a/b":["n2"]},"0"],
			["Node/get",{"accountId":"a","properties":["name"],"#ids":{"resultOf":"0","name":"Core/echo","path":"` + path + `"}},"1"]`
	}
	expect(t, calls(t, srv, ref("/list/*/ids")), `"list":[{"id":"n1","name":"root"},{"id":"n2","name":"leaf"}]`, `"notFound":["zz"]`)
	expect(t, calls(t, srv, ref("/a~1b")), `"list":[{"id":"n2","name":"leaf"}]`)
	expect(t, calls(t, srv, ref("/list/0/ids")), `"notFound":[]`)
	for _, bad := range []string{"list", "/nope", "/list/00", "/list/-", "/list/9", "/a~2b", "/list/*/ids/*/x"} {
		expect(t, calls(t, srv, ref(bad)), "invalidResultReference")
	}
	expect(t, calls(t, srv, `["Node/get",{"accountId":"a","ids":null,"#ids":{}},"0"]`), "invalidArguments")

	// References that multiply stop at the budget.
	big := `["Core/echo",{"l":[` + strings.Repeat("1,", 20_000) + `1]},"0"]`
	for i := range 5 {
		big += fmt.Sprintf(`,["Core/echo",{"#l":{"resultOf":"%d","name":"Core/echo","path":"/l/*"}},"%d"]`, i, i+1)
	}
	expect(t, calls(t, srv, big), "requestTooLarge")
}

func TestCreate(t *testing.T) {
	for _, twice := range []bool{false, true} {
		s := seed()
		s.twice = twice
		got := calls(t, newServer(s, nil), `["Node/set",{"accountId":"a","ifInState":"s2","create":{
				"a":{"name":"child","parent":"#z","in":{"#z":true}},
				"z":{"name":"parent"},
				"f":{"name":"forbidden"},
				"p":{"name":1,"size":3,"nope":true,"parent":"#missing"}}},"0"],
			["Node/get",{"accountId":"a","ids":["#a"]},"1"]`)
		expect(t, got,
			// "z" goes first, although "a" comes earlier.
			`"z":{"color":"blue","id":"n3","in":{},"kind":"","meta":{},"parent":null,"size":6}`,
			`"a":{"color":"blue","id":"n4","in":{"n3":true},"kind":"","meta":{},"parent":"n3","size":5}`,
			`"f":{"type":"forbidden"}`,
			`"p":{"properties":["name","nope","parent","size"],"type":"invalidProperties"}`,
			`"oldState":"s2"`, `"newState":"s4"`, `"updated":null`, `"destroyed":null`,
			`"list":[{"color":"blue","id":"n4"`)
	}
	// A circle cannot be created.
	expect(t, calls(t, newServer(seed(), nil), `["Node/set",{"accountId":"a","create":{"x":{"parent":"#y"},"y":{"parent":"#x"}}},"0"]`),
		`"notCreated":{"x":`, `"y":{"properties":["parent"]`, `"created":null`)
}

func TestCreatedIDs(t *testing.T) {
	w := post(newServer(seed(), nil), `{"using":["`+using+`"],"createdIds":{"old":"n1"},"methodCalls":[
		["Node/set",{"accountId":"a","create":{"new":{"parent":"#old"}}},"0"]]}`)
	expect(t, w.Body.String(), `"createdIds":{"new":"n3","old":"n1"}`, `"parent":"n1"`)
}

func TestUpdate(t *testing.T) {
	for _, x := range []struct{ patch, want string }{
		{`{}`, `"updated":{"n2":null}`},
		{`{"name":"four"}`, `"updated":{"n2":null}`},
		{`{"name":"longer"}`, `"updated":{"n2":{"size":6}}`},
		{`{"color":null}`, `"updated":{"n2":{"color":"blue"}}`},
		{`{"parent":null,"in/n1":null,"in/n9":true,"meta/a~1b/c":2}`, `"updated":{"n2":null}`},
		{`{"id":"n2","size":4,"kind":"file"}`, `"updated":{"n2":null}`},
		{`{"id":"n9","size":5,"kind":"dir","nope":1,"color":null}`, `"properties":["id","kind","nope","size"]`},
		{`{"name":null}`, `"updated":{"n2":{"name":"","size":0}}`},
		{`{"meta":{},"meta/x":1}`, "invalidPatch"},
		{`{"meta/a~1b":{},"meta/a~1b/c":1}`, "invalidPatch"},
		{`{"meta/list/0":1}`, "invalidPatch"},
		{`{"meta/none/x":1}`, "invalidPatch"},
		{`{"meta/a~":1}`, "invalidPatch"},
		{`{"in/#gone":true}`, `"properties":["in"]`},
	} {
		s := seed()
		got := calls(t, newServer(s, nil), `["Node/set",{"accountId":"a","update":{"n2":`+x.patch+`}},"0"]`)
		expect(t, got, x.want)
		if failed := strings.Contains(got, `"notUpdated":{`); failed && s.n != 2 {
			t.Errorf("%s was refused but stored", x.patch)
		}
	}
	// A whole object is a valid patch.
	s := seed()
	b, _ := json.Marshal(s.m["n2"])
	expect(t, calls(t, newServer(s, nil), `["Node/set",{"accountId":"a","update":{"n2":`+string(b)+`}},"0"]`), `"updated":{"n2":null}`)
	expect(t, calls(t, newServer(seed(), nil), `["Node/set",{"accountId":"a","update":{"zz":{},"n1":{}},"destroy":["n1","n1","yy"]},"0"]`),
		`"n1":{"type":"willDestroy"}`, `"zz":{"type":"notFound"}`, `"destroyed":["n1"]`, `"yy":{"type":"notFound"}`)
}

// outbox needs a transaction for each object.
type outbox struct {
	nodes
	stop bool
}

func (o *outbox) Write() {} // hides the Writer of nodes
func (o *outbox) State(context.Context, jmap.ID) (jmap.State, error) {
	if o.stop && len(o.m) > 0 {
		return "", errors.New("gone")
	}
	return o.state(), nil
}
func (o *outbox) Create(_ context.Context, _ jmap.ID, v *Node) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	return nodeTx{&o.nodes}.Create(v)
}
func (o *outbox) Update(context.Context, jmap.ID, jmap.ID, func(*Node) error) error {
	return jmap.ErrForbidden
}
func (o *outbox) Destroy(context.Context, jmap.ID, jmap.ID) error { return jmap.ErrForbidden }

func TestSeparate(t *testing.T) {
	call := `["Node/set",{"accountId":"a","create":{"a":{"name":"x"},"b":{"name":"crash"},"c":{"name":"forbidden"}}},"0"]`
	expect(t, calls(t, newServer(&outbox{}, nil), call),
		`"created":{"a":`, `"b":{"type":"serverFail"}`, `"c":{"type":"forbidden"}`)
	expect(t, calls(t, newServer(&outbox{stop: true}, nil), call), `"type":"serverPartialFail"`)
}

func TestConcurrentRequests(t *testing.T) {
	srv := newServer(seed(), nil)
	srv.Limits.ConcurrentRequests = 1
	pr, started := newSlowBody()
	done := make(chan int)
	go func() {
		r := httptest.NewRequest("POST", "/jmap/api", pr)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "yes")
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r)
		done <- w.Code
	}()
	<-started
	expect(t, post(srv, `{}`).Body.String(), `"limit":"maxConcurrentRequests"`)
	close(pr.release)
	if code := <-done; code != 200 {
		t.Errorf("the slow request got %d", code)
	}
	if w := post(srv, `{"using":[],"methodCalls":[]}`); w.Code != 200 {
		t.Errorf("the place was not given back: %s", w.Body)
	}
}

type slowBody struct {
	*strings.Reader
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func newSlowBody() (*slowBody, chan struct{}) {
	b := &slowBody{Reader: strings.NewReader(`{"using":[],"methodCalls":[]}`), started: make(chan struct{}), release: make(chan struct{})}
	return b, b.started
}

func (b *slowBody) Read(p []byte) (int, error) {
	b.once.Do(func() { close(b.started); <-b.release })
	return b.Reader.Read(p)
}

func TestRegisterRefusesMistakes(t *testing.T) {
	type noID struct{ Name string }
	for name, f := range map[string]func(){
		"twice":   func() { s := newServer(seed(), nil); jmap.Register(s, using, "Node", seed()) },
		"late":    func() { s := newServer(seed(), nil); post(s, `{}`); jmap.Register(s, using, "Late", seed()) },
		"without": func() { jmap.Register[noID](&jmap.Server{}, using, "X", nil) },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: Register did not panic", name)
				}
			}()
			f()
		}()
	}
}

// FuzzAPI sends anything. The server must answer with valid JSON, never report
// an internal error, and keep the stored objects valid.
func FuzzAPI(f *testing.F) {
	f.Add(`["Node/set",{"accountId":"a","update":{"n2":{"meta/a~1b/c":2,"in/#x":true}},"create":{"x":{"parent":"#y"}},"destroy":["#x"]},"0"]`)
	f.Add(`["Core/echo",{"a":[{"b":[1]}]},"0"],["Node/get",{"accountId":"a","#ids":{"resultOf":"0","name":"Core/echo","path":"/a/*/b"}},"1"]`)
	f.Add(`["Node/changes",{"accountId":"a","sinceState":"s0","maxChanges":1},"0"]`)
	f.Add(`["Node/query",{"accountId":"a","filter":{"operator":"NOT","conditions":[{"name":"x"}]},"sort":[{"property":"id"}],"position":-1,"anchor":"n1","anchorOffset":2,"limit":1},"0"]`)
	f.Fuzz(func(t *testing.T, methods string) {
		if strings.Contains(methods, "crash") || strings.Contains(methods, "panic") || strings.Contains(methods, "bad") || strings.Contains(methods, `\`) {
			t.Skip() // these make the test store fail on purpose
		}
		var log []string
		s := seed()
		srv := newServer(s, &log)
		jmap.RegisterQuery(srv, "Node", s)
		w := post(srv, `{"using":["`+using+`"],"methodCalls":[`+methods+`]}`)
		var v any
		if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil || w.Code != 200 && w.Code != 400 {
			t.Fatalf("got %d %s", w.Code, w.Body)
		}
		if len(log) > 0 {
			t.Fatalf("internal errors: %q", log)
		}
		for id, n := range s.m {
			if n.ID != id || n.Parent != nil && !n.Parent.Valid() {
				t.Fatalf("stored an invalid object: %+v", n)
			}
			for in := range n.In {
				if !in.Valid() {
					t.Fatalf("stored an invalid ID: %+v", n)
				}
			}
		}
	})
}
