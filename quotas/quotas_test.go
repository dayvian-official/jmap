package quotas_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/dayvian-official/jmap"
	"github.com/dayvian-official/jmap/quotas"
)

type item struct {
	ID jmap.ID `json:"id"`
}

type store[T any] struct {
	list    []T
	id      func(T) jmap.ID
	changes jmap.Changes
}

func (s store[T]) Get(_ context.Context, _ jmap.ID, ids []jmap.ID, _ []string) (out []T, _ jmap.State, _ error) {
	for _, v := range s.list {
		if ids == nil || slices.Contains(ids, s.id(v)) {
			out = append(out, v)
		}
	}
	return out, "2", nil
}
func (s store[T]) Changes(context.Context, jmap.ID, jmap.State, int) (jmap.Changes, error) {
	return s.changes, nil
}

func TestQuotas(t *testing.T) {
	srv := &jmap.Server{URL: "http://example.com", Authenticate: func(*http.Request) (jmap.User, error) {
		return jmap.User{Name: "ann", Accounts: []jmap.Account{{ID: "a"}}}, nil
	}}
	items := store[item]{id: func(v item) jmap.ID { return v.ID }}
	jmap.Register(srv, "https://example.com/item", "Item", jmap.Reader[item](items))
	jmap.Register(srv, "https://example.com/other", "Other", jmap.Reader[item](items))
	quotas.Register(srv, store[quotas.Quota]{id: func(q quotas.Quota) jmap.ID { return q.ID }, list: []quotas.Quota{
		{ID: "q1", ResourceType: quotas.Octets, Used: 5, HardLimit: 10, Scope: quotas.Account, Name: "Änn", Types: []string{"Item", "Other", "Unknown"}},
		{ID: "q2", ResourceType: quotas.Count, Used: 3, HardLimit: 10, Scope: quotas.Domain, Name: "Zoe", Types: []string{"Item"}},
		{ID: "q3", ResourceType: quotas.Count, Used: 9, HardLimit: 10, Scope: quotas.Account, Name: "Hidden", Types: []string{"Other"}},
	}, changes: jmap.Changes{New: "2", Updated: []jmap.ID{"q1", "q3"}, Only: []string{"used"}}})
	call := func(method, args string, want ...string) {
		t.Helper()
		r := httptest.NewRequest("POST", "/jmap/api", strings.NewReader(fmt.Sprintf(`{"using": [%q, "https://example.com/item"], "methodCalls": [["Quota/%s", {"accountId": "a", %s}, "0"]]}`, quotas.Capability, method, args)))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r)
		for _, text := range want {
			if text, not := strings.CutPrefix(text, "!"); strings.Contains(w.Body.String(), text) == not {
				t.Errorf("%s %s: want %s in\n%s", method, args, text, w.Body)
			}
		}
	}
	call("get", `"ids": null`, `{"description":null,"hardLimit":10,"id":"q1","name":"Änn","resourceType":"octets","scope":"account","softLimit":null,"types":["Item"],"used":5,"warnLimit":null}`, `"id":"q2"`, "!q3")
	call("get", `"ids": ["q3", "q1"], "properties": ["used"]`, `"list":[{"id":"q1","used":5}]`, `"notFound":["q3"]`)
	call("changes", `"sinceState": "1"`, `"updated":["q1"]`, `"updatedProperties":["used"]`)
	for args, want := range map[string]string{
		`"sort": [{"property": "used"}]`:                       `"ids":["q2","q1"]`,
		`"sort": [{"property": "name", "isAscending": false}]`: `"ids":["q2","q1"]`,
		`"filter": {"name": "ANN"}`:                            `"ids":["q1"]`,
		`"filter": {"scope": "domain"}`:                        `"ids":["q2"]`,
		`"filter": {"resourceType": "octets"}`:                 `"ids":["q1"]`,
		`"filter": {"type": "Item", "scope": "account"}`:       `"ids":["q1"]`,
		`"filter": {"type": "Other"}`:                          `"ids":[]`,
		`"sort": [{"property": "scope"}]`:                      "unsupportedSort",
	} {
		call("query", args, want)
	}
	call("set", `"destroy": ["q1"]`, "unknownMethod")
}
