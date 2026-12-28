# jmap

Add [JMAP](https://jmap.io) to a Go server that already has its own storage.

You describe an object as a struct and implement a few storage methods. The library does the protocol: batched calls, references between calls, patches, partial failures, limits and errors. For mail it also reads and writes the messages, and for contacts it checks the cards. It needs the Go standard library, and the packages `mail`, `contacts`, `calendars`, `principals` and `quotas` also need `golang.org/x/text`.

**Status:** early development. The core and mail work, but no real product uses them yet, nobody outside the project has reviewed the security, and the API can still change. The public JMAP test suite passes except for one test, and the mail apps aerc and meli work with it. [docs/standards.md](docs/standards.md) lists exactly what is supported.

## Try it

You need Go 1.27.5 or later. An older Go from 1.21 on downloads it by itself.

```sh
git clone https://github.com/dayvian-official/jmap
cd jmap
go run ./examples/todo      # add -addr localhost:9000 if the port is taken
```

Then in another terminal, in a POSIX shell such as Bash:

```sh
curl -u demo:demo -H 'Content-Type: application/json' http://localhost:8080/jmap/api -d '{
  "using": ["https://example.com/jmap/todo"],
  "methodCalls": [
    ["Todo/set", {"accountId": "demo", "create": {"new": {"title": "Buy milk"}}}, "a"],
    ["Todo/get", {"accountId": "demo", "ids": null}, "b"]
  ]}'
```

The answer contains the new item, in `"list":[{"done":false,"id":"t0","title":"Buy milk"}]`.

## Use it

```sh
go get github.com/dayvian-official/jmap
```

These are the parts that matter. The [example in the documentation](https://pkg.go.dev/github.com/dayvian-official/jmap#example-package) is a whole program in one file.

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

`login` finds out who sent a request, and returns that person with the accounts they may open. `todos` is your storage. Which methods does it need?

| Interface | Methods | Gives clients |
|---|---|---|
| `jmap.Reader` | `Get`, `Changes` | `Todo/get`, `Todo/changes` |
| `jmap.Writer` | `Write`, with one transaction for the whole call | `Todo/set` |
| `jmap.Separate` | `State`, `Create`, `Update`, `Destroy`, each with its own transaction | `Todo/set` |
| `jmap.Querier` | `Query`, added with `jmap.RegisterQuery` | `Todo/query` |
| `jmap.QueryChanger` | `QueryChanges`, optional | `Todo/queryChanges` |

`jmap.RegisterCopy` adds `Todo/copy`, which needs nothing more from your storage.

[examples/todo](examples/todo) is a complete server in two short files, and [examples/postgres](examples/postgres) is the same one with PostgreSQL. That one is a Go module of its own, so run it from a clone with `cd examples/postgres && go run .`.

- `jmap:"server"` marks a property that only the server sets, and `jmap:"immutable"` one that cannot change after creation.
- Use `jmap.ID` for every property that refers to another object, and a pointer for one that may be null.
- Implement `SetDefaults` on the struct if a property does not start at its zero value.
- Add a field `map[string]jsontext.Value` with the tag `json:",embed"` if clients may also store properties that the struct does not have.
- `jmap.Checked` puts your own rules in front of any storage.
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
- Before sending, the library checks that the identity allows the addresses, that the recipients are valid, and removes Bcc. Your `Submissions` puts the result in a queue. `Config.MaySend` can allow more, such as sending for a colleague or redirecting a message.
- `Config.Receipts` adds read receipts (RFC 9007).
- HTML in a message comes from strangers. The library does not clean it, so a client must do that before showing it.

Try it with `go run ./examples/mail`, and sign in as `alice@example.com` with the password `demo`. That server keeps everything in memory and only delivers to its own two users.

## Contacts

The package [contacts](contacts) adds everything from RFC 9610: address books, and contacts as JSContact cards (RFC 9553).

```go
srv := &jmap.Server{URL: url, Authenticate: login, Blobs: blobs} // Blobs is optional, for photos
contacts.Register(srv, contacts.Config{AddressBooks: books, Cards: cards})
```

- Your storage keeps a `contacts.AddressBook` and a `contacts.Card`. The library checks what clients send, fills in the `uid` and the dates, copies contacts with their photos to another account, and refuses a photo that is not an image.
- Properties that the library does not know are in `Other`, at every level. Store them too, because the standard does not allow to lose them.
- The library searches by itself, for which it loads all contacts of the account. With thousands of them, implement `jmap.Querier[contacts.Filter]`. `contacts.NewSearch` can still do the comparing.

Try it with `go run ./examples/contacts`, and sign in as `alice@example.com` with the password `demo`.

## Calendars

The package [calendars](calendars) adds calendars and events that can repeat, as JSCalendar events. **It follows drafts**, so it changes when they do.

```go
calendars.Register(srv, calendars.Config{Calendars: lists, Identities: identities, Events: events, IsLocal: isLocal})
```

- Your storage keeps a `calendars.Calendar` and a `calendars.Event`, and says for which events the answers come to the account. The library checks what clients send, and works with single dates of a series.
- For a shared calendar, storage returns every event as a whole. The library leaves out what someone may not see, and refuses what they may not change. `Event.TakePersonal` splits off what each user has for themselves, such as alerts.
- `Event.Occurrences` gives the dates of an event in a period, and `Event.Instance` one of them as an event of its own.
- The library searches by itself. With thousands of events, implement `calendars.Finder`, so that it only loads those in some days.
- Storage sends the messages to participants. `calendars.SendMessages` says when the client wants that.
- `Event.DueAlerts` gives the alerts that go off in a period. Look regularly, and pass each one to `srv.Announce` and `srv.DeliverMessage`.
- `Config.Availability` lets people ask when someone is busy, and `Config.Parse` lets clients open iCalendar files. Both are optional.

## Sharing

The package [principals](principals) adds the people, groups and rooms that data can be shared with (RFC 9670), and notifications for someone whose rights changed.

```go
principals.Register(srv, principals.Config{Principals: people, Notifications: notifications})
```

- In `Authenticate`, set `User.Principals` to who the user is, and `Account.Owner` to who an account belongs to.
- An account of someone else is `Unlisted` while the user subscribes to nothing in it. Methods can still use it.
- Give your own type a property `shareWith` of type `jmap.Shares`. `principals.CheckShares` checks a change of it, and `principals.Compare` tells who to notify. Address books already do the first.

## WebSocket

With `srv.WebSocket = &jmap.WebSocket{}`, clients can send requests and hear about changes over one connection (RFC 8887). The address is `/jmap/ws`, and a proxy has to pass the headers `Upgrade` and `Connection` on. List other websites that may connect in `Origins`.

## Files and quotas

`jmap.RegisterBlobs` lets clients make and read small files in a normal request (RFC 9404), after `Server.Blobs` is set. The package [quotas](quotas) tells them how much they may store and send (RFC 9425):

```go
jmap.RegisterBlobs(srv, jmap.BlobMethods{})
quotas.Register(srv, limits) // your storage of quotas.Quota
```

## Your own methods

`Server.Handle` adds a method, `Server.Wrap` changes an existing one, and `Server.Describe` sets what clients read about a capability. The packages `mail`, `contacts`, `calendars`, `principals` and `quotas` are built on these public functions too.

## Files

Set `Server.Blobs` to something with `Upload` and `Download`. The library limits the size, and sends every download as an attachment that a browser does not run.

## Tell clients about changes

**Open connection.** This works without any setting. The library reports what clients change through JMAP. If something changes in another way, or in another process, call `srv.Changed(account)`. Pass `srv.Close` to `http.Server.RegisterOnShutdown`, so that open connections do not hold up a shutdown.

**Push to an address.** Set `Server.Push` with a store for the subscriptions, and call `srv.Deliver` for each subscription when something changed. When that happens and how often you retry is up to you, so it fits your own job queue. The library only calls public addresses, checks that the client really receives messages, and encrypts them if the client gave keys. With `Push.Client` you send them with a client of your own, which then has to refuse private addresses itself.

## Before you put it on the internet

- Use your own `http.Server` with a `ReadHeaderTimeout` and an `IdleTimeout`. `http.ListenAndServe` has no timeouts. A `ReadTimeout` also limits how long an upload may take.
- Use HTTPS, because clients send a password or token with every request.
- Limit how often someone can try to sign in. The library does not.
- Limit how much each user can store. `Server.Limits` is about single requests.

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

[CONTRIBUTING.md](CONTRIBUTING.md) has the rules for changes, and [SECURITY.md](SECURITY.md) says how to report a security problem. [CHANGELOG.md](CHANGELOG.md) lists what changed.

## Licence

[Apache 2.0](LICENSE)
