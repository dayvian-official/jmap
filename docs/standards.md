# What is supported

The [public JMAP test suite](https://github.com/jmapio/jmap-test-suite) needs a mail server, so it has not run yet. Until then this list rests on our own tests.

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
| 5.4 `/copy` | Not yet |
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

## Other standards

- **RFC 8291**, encrypted push: yes, tested with the example in the RFC.
- **RFC 8292 and 9749**, signed push: yes, if the application sets a key.

RFC 8621 (mail and sending) is next. RFC 9610 (contacts) follows later.
