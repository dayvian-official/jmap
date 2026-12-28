# Changelog

Versions follow [Semantic Versioning](https://semver.org). Before 1.0, a new minor version can change the API.

## 0.2.3 (2026-12-28)

- `jmap`: `Push.Client` and `NewPushClient`, for a server that has to send pushes in its own way, such as through a proxy. Without it nothing changes.

## 0.2.2 (2026-12-28)

- `calendars`: the limit of 0.2.1 also counts looking for dates on which only something personal is different, when an event changes and in notifications. Before, one `CalendarEvent/set` could still keep the server busy for minutes.
- `jmap`: a set or copy stops when the client is gone.

## 0.2.1 (2026-12-28)

- `calendars`: the calls of one request together may only take a limited number of steps to calculate dates. Before, only a search had a limit for all its events, so `CalendarEvent/get` with single dates of many series could keep the server busy.
- `calendars`: reading events and free and busy times stops when the client is gone.
- `contacts`, `calendars`, `mail`: `ErrDuplicate` also has a description.

## 0.2.0 (2026-12-28)

Programs for 0.1.1 work without changes.

- `contacts`: RFC 9610, with address books, cards (RFC 9553), search and copying.
- `calendars`: calendars, identities and events of JSCalendar 2.0, with repeating, time zones and sharing. They can be searched, also for single dates, and there are notifications about changes by others, alerts, and free and busy times. This follows drafts.
- `Server.Announce` and `Server.DeliverMessage` send clients a message that is not a change, such as an alert.
- `principals`: a search can use the `calendarAddress`.
- `WithDestroyFirst` for types where a client can replace one object by another.
- `principals`: RFC 9670, with people, groups and rooms, notifications, and checks for sharing.
- `jmap`: `User.Principals`, `Account.Owner`, `Account.Unlisted`, `Server.DescribeUser`, `Server.AccountInfo` and `WithOnlyDestroy`.
- `jmap`: `RegisterCopy`, `Checked`, `WithSetDefault`, `Server.CopyBlob`, `Shares`, and types that keep properties they do not know.
- `Set`, `SetOf` and `Words` moved from `mail` to `jmap`. The old names still work.
- `mail`: `Config.MaySend` can allow other senders, such as for a colleague or to redirect a message, and an empty return address.
- `mail`: read receipts, RFC 9007.
- `mail`: the status of S/MIME signatures, RFC 9219, if the application checks them.
- `jmap`: `Server.WebSocket` for RFC 8887, requests and changes over one connection. It is off by default.
- `quotas`: RFC 9425, how much someone may store or send.
- `jmap`: `RegisterBlobs` for RFC 9404, to make and read small files in a normal request.
- `jmap`: `Call.Uses` tells whether the client asked for a type.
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
