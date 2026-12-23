# jmap

Add [JMAP](https://jmap.io) to a Go server that already has its own storage.

You describe an object as a struct and implement a few storage methods. The library does the protocol: batched calls, references between calls, patches, partial failures, limits and errors. For mail it also reads and writes the messages. It needs the Go standard library, and the package `mail` also needs `golang.org/x/text` for character sets.

**Status:** early development. The core and mail work, but no real product uses them yet, nobody outside the project has reviewed the security, and the API can still change. The public JMAP test suite passes except for one test, and the mail apps aerc and meli work with it. [docs/standards.md](docs/standards.md) lists exactly what is supported.

## Try it

```sh
go run ./examples/todo      # add -addr localhost:9000 if the port is taken
```

```sh
curl -u demo:demo -H 'Content-Type: application/json' http://localhost:8080/jmap/api -d '{
  "using": ["https://example.com/jmap/todo"],
  "methodCalls": [
    ["Todo/set", {"accountId": "demo", "create": {"new": {"title": "Buy milk"}}}, "a"],
    ["Todo/get", {"accountId": "demo", "ids": null}, "b"]
  ]}'
```

## Use it

```go
type Todo struct {
	ID    jmap.ID `json:"id" jmap:"server"`
	Title string  `json:"title"`
	Done  bool    `json:"done"`
}

srv := &jmap.Server{URL: "http://localhost:8080", Authenticate: login}
jmap.Register(srv, "https://example.com/jmap/todo", "Todo", todos)
http.ListenAndServe("localhost:8080", srv)
```

`todos` is your storage. Which methods does it need?

| Interface | Methods | Gives clients |
|---|---|---|
| `jmap.Reader` | `Get`, `Changes` | `Todo/get`, `Todo/changes` |
| `jmap.Writer` | `Write`, with one transaction for the whole call | `Todo/set` |
| `jmap.Separate` | `State`, `Create`, `Update`, `Destroy`, each with its own transaction | `Todo/set` |
| `jmap.Querier` | `Query`, added with `jmap.RegisterQuery` | `Todo/query` |
| `jmap.QueryChanger` | `QueryChanges`, optional | `Todo/queryChanges` |

[examples/todo](examples/todo) is a complete server in two short files, and [examples/postgres](examples/postgres) is the same one with PostgreSQL.

- `jmap:"server"` marks a property that only the server sets, and `jmap:"immutable"` one that cannot change after creation.
- Use `jmap.ID` for every property that refers to another object, and a pointer for one that may be null.
- Implement `SetDefaults` on the struct if a property does not start at its zero value.
- `jmap.UserFrom(ctx)` gives the signed-in person in every storage call.
- Return `jmap.Invalid`, `jmap.ErrForbidden` or another `*jmap.Error` to refuse something. All other errors go to `Server.OnError`, and the client only sees `serverFail`.

## Mail

The package [mail](mail) adds everything from RFC 8621: folders, conversations, messages, drafts, search and sending.

```go
srv := &jmap.Server{URL: url, Authenticate: login, Blobs: blobs}
mail.Register(srv, mail.Config{
	Mailboxes: mailboxes, Threads: threads, Emails: emails,
	Identities: identities, Submissions: submissions, // optional, for sending
})
```

- Your storage keeps the raw message in `Blobs`, and facts such as folders and keywords in a `mail.Email`. The library does the rest: header fields, parts, attachments, character sets, previews and new messages.
- When mail arrives, call `mail.Parse`. Store its `Summary()`, so that a list loads fast, and use its `Text()` for your search index.
- Before sending, the library checks that the identity allows the addresses, that the recipients are valid, and removes Bcc. Your `Submissions` puts the result in a queue.
- HTML in a message comes from strangers. The library does not clean it, so a client must do that before showing it.

Try it with `go run ./examples/mail`, and sign in as `alice@example.com` with the password `demo`. That server keeps everything in memory and only delivers to its own two users.

## Your own methods

`Server.Handle` adds a method, `Server.Wrap` changes an existing one, and `Server.Describe` sets what clients read about a capability. The package `mail` is built on these public functions too.

## Files

Set `Server.Blobs` to something with `Upload` and `Download`. The library limits the size, and sends every download as an attachment that a browser does not run.

## Tell clients about changes

**Open connection.** This works without any setting. The library reports what clients change through JMAP. If something changes in another way, or in another process, call `srv.Changed(account)`. Pass `srv.Close` to `http.Server.RegisterOnShutdown`, so that open connections do not hold up a shutdown.

**Push to an address.** Set `Server.Push` with a store for the subscriptions, and call `srv.Deliver` for each subscription when something changed. When that happens and how often you retry is up to you, so it fits your own job queue. The library only calls public addresses, checks that the client really receives messages, and encrypts them if the client gave keys.

## Test your storage

```go
func TestStore(t *testing.T) {
	jmaptest.Storage(t, jmaptest.Config[Todo]{
		Store:   todos,
		Account: "demo",
		New:     func(n int) Todo { return Todo{Title: fmt.Sprint("item ", n)} },
		Change:  func(v *Todo) { v.Done = !v.Done },
		Refused: &Todo{}, // something your storage refuses
	})
}
```

`jmaptest.Queries` does the same for search. Each check is named after the rule it covers, such as "a refused object leaves the others", which fails in PostgreSQL if a savepoint is missing.

## PostgreSQL

These four things are easy to get wrong. [examples/postgres/store.go](examples/postgres/store.go) shows all of them, and its tests fail without them.

- **Lock the account when a write starts**, for example with `SELECT … FOR UPDATE` on a row with its state. Otherwise a later state can become visible before an earlier one, and clients miss a change.
- **Read the objects and the state from one snapshot**, with `REPEATABLE READ`.
- **Give each create, update and destroy a savepoint**, so that one refused object does not stop the others.
- **Refuse the character `\u0000` in text.** JSON can contain it, but PostgreSQL cannot store it, and the error would stop the whole call.

## Development

Needs Go 1.27.5 or later, because older versions have security problems in the packages used here.

```sh
go vet ./... && go test ./...
go test -run '^$' -fuzz FuzzAPI -fuzztime 1m .
(cd examples/postgres && JMAP_TEST_DATABASE_URL=postgres://… go test ./...)
conformance/run.sh      # the public JMAP test suite, needs Node.js 22
```

This repository will be public. Never add names, addresses, data or code from a product that uses it.

## Licence

[Apache 2.0](LICENSE)
