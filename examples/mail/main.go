// Command mail is a small JMAP mail server that keeps everything in memory. It
// delivers messages between its own users, and never sends any to others.
//
// Sign in as alice@example.com or bob@example.com with the password demo.
package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"net/http"
	"time"

	"github.com/dayvian-official/jmap"
	"github.com/dayvian-official/jmap/mail"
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
	s := newStore()
	srv := &jmap.Server{
		URL:          url,
		Authenticate: login,
		Blobs:        blobStore{s},
		Push:         &jmap.Push{Store: &subscriptions{}},
	}
	mail.Register(srv, mail.Config{
		Mailboxes:   mailboxStore{s},
		Threads:     threadStore{s},
		Emails:      emailStore{s},
		Identities:  identityStore{s},
		Submissions: submissionStore{s},
		Vacation:    vacationStore{s},
		Limits:      mail.Limits{EmailSorts: sorts, MailboxDepth: maxDepth},
	})
	s.changed = func(account jmap.ID) {
		srv.Changed(account)
		go push(srv, account)
	}
	return srv, s
}

// push tells every subscription of the people in this account.
func push(srv *jmap.Server, account jmap.ID) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	for _, u := range users {
		list, _ := srv.Push.Store.List(ctx, u.Name)
		for _, sub := range list {
			for _, a := range u.Accounts {
				if a.ID != account {
					continue
				}
				err := srv.Deliver(ctx, u, sub, account)
				if e, ok := errors.AsType[*jmap.PushError](err); ok && e.Gone() {
					_ = srv.Push.Store.Delete(ctx, u.Name, sub.ID)
				} else if err != nil {
					log.Print("push: ", err)
				}
			}
		}
	}
}

func main() {
	addr := flag.String("addr", "localhost:8080", "where to listen")
	url := flag.String("url", "", "the address that clients use, if a proxy such as nginx is in between")
	flag.Parse()
	if *url == "" {
		*url = "http://" + *addr
	}
	srv, _ := newServer(*url)
	log.Printf("listening on %s, for clients at %s/.well-known/jmap", *addr, *url)
	log.Fatal(http.ListenAndServe(*addr, srv))
}
