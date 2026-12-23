package jmap_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dayvian-official/jmap"
)

func TestOwnMethods(t *testing.T) {
	const uri = "https://example.com/own"
	account := jmap.Account{ID: "a", Name: "A", Personal: true}
	srv := &jmap.Server{URL: "http://localhost", OnError: func(*http.Request, string, error) {}, Authenticate: func(*http.Request) (jmap.User, error) {
		return jmap.User{Name: "u", Accounts: []jmap.Account{account}}, nil
	}}
	srv.Handle(uri, "Own/one", func(_ context.Context, c *jmap.Call) (any, error) {
		var in struct {
			AccountID *jmap.ID `json:"accountId"`
			Next      bool     `json:"next"`
		}
		if err := c.Decode(&in); err != nil {
			return nil, err
		}
		if _, err := c.Account(in.AccountID); err != nil {
			return nil, err
		}
		if in.Next {
			if err := c.Then("Own/two", map[string]int{"n": 2}); err != nil {
				return nil, err
			}
		}
		return map[string]bool{"next": in.Next}, nil
	})
	srv.Handle(uri, "Own/two", func(_ context.Context, c *jmap.Call) (any, error) {
		// Only the first method may start others, so they cannot go on forever.
		return c.Args, c.Then("Own/two", c.Args)
	})
	srv.Wrap("Own/one", func(next jmap.Handler) jmap.Handler {
		return func(ctx context.Context, c *jmap.Call) (any, error) {
			extra := 0
			if err := c.Take("extra", &extra); err != nil {
				return nil, err
			}
			if extra > 1 {
				return nil, jmap.ErrForbidden
			}
			return next(ctx, c)
		}
	})
	srv.Describe(uri, map[string]int{"max": 1}, func(a jmap.Account) any { return map[string]string{"name": a.Name} })

	send := func(method, path, body string) string {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r)
		return w.Body.String()
	}
	if got := send("GET", "/.well-known/jmap", ""); !strings.Contains(got, `"https://example.com/own":{"max":1}`) || !strings.Contains(got, `"https://example.com/own":{"name":"A"}`) {
		t.Error(got)
	}
	for args, want := range map[string]string{
		`{"accountId": "a", "extra": 1}`:   `[["Own/one",{"next":false},"0"]]`,
		`{"accountId": "a", "extra": 2}`:   `[["error",{"type":"forbidden"},"0"]]`,
		`{"accountId": "a", "extra": "x"}`: `[["error",{"type":"invalidArguments","description":"wrong value for extra"},"0"]]`,
		`{"accountId": "a", "next": true}`: `[["Own/one",{"next":true},"0"],["Own/two",{"n":2},"0"]]`,
		`{"accountId": "b", "next": true}`: `[["error",{"type":"accountNotFound"},"0"]]`,
	} {
		if got := send("POST", "/jmap/api", `{"using": ["`+uri+`"], "methodCalls": [["Own/one", `+args+`, "0"]]}`); !strings.Contains(got, `"methodResponses":`+want) {
			t.Errorf("%s\ngot  %s\nwant %s", args, got, want)
		}
	}
	defer func() {
		if recover() == nil {
			t.Error("a method can be added after the first request")
		}
	}()
	srv.Handle(uri, "Own/late", func(context.Context, *jmap.Call) (any, error) { return nil, nil })
}
