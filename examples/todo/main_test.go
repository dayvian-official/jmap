package main

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dayvian-official/jmap/jmaptest"
)

func TestStore(t *testing.T) {
	jmaptest.Storage(t, jmaptest.Config[Todo]{
		Store:   &store{},
		Account: "demo",
		New:     func(n int) Todo { return Todo{Title: fmt.Sprint("item ", n)} },
		Change:  func(v *Todo) { v.Done = !v.Done },
		Refused: &Todo{},
	})
}

// The request from the README.
func TestServer(t *testing.T) {
	r := httptest.NewRequest("POST", "/jmap/api", strings.NewReader(`{
		"using": ["https://example.com/jmap/todo"],
		"methodCalls": [
			["Todo/set", {"accountId": "demo", "create": {"new": {"title": "Buy milk"}}}, "a"],
			["Todo/get", {"accountId": "demo", "ids": null}, "b"]
		]}`))
	r.Header.Set("Content-Type", "application/json")
	r.SetBasicAuth("demo", "demo")
	w := httptest.NewRecorder()
	newServer("localhost:8080", &store{}).ServeHTTP(w, r)
	if want := `"list":[{"done":false,"id":"t0","title":"Buy milk"}]`; w.Code != 200 || !strings.Contains(w.Body.String(), want) {
		t.Fatalf("got %d %s", w.Code, w.Body)
	}
}
