# Contributing

- **Bugs and ideas:** open an issue. For a security problem, follow [SECURITY.md](SECURITY.md) instead.
- **Larger changes:** open an issue first, so nobody does work that does not fit. The goals are to follow the standards and to stay easy to use. When they conflict, the standard wins.

## Before you open a pull request

```sh
gofmt -l .        # prints nothing
go vet ./...
go test -race ./...
```

- Add a test that fails without your change.
- If a requirement of RFC 8620, 8621, 9553, 9610 or 9670 now works differently, update [docs/standards.md](docs/standards.md).
- The root package only uses the standard library. Ask before you add a dependency elsewhere.
- Do not copy code or tests from projects without a compatible licence. The public JMAP test suite has no licence, so we run it and do not copy it.
- Only use invented data, with domains such as `example.com`. Never add names, addresses, mail or code from a real product or person.

## Licence

Contributions are under the [Apache License 2.0](LICENSE), as its section 5 says. Only send work that you may license that way.
