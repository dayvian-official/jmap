package jmap_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dayvian-official/jmap"
)

// Lamp is an object of which one is the default, and that keeps properties that
// it does not know.
type Lamp struct {
	ID        jmap.ID                   `json:"id"`
	Color     string                    `json:"color"`
	IsDefault bool                      `json:"isDefault" jmap:"server"`
	Other     map[string]jsontext.Value `json:",embed"`
}

// lamps gives each change a transaction of its own.
type lamps struct {
	rows     map[jmap.ID]map[jmap.ID]Lamp // by account
	standard jmap.ID
}

func (s *lamps) Get(_ context.Context, account jmap.ID, ids []jmap.ID, _ []string) (out []Lamp, _ jmap.State, _ error) {
	for _, id := range ids {
		if l, ok := s.rows[account][id]; ok {
			l.IsDefault = id == s.standard
			out = append(out, l)
		}
	}
	return out, "s", nil
}

func (s *lamps) Changes(context.Context, jmap.ID, jmap.State, int) (jmap.Changes, error) {
	return jmap.Changes{}, jmap.ErrCannotCalculateChanges
}
func (s *lamps) State(context.Context, jmap.ID) (jmap.State, error) { return "s", nil }

func (s *lamps) Create(_ context.Context, account jmap.ID, l *Lamp) error {
	l.ID = jmap.ID("l-" + l.Color)
	s.rows[account][l.ID] = *l
	return nil
}

func (s *lamps) Update(_ context.Context, account, id jmap.ID, change func(*Lamp) error) error {
	l, ok := s.rows[account][id]
	if !ok {
		return jmap.ErrNotFound
	}
	if err := change(&l); err != nil {
		return err
	}
	s.rows[account][id] = l
	return nil
}

func (s *lamps) Destroy(_ context.Context, account, id jmap.ID) error {
	delete(s.rows[account], id)
	return nil
}

func (s *lamps) SetDefault(_ context.Context, account, id jmap.ID) (before jmap.ID, err error) {
	if _, ok := s.rows[account][id]; !ok {
		return "", jmap.ErrNotFound
	}
	before, s.standard = s.standard, id
	return before, nil
}

func TestCheckedSeparate(t *testing.T) {
	first := map[string]jsontext.Value{"watt": jsontext.Value("5")}
	s := &lamps{standard: "l-red", rows: map[jmap.ID]map[jmap.ID]Lamp{"a": {"l-red": {ID: "l-red", Color: "red", Other: first}}, "b": {}}}
	srv := &jmap.Server{URL: "http://localhost", Authenticate: func(*http.Request) (jmap.User, error) {
		return jmap.User{Name: "u", Accounts: []jmap.Account{{ID: "a"}, {ID: "b"}, {ID: "r", ReadOnly: true}}}, nil
	}}
	jmap.Register(srv, "x:lamp", "Lamp", jmap.Checked(s, func(_ context.Context, _ jmap.ID, before, after *Lamp) error {
		if _, bad := after.Other["bad"]; bad || before != nil && string(before.Other["watt"]) != "5" {
			return jmap.Invalid("", "bad")
		}
		after.Color = strings.ToLower(after.Color)
		return nil
	}))
	srv.Wrap("Lamp/set", jmap.WithSetDefault)
	jmap.RegisterCopy(srv, "Lamp", func(_ context.Context, c jmap.Copy[Lamp]) error {
		if c.New.Color == "broken" {
			return errors.New("a failure")
		}
		c.New.Color += "-" + string(c.To)
		return nil
	})
	srv.OnError = func(*http.Request, string, error) {}
	for _, x := range []struct{ call, want string }{
		{`["Lamp/set", {"accountId": "a", "create": {"n": {"color": "BLUE", "size": 3}, "m": {"color": "x", "bad": 1}}}, "0"]`, `"created":{"n":{"color":"blue","id":"l-blue","isDefault":false}},"destroyed":null,"newState":"s","notCreated":{"m":{`},
		{`["Lamp/set", {"accountId": "a", "update": {"l-red": {"watt": 7, "gone": null}}, "onSuccessSetIsDefault": "l-blue"}, "0"]`, `"updated":{"l-blue":{"isDefault":true},"l-red":{"isDefault":false}}`},
		{`["Lamp/get", {"accountId": "a", "ids": ["l-red", "l-blue"], "properties": ["size", "watt", "isDefault"]}, "0"]`, `"list":[{"id":"l-red","isDefault":false,"watt":7},{"id":"l-blue","isDefault":true,"size":3}]`},
		{`["Lamp/copy", {"fromAccountId": "a", "accountId": "b", "create": {"k": {"id": "l-blue", "color": "green"}, "o": {"id": "l-blue", "isDefault": true}}}, "0"]`, `"created":{"k":{"color":"green-b","id":"l-green-b","isDefault":false}},"fromAccountId":"a","newState":"s","notCreated":{"o":{"properties":["isDefault"],"type":"invalidProperties"}}`},
		{`["Lamp/get", {"accountId": "b", "ids": ["l-green-b"]}, "0"]`, `"size":3`},
		{`["Lamp/copy", {"fromAccountId": "a", "accountId": "b", "create": {"k": {"id": "l-blue", "color": "broken"}}}, "0"]`, `serverFail`},
		{`["Lamp/copy", {"fromAccountId": "a", "accountId": "r", "create": {}}, "0"]`, `accountReadOnly`},
	} {
		r := httptest.NewRequest("POST", "/jmap/api", strings.NewReader(`{"using": ["x:lamp"], "methodCalls": [`+x.call+`]}`))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r)
		v := jsontext.Value(w.Body.Bytes())
		if err := v.Canonicalize(); err != nil || !strings.Contains(string(v), x.want) {
			t.Fatalf("%s\nwant %s in\n%s", x.call, x.want, v)
		}
	}
	// A store may still use the map that it returned earlier.
	if b, _ := json.Marshal(first); string(b) != `{"watt":5}` {
		t.Fatalf("the old map changed to %s", b)
	}
}
