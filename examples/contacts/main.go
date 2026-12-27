// Command contacts is a small JMAP server for contacts that keeps everything in
// memory.
//
// Sign in as alice@example.com or bob@example.com with the password demo. They
// share the account "team".
package main

import (
	"flag"
	"log"
	"net/http"

	"github.com/dayvian-official/jmap"
	"github.com/dayvian-official/jmap/contacts"
)

var users = map[string]jmap.User{
	"alice@example.com": {Name: "alice@example.com", Accounts: []jmap.Account{{ID: "alice", Name: "alice@example.com", Personal: true}, {ID: "team", Name: "Team"}}},
	"bob@example.com":   {Name: "bob@example.com", Accounts: []jmap.Account{{ID: "bob", Name: "bob@example.com", Personal: true}, {ID: "team", Name: "Team"}}},
}

func login(r *http.Request) (jmap.User, error) {
	name, password, _ := r.BasicAuth()
	u, ok := users[name]
	if !ok || password != "demo" {
		return jmap.User{}, jmap.ErrUnauthenticated
	}
	return u, nil
}

func newServer(url string) (*jmap.Server, *store) {
	s := newStore("alice", "bob", "team")
	srv := &jmap.Server{URL: url, Authenticate: login, Blobs: files{s}}
	contacts.Register(srv, contacts.Config{AddressBooks: books{s}, Cards: cards{s}})
	return srv, s
}

func main() {
	addr := flag.String("addr", "localhost:8080", "where to listen")
	flag.Parse()
	srv, _ := newServer("http://" + *addr)
	log.Printf("listening on %s", *addr)
	log.Fatal(http.ListenAndServe(*addr, srv))
}
