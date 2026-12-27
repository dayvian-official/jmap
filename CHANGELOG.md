# Changelog

Versions follow [Semantic Versioning](https://semver.org). Before 1.0, a new minor version can change the API.

## Unreleased

- `mail`: refuse to write an address with a quote that never ends, such as `"\"`. In a message it took the next address with it.

## 0.1.1 (2026-12-23)

- Event connections over HTTP/2 stay open when nothing changes. They ended after 30 seconds.

## 0.1.0 (2026-12-23)

The first version.

- `jmap`: RFC 8620, with reading, changing, searching, files, live events and push.
- `mail`: RFC 8621, with folders, conversations, messages, search, sending and the vacation response.
- Limits on the work and memory that one request or message can cost.
- `jmaptest`: checks for your own storage.

[docs/standards.md](docs/standards.md) lists what is supported and what differs from the standards.
