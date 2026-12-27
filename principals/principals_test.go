package principals_test

import (
	"context"
	"encoding/json/jsontext"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dayvian-official/jmap"
	"github.com/dayvian-official/jmap/principals"
)

// table keeps objects in memory. Its state is the number of changes.
type table[T any] struct {
	rows  map[jmap.ID]T
	n     int
	id    func(*T) *jmap.ID
	may   func(user string, v *T) bool // see and change it
	after func(*T)                     // what the server adds to a new object
}

func (s *table[T]) state() jmap.State { return jmap.State(fmt.Sprint(s.n)) }

func (s *table[T]) Get(ctx context.Context, _ jmap.ID, ids []jmap.ID, _ []string) (out []T, _ jmap.State, _ error) {
	if ids == nil {
		ids = slices.Sorted(maps.Keys(s.rows))
	}
	for _, id := range ids {
		if v, ok := s.rows[id]; ok && s.may(jmap.UserFrom(ctx).Name, &v) {
			out = append(out, v)
		}
	}
	return out, s.state(), nil
}

func (s *table[T]) Changes(context.Context, jmap.ID, jmap.State, int) (jmap.Changes, error) {
	return jmap.Changes{}, jmap.ErrCannotCalculateChanges
}

func (s *table[T]) create(v *T) error {
	s.n++
	*s.id(v) = jmap.ID(fmt.Sprint("new", s.n))
	if s.after != nil {
		s.after(v)
	}
	s.rows[*s.id(v)] = *v
	return nil
}

func (s *table[T]) update(ctx context.Context, id jmap.ID, change func(*T) error) error {
	v, ok := s.rows[id]
	if !ok || !s.may(jmap.UserFrom(ctx).Name, &v) {
		return jmap.ErrNotFound
	}
	if err := change(&v); err != nil {
		return err
	}
	s.n++
	s.rows[id] = v
	return nil
}

func (s *table[T]) destroy(ctx context.Context, id jmap.ID) error {
	v, ok := s.rows[id]
	if !ok || !s.may(jmap.UserFrom(ctx).Name, &v) {
		return jmap.ErrNotFound
	}
	s.n++
	delete(s.rows, id)
	return nil
}

// written is storage with one transaction, and separate with one for each object.
type written[T any] struct{ *table[T] }

func (s written[T]) Write(ctx context.Context, _ jmap.ID, fn func(jmap.Tx[T]) error) error {
	return fn(tx[T]{ctx, s.table})
}

type tx[T any] struct {
	ctx context.Context
	*table[T]
}

func (t tx[T]) State() (jmap.State, error)                     { return t.state(), nil }
func (t tx[T]) Create(v *T) error                              { return t.create(v) }
func (t tx[T]) Update(id jmap.ID, change func(*T) error) error { return t.update(t.ctx, id, change) }
func (t tx[T]) Destroy(id jmap.ID) error                       { return t.destroy(t.ctx, id) }

type separate[T any] struct{ *table[T] }

func (s separate[T]) State(context.Context, jmap.ID) (jmap.State, error) { return s.state(), nil }
func (s separate[T]) Create(_ context.Context, _ jmap.ID, v *T) error    { return s.create(v) }
func (s separate[T]) Update(ctx context.Context, _, id jmap.ID, change func(*T) error) error {
	return s.update(ctx, id, change)
}
func (s separate[T]) Destroy(ctx context.Context, _, id jmap.ID) error { return s.destroy(ctx, id) }

type item struct {
	ID jmap.ID `json:"id"`
}

const itemCapability = "https://example.com/item"

func at(day int) jmap.UTCDate {
	return jmap.UTCDate{Time: time.Date(2026, 12, day, 0, 0, 0, 0, time.UTC)}
}

func text(s string) *string { return &s }

// newServer has Ann, who owns the account "ann", and Bob, who may open it but
// does not subscribe to anything in it.
func newServer(apart bool) *jmap.Server {
	directory := jmap.Account{ID: "all", Name: "Everyone", Capabilities: []string{principals.Capability}}
	mine := func(id jmap.ID, unlisted bool) jmap.Account {
		return jmap.Account{ID: id, Name: string(id), Personal: !unlisted, Unlisted: unlisted, Capabilities: []string{itemCapability}, Owner: jmap.Principal{Account: "all", ID: "p-" + id}}
	}
	users := map[string]jmap.User{
		"ann": {Name: "ann", Accounts: []jmap.Account{mine("ann", false), directory}, Principals: map[jmap.ID]jmap.ID{"all": "p-ann"}},
		"bob": {Name: "bob", Accounts: []jmap.Account{mine("bob", false), directory, mine("ann", true)}},
	}
	people := &table[principals.Principal]{
		id:  func(p *principals.Principal) *jmap.ID { return &p.ID },
		may: func(string, *principals.Principal) bool { return true },
		after: func(p *principals.Principal) {
			p.Open = []jmap.Account{mine("ann", true)}
		},
		rows: map[jmap.ID]principals.Principal{
			"p-ann": {ID: "p-ann", Type: "individual", Name: "Änn Jones", Email: text("ann@example.com"), Open: []jmap.Account{mine("ann", true)},
				Capabilities: map[string]any{itemCapability: map[string]bool{"mayShareWith": true}, "urn:ietf:params:jmap:calendars": map[string]any{"calendarAddress": "mailto:ann@example.com", "mayShareWith": true}}},
			"p-bob": {ID: "p-bob", Type: "individual", Name: "Bob", TimeZone: text("Europe/Amsterdam")},
			"room":  {ID: "room", Type: "location", Name: "Annex", Description: text("With a projector")},
		},
	}
	notes := &table[principals.Notification]{
		id:  func(n *principals.Notification) *jmap.ID { return &n.ID },
		may: func(user string, n *principals.Notification) bool { return strings.HasPrefix(string(n.ID), user) },
		rows: map[jmap.ID]principals.Notification{
			"ann1": {ID: "ann1", Created: at(3), ObjectType: "Item", ObjectAccountID: "bob", ObjectID: "i", Name: "List", NewRights: principals.Rights{"mayRead": true}, ChangedBy: principals.Entity{Name: "Bob"}},
			"ann2": {ID: "ann2", Created: at(1), ObjectType: "Other", ObjectAccountID: "x", ObjectID: "i"},
			"bob1": {ID: "bob1", Created: at(2)},
		},
	}
	srv := &jmap.Server{URL: "http://localhost", Authenticate: func(r *http.Request) (jmap.User, error) { return users[r.Header.Get("User")], nil }}
	jmap.Register(srv, itemCapability, "Item", &table[item]{may: func(string, *item) bool { return true }})
	c := principals.Config{Principals: written[principals.Principal]{people}, Notifications: written[principals.Notification]{notes}}
	if apart {
		c = principals.Config{Principals: separate[principals.Principal]{people}, Notifications: separate[principals.Notification]{notes}}
	}
	principals.Register(srv, c)
	return srv
}

func send(t *testing.T, srv *jmap.Server, method, path, user, body string, want ...string) {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("User", user)
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, r)
	v := jsontext.Value(w.Body.Bytes())
	if err := v.Canonicalize(); err != nil || w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	for _, text := range want {
		if no, not := strings.CutPrefix(text, "!"); not == strings.Contains(string(v), no) {
			t.Errorf("want %s in\n%s", text, v)
		}
	}
}

func call(t *testing.T, srv *jmap.Server, user, name, args string, want ...string) {
	t.Helper()
	if args != "" {
		args = ", " + args
	}
	send(t, srv, "POST", "/jmap/api", user, `{"using": ["urn:ietf:params:jmap:core", "`+principals.Capability+`", "`+itemCapability+`"], "methodCalls": [["`+name+`", {"accountId": "all"`+args+`}, "0"]]}`, want...)
}

func TestSession(t *testing.T) {
	srv := newServer(false)
	send(t, srv, "GET", "/.well-known/jmap", "ann", "",
		`"urn:ietf:params:jmap:principals":{"currentUserPrincipalId":"p-ann"}`,
		`"ann":{"accountCapabilities":{"https://example.com/item":{},"urn:ietf:params:jmap:principals:owner":{"accountIdForPrincipal":"all","principalId":"p-ann"}}`,
		`"primaryAccounts":{"https://example.com/item":"ann","urn:ietf:params:jmap:principals":"all"}`,
		`"capabilities":{"https://example.com/item":{},"urn:ietf:params:jmap:core":{`,
		`"urn:ietf:params:jmap:principals":{}},"downloadUrl"`)
	send(t, srv, "GET", "/.well-known/jmap", "bob", "", `"currentUserPrincipalId":null`, `!"ann"`)

	// The account that is not in the session still works.
	send(t, srv, "POST", "/jmap/api", "bob", `{"using": ["`+itemCapability+`"], "methodCalls": [["Item/get", {"accountId": "ann"}, "0"]]}`, `["Item/get",{"accountId":"ann"`)
}

func TestPrincipals(t *testing.T) {
	for _, apart := range []bool{false, true} {
		srv := newServer(apart)
		call(t, srv, "bob", "Principal/get", `"ids": null`,
			`"accounts":{"ann":{"accountCapabilities":{"https://example.com/item":{},"urn:ietf:params:jmap:principals:owner":{"accountIdForPrincipal":"all","principalId":"p-ann"}},"isPersonal":false,"isReadOnly":false,"name":"ann"}}`,
			`"capabilities":{"https://example.com/item":{"mayShareWith":true},"urn:ietf:params:jmap:calendars":{`,
			`{"accounts":null,"capabilities":{},"description":null,"email":null,"id":"p-bob","name":"Bob","timeZone":"Europe/Amsterdam","type":"individual"}`, `!"Open"`)
		call(t, srv, "ann", "Principal/set", `"create": {
				"a": {"type": "group", "name": "Team", "email": "team@example.com", "timeZone": null},
				"b": {"type": "robot", "name": ""},
				"c": {"type": "other", "name": "x", "email": "Name <x@example.com>", "timeZone": "Mars / Base"},
				"d": {"type": "other", "name": "x", "accounts": null}},
			"update": {"p-bob": {"timeZone": "Etc/GMT+2"}, "room": {"name": "a\nb"}}`,
			`"a":{"accounts":{"ann":{`, `"updated":{"p-bob":null}`,
			`"b":{"properties":["type","name"],"type":"invalidProperties"}`,
			`"c":{"properties":["email","timeZone"],"type":"invalidProperties"}`,
			`"room":{"properties":["name"],"type":"invalidProperties"}`)
	}
}

func TestPrincipalQuery(t *testing.T) {
	srv := newServer(false)
	for args, want := range map[string]string{
		`"sort": [{"property": "name"}]`:                          `"ids":["p-ann","room","p-bob"]`,
		`"sort": [{"property": "type", "isAscending": false}]`:    `"ids":["room","p-ann","p-bob"]`,
		`"filter": {"name": "ann"}`:                               `"ids":["p-ann","room"]`,
		`"filter": {"email": "EXAMPLE"}`:                          `"ids":["p-ann"]`,
		`"filter": {"text": "projector"}`:                         `"ids":["room"]`,
		`"filter": {"text": "jones ann"}`:                         `"ids":[]`,
		`"filter": {"type": "location"}`:                          `"ids":["room"]`,
		`"filter": {"timeZone": "Europe/Amsterdam"}`:              `"ids":["p-bob"]`,
		`"filter": {"accountIds": ["ann", "nobody"]}`:             `"ids":["p-ann"]`,
		`"filter": {"calendarAddress": "mailto:ANN@example.com"}`: `"ids":["p-ann"]`,
		`"filter": {"calendarAddress": "ann@example.com"}`:        `"ids":[]`,
		`"filter": {"calendarAddress": ""}`:                       `"ids":[]`,
		`"filter": {"accountIds": []}`:                            `"ids":[]`,
		`"filter": {"name": "ann", "type": "individual"}`:         `"ids":["p-ann"]`,
		`"sort": [{"property": "description"}]`:                   `unsupportedSort`,
	} {
		call(t, srv, "ann", "Principal/query", args, want)
	}
}

func TestNotifications(t *testing.T) {
	for _, apart := range []bool{false, true} {
		srv := newServer(apart)
		call(t, srv, "ann", "ShareNotification/get", `"ids": null`,
			`{"changedBy":{"email":null,"name":"Bob","principalId":null},"created":"2026-12-03T00:00:00Z","id":"ann1","name":"List","newRights":{"mayRead":true},"objectAccountId":"bob","objectId":"i","objectType":"Item","oldRights":null}`, `!bob1`)
		for args, want := range map[string]string{
			`"sort": [{"property": "created"}]`:                       `"ids":["ann2","ann1"]`,
			`"sort": [{"property": "created", "isAscending": false}]`: `"ids":["ann1","ann2"]`,
			`"filter": {"after": "2026-12-03T00:00:00Z"}`:             `"ids":["ann1"]`,
			`"filter": {"before": "2026-12-03T00:00:00Z"}`:            `"ids":["ann2"]`,
			`"filter": {"objectType": "Item"}`:                        `"ids":["ann1"]`,
			`"filter": {"objectAccountId": "x", "after": null}`:       `"ids":["ann2"]`,
			`"sort": [{"property": "name"}]`:                          `unsupportedSort`,
		} {
			call(t, srv, "ann", "ShareNotification/query", args, want)
		}
		call(t, srv, "ann", "ShareNotification/set", `"create": {"a": {"name": "x"}, "b": {}}, "update": {"ann1": {"name": "x"}}, "destroy": ["ann2", "bob1"]`,
			`"notCreated":{"a":{"type":"forbidden"},"b":{"type":"forbidden"}}`, `"notUpdated":{"ann1":{"type":"forbidden"}}`,
			`"destroyed":["ann2"]`, `"notDestroyed":{"bob1":{"type":"notFound"}}`)
	}
}

type rights struct {
	Read  bool `json:"mayRead"`
	Write bool `json:"mayWrite"`
}

func TestCheckShares(t *testing.T) {
	read, both := rights{Read: true}, rights{true, true}
	type shares = jmap.Shares[rights]
	ctx := jmap.WithUser(t.Context(), jmap.User{Accounts: []jmap.Account{{ID: "a", Owner: jmap.Principal{Account: "all", ID: "owner"}}}})
	for name, x := range map[string]struct {
		may           bool
		mine          rights
		before, after shares
		want          string
	}{
		"nothing changes":             {false, read, shares{"x": both}, shares{"x": both}, ""},
		"nil and empty are the same":  {false, read, nil, shares{}, ""},
		"may not share":               {false, both, nil, shares{"x": read}, "forbidden"},
		"may not stop sharing":        {false, both, shares{"x": read}, nil, "forbidden"},
		"may share":                   {true, both, nil, shares{"x": both}, ""},
		"may stop sharing":            {true, read, shares{"x": both}, nil, ""},
		"gives more than they have":   {true, read, nil, shares{"x": both}, "forbidden"},
		"keeps what was there":        {true, read, shares{"x": rights{Write: true}}, shares{"x": both}, ""},
		"with the owner":              {true, both, nil, shares{"owner": read}, "invalidProperties"},
		"the owner was there already": {true, both, shares{"owner": read}, shares{"owner": read, "x": read}, ""},
	} {
		err := principals.CheckShares(ctx, "a", x.may, x.mine, x.before, x.after)
		if err == nil && x.want == "" {
			continue
		}
		if e, ok := err.(*jmap.Error); !ok || e.Type != x.want {
			t.Errorf("%s: %v, want %q", name, err, x.want)
		}
	}
}

func TestCompare(t *testing.T) {
	read, both := rights{Read: true}, rights{true, true}
	var got []string
	for _, c := range principals.Compare(jmap.Shares[rights]{"a": read, "b": read, "c": read}, jmap.Shares[rights]{"b": read, "c": both, "d": both}) {
		got = append(got, fmt.Sprintf("%s %v %v", c.Principal, principals.RightsOf(c.Old), principals.RightsOf(c.New)))
	}
	want := []string{
		"a map[mayRead:true mayWrite:false] map[]",
		"c map[mayRead:true mayWrite:false] map[mayRead:true mayWrite:true]",
		"d map[] map[mayRead:true mayWrite:true]",
	}
	if !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
	if principals.Compare[rights](nil, nil) != nil {
		t.Error("nothing changed")
	}
}
