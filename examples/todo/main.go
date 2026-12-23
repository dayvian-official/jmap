// Command todo is a small JMAP server for a to-do list. Sign in as demo with
// the password demo.
package main

import (
	"log"
	"net/http"

	"github.com/dayvian-official/jmap"
)

// Todo is one item on the list.
type Todo struct {
	ID    jmap.ID `json:"id" jmap:"server"`
	Title string  `json:"title"`
	Done  bool    `json:"done"`
}

func login(r *http.Request) (jmap.User, error) {
	name, password, _ := r.BasicAuth()
	if name != "demo" || password != "demo" {
		return jmap.User{}, jmap.ErrUnauthenticated
	}
	return jmap.User{Name: name, Accounts: []jmap.Account{{ID: "demo", Name: "Demo", Personal: true}}}, nil
}

func newServer(todos *store) *jmap.Server {
	srv := &jmap.Server{URL: "http://localhost:8080", Authenticate: login}
	jmap.Register(srv, "https://example.com/jmap/todo", "Todo", todos)
	return srv
}

func main() {
	log.Println("listening on http://localhost:8080/.well-known/jmap")
	log.Fatal(http.ListenAndServe("localhost:8080", newServer(&store{})))
}
