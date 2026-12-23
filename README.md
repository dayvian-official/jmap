# jmap

Add [JMAP](https://jmap.io) to a Go server that already has its own storage.

You describe an object as a struct and implement a few storage methods. The library does the protocol: batched calls, references between calls, patches, partial failures, limits and errors. It only needs the Go standard library.

**Status:** early development. The core works, with search, files and push. Mail is missing, and the API can still change. [docs/standards.md](docs/standards.md) lists exactly what is supported.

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

[examples/todo](examples/todo) is a complete server in two short files.

- `jmap:"server"` marks a property that only the server sets, and `jmap:"immutable"` one that cannot change after creation.
- Use `jmap.ID` for every property that refers to another object, and a pointer for one that may be null.
- Implement `SetDefaults` on the struct if a property does not start at its zero value.
- `jmap.UserFrom(ctx)` gives the signed-in person in every storage call.
- Return `jmap.Invalid`, `jmap.ErrForbidden` or another `*jmap.Error` to refuse something. All other errors go to `Server.OnError`, and the client only sees `serverFail`.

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

## Development

Needs Go 1.27.5 or later, because older versions have security problems in the packages used here.

```sh
go vet ./... && go test ./...
go test -run '^$' -fuzz FuzzAPI -fuzztime 1m .
```

This repository will be public. Never add names, addresses, data or code from a product that uses it.

## Licence

[Apache 2.0](LICENSE)
