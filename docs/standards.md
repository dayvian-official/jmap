# What is supported

The [public JMAP test suite](https://github.com/jmapio/jmap-test-suite) runs on every change, against [examples/mail](../examples/mail). Of its 309 tests 308 pass. The other one, `binary/blob-copy-not-found`, expects the error `blobNotFound` from `Blob/copy`, but RFC 8620 section 6.3 says `notFound`. Run it yourself with `conformance/run.sh`.

Two existing mail apps were tried by hand with examples/mail on 23 December 2026:

| App | What worked | What did not |
|---|---|---|
| [aerc](https://aerc-mail.org) 0.22.1 | Reading, attachments, new mail without refreshing, replying, drafts, filtering, flags, moving to the trash, archiving | Deleting from the trash, because aerc asks to move the message to the trash again |
| [meli](https://meli-email.org) 0.9.0 | Reading, new mail without refreshing, searching, flags, creating a folder, moving, replying | Marking its copy in Sent as read, because meli uses the wrong ID. It also reports that contacts are missing |

Both apps found a problem that the suite did not: aerc only accepts the code 200 after an upload, and meli sends an `undoStatus`.

The suite does not cover everything, and it tests the library together with the storage of the example. Your own storage needs its own tests.

## RFC 8620 · core

| Section | Status |
|---|---|
| 1.2 IDs | Checked in requests and in what storage returns |
| 1.5 I-JSON | Duplicate names and invalid UTF-8 are refused |
| 2 Session | Yes. DNS discovery (2.2) is up to whoever runs the server |
| 3 Requests, errors, references | Yes |
| 3.10 Concurrent requests | Limited per user. Calls inside a request run in order |
| 4 `Core/echo` | Yes |
| 5.1 `/get` | Yes |
| 5.2 `/changes` | Yes |
| 5.3 `/set` | Yes, except the swap described below |
| 5.4 `/copy` | Only for emails |
| 5.5 `/query` | Yes. A filter has at most 250 parts and 10 levels |
| 5.6 `/queryChanges` | Yes, if the storage supports it |
| 6 Uploads, downloads, `Blob/copy` | Yes. How long unused files stay, and who may read them, is up to the storage |
| 7.2 Push to an address | Yes. The application decides when to send and retry |
| 7.3 Event source | Yes |

**Known differences**

- Two updates in one call cannot swap a unique value, unless the storage checks it only at the end of the transaction. RFC 8620 asks for this in section 5.3.
- `/changes` returns at most `maxObjectsInGet` IDs, so the result fits in one `/get`.
- An update of an object that the same call destroys is refused with `willDestroy`, which the RFC allows.
- A push to an address contains the state of every type the client asked for in the changed accounts, also of types that did not change.
- When a push address does not accept the first message, the subscription is refused instead of kept.

## RFC 8621 · mail

| Section | Status |
|---|---|
| 1.5 Push, with `EmailDelivery` | Yes |
| 2 Mailboxes | Yes. The library searches and sorts them itself |
| 3 Threads | Yes. Storage decides which messages belong together |
| 4.1 Header forms and body parts | Yes |
| 4.2 to 4.5 Reading and searching | Yes. Searching is up to the storage |
| 4.6 `Email/set` | Yes |
| 4.7 to 4.9 `Email/copy`, `Email/import`, `Email/parse` | Yes |
| 5 Search snippets | Yes |
| 6 Identities | Yes |
| 7 Sending | Yes. The library checks the message and the addresses. The queue is up to the storage |
| 8 Vacation response | Reading and changing it. Sending the answers is up to the application |

**Known differences**

- The addresses in From and Sender must belong to the identity that a client sends with, or else sending is refused. So redirecting a message from someone else does not work yet.
- An empty return address in the envelope is refused.
- A new submission may contain the `undoStatus` "pending" or "final", although only the server sets it. Some clients send it. The value is ignored.
- `bodyStructure` always has `subParts`, also if `bodyProperties` leaves it out, because a tree without them shows nothing.
- One call can read or build messages of twice the maximum size together. More gives `tooLarge` or `requestTooLarge`.
- The answers to one request have a maximum size together, `Limits.SizeResponse`. A call that comes after that gives `requestTooLarge` and does nothing.
- One call can ask for at most 200 properties, and 200 for each part.
- Only the first 2 MB of the header fields of a message are read, and the first 10,000 addresses or message IDs of one field.
- A message with a line in its header that is not a field cannot be sent, because the receiver could see another sender than the server checked.
- `Mailbox/query` with `sortAsTree` looks at the first 100 levels.
- Attached messages can be opened up to eight levels deep.

## Other standards

- **RFC 8291**, encrypted push: yes, tested with the example in the RFC.
- **RFC 8292 and 9749**, signed push: yes, if the application sets a key.
- **RFC 2047, 2231 and 5322**, names, subjects and file names in messages: yes. Character sets are the ones that browsers support. For others the library guesses, and sets `isEncodingProblem`.

RFC 9610 (contacts) follows later.
