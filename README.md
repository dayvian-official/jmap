# jmap

Add [JMAP](https://jmap.io) to a Go server that already has its own storage.

You describe an object as a struct and implement a few storage methods. The library does the protocol: batched calls, references between calls, patches, partial failures, limits and errors. It only needs the Go standard library.

**Status:** early development. The core works, but uploads, queries, push and mail are missing, and the API can still change. [docs/standards.md](docs/standards.md) lists exactly what is supported.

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

[examples/todo](examples/todo) is a complete server in two short files.

- `jmap:"server"` marks a property that only the server sets, and `jmap:"immutable"` one that cannot change after creation.
- Use `jmap.ID` for every property that refers to another object, and a pointer for one that may be null.
- Implement `SetDefaults` on the struct if a property does not start at its zero value.
- `jmap.UserFrom(ctx)` gives the signed-in person in every storage call.
- Return `jmap.Invalid`, `jmap.ErrForbidden` or another `*jmap.Error` to refuse something. All other errors go to `Server.OnError`, and the client only sees `serverFail`.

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

Each check is named after the rule it covers, such as "a refused object leaves the others", which fails in PostgreSQL if a savepoint is missing.

## Development

Needs Go 1.27.5 or later, because older versions have security problems in the packages used here.

```sh
go vet ./... && go test ./...
go test -run '^$' -fuzz FuzzAPI -fuzztime 1m .
```

This repository will be public. Never add names, addresses, data or code from a product that uses it.

## Licence

[Apache 2.0](LICENSE)
