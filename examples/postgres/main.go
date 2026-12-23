// Command postgres is the to-do list of examples/todo with PostgreSQL as its
// storage. Sign in as demo with the password demo.
package main

import (
	"context"
	"flag"
	"log"
	"net/http"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dayvian-official/jmap"
)

// Todo is one item on the list.
type Todo struct {
	ID    jmap.ID `json:"id" jmap:"server"`
	Title string  `json:"title"`
	Done  bool    `json:"done"`
}

// Filter is what clients can search on.
type Filter struct {
	Done *bool  `json:"done"`
	Text string `json:"text"`
}

func login(r *http.Request) (jmap.User, error) {
	name, password, _ := r.BasicAuth()
	if name != "demo" || password != "demo" {
		return jmap.User{}, jmap.ErrUnauthenticated
	}
	return jmap.User{Name: name, Accounts: []jmap.Account{{ID: "demo", Name: "Demo", Personal: true}}}, nil
}

func newServer(addr string, todos *store) *jmap.Server {
	srv := &jmap.Server{URL: "http://" + addr, Authenticate: login}
	jmap.Register(srv, "https://example.com/jmap/todo", "Todo", todos)
	jmap.RegisterQuery(srv, "Todo", todos)
	return srv
}

func main() {
	addr := flag.String("addr", "localhost:8080", "where to listen")
	database := flag.String("database", "postgres://postgres:test@localhost:5432/postgres", "the address of the database")
	flag.Parse()
	db, err := pgxpool.New(context.Background(), *database)
	if err != nil {
		log.Fatal(err)
	}
	if _, err := db.Exec(context.Background(), schema); err != nil {
		log.Fatal(err)
	}
	srv := newServer(*addr, &store{db})
	log.Printf("listening on http://%s/.well-known/jmap", *addr)
	log.Fatal(http.ListenAndServe(*addr, srv))
}
