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
| 5.4 `/copy` | Yes, for every type with `jmap.RegisterCopy`. Emails and contacts have it |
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

- The addresses in From, Sender and the envelope must belong to the identity that a client sends with. For any other, such as when redirecting a message or without a return address, the application decides with `Config.MaySend`. Without that they are refused.
- A new submission may contain the `undoStatus` "pending" or "final", although only the server sets it. Some clients send it. The value is ignored.
- `bodyStructure` always has `subParts`, also if `bodyProperties` leaves it out, because a tree without them shows nothing.
- One call can read or build messages of twice the maximum size together. More gives `tooLarge` or `requestTooLarge`.
- The answers to one request have a maximum size together, `Limits.SizeResponse`. A call that comes after that gives `requestTooLarge` and does nothing.
- One call can ask for at most 200 properties, and 200 for each part.
- Only the first 2 MB of the header fields of a message are read, and the first 10,000 addresses or message IDs of one field.
- A message with a line in its header that is not a field cannot be sent, because the receiver could see another sender than the server checked.
- `Mailbox/query` with `sortAsTree` looks at the first 100 levels.
- Attached messages can be opened up to eight levels deep.

## RFC 9007 · read receipts

The package [mail](../mail) has `MDN/send` and `MDN/parse`, if the application sets `Config.Receipts` to send them.

**Known differences**

- Someone gets one receipt for a message, also if the client asks twice in one call. The application has to guard this for calls at the same moment.
- A receipt without a subject or text gets a short one in English.
- `MDN/send` is refused as a whole if `onSuccessUpdateEmail` does not set `$mdnsent` for each receipt.

## RFC 9610 · contacts

There is no public test suite for contacts. The tests in [examples/contacts](../examples/contacts) and [contacts](../contacts) cover the rules below. No app was tried yet.

| Section | Status |
|---|---|
| 1.4 Capability | Yes |
| 2 Address books | Yes, with `onDestroyRemoveContents` and `onSuccessSetIsDefault`. What happens to the cards in one is up to the storage |
| 2 `shareWith` | The library checks that someone may share, and gives no right that they do not have. Applying it is up to the storage |
| 3 Cards | Yes. One `uid` for each account is up to the storage |
| 3.3 Searching and sorting | All conditions and all five properties to sort on. It ignores capitals and accents and finds parts of words. The storage can do it instead |
| 3.5 Photos | Yes. The library looks at the file itself, and knows JPEG, PNG, GIF, WebP, BMP and ICO |
| 3.6 `ContactCard/copy` | Yes, with the photos |

**RFC 9553, the cards.** Every property of version 1.0 is checked, also inside `localizations`. Properties of vendors and unknown ones are kept, unless their name differs only in capitals from a known one.

**Known differences**

- A card without `uid`, `@type` or `version` gets them, although the standard requires them. The examples in RFC 9610 leave them out too.
- `updated` is set when a card changes, unless the client gives another value.
- An empty text or 0 counts as a property that is not there. So `"pref": 0` is taken out, and an empty `name` of a nickname is refused.
- An email address only needs an `@`, and a time zone, country or language is not looked up in a list.
- A change is not refused for a mistake that was in the card before.
- A photo in a `data:` URI is accepted as it is. Giving it a `blobId` is up to the storage.
- A card has a maximum size, `Limits.CardSize`. All its languages together can have 5 MB, and one call can use 1,000 files.

## RFC 9670 · sharing

There is no public test suite for this either. The tests are in [principals](../principals).

| Section | Status |
|---|---|
| 1.4 Subscribing | Yes. The application says which accounts have nothing that the user subscribes to |
| 1.5 Capabilities | Yes |
| 2 Principals | Yes. Who may change them is up to the storage. Sorting works on `name`, `email` and `type` |
| 3 Notifications | Yes, reading, searching and dismissing. Making and combining them is up to the application |
| 4 Sharing | Yes, as `jmap.Shares` and `principals.CheckShares`. Address books use it |

**Known differences**

- A time zone is not looked up in a list.
- Searching ignores capitals and accents.

## Calendars

**These standards are drafts.** The package [calendars](../calendars) follows draft-ietf-jmap-calendars-36 and draft-ietf-calext-jscalendarbis-25, and changes when they do.

| Part | Status |
|---|---|
| JSCalendar events, version 2.0 | Every property is checked, also on dates that differ from their series |
| Rules for repeating | Yes, for the Gregorian calendar. The tests have the examples of RFC 5545 |
| Dates that differ, are added or are taken away | Yes |
| Time zones | From the IANA database of the computer, or `time/tzdata` |
| Groups, and version 1.0 | No |
| Calendars, identities and events: get, changes, set and copy | Yes, also for one date of a series |
| Rights, private events, hidden participants | Yes, the package enforces them |
| Properties that each user has for themselves | Yes, storage keeps them with `Personal` |
| Messages to participants | Your storage sends them, see `SendMessages` |
| Searching, also for single dates of a series | Yes, in all events, or in those that storage finds for some days |
| Notifications about changes by others | Yes, `CalendarEventNotification` |
| `Principal/getAvailability` | Yes, if the application gives the calendars and events of the principal |
| Alerts | `Event.DueAlerts` calculates them, also the default ones. The application decides when to look and sends the emails |
| `CalendarAlert` messages | Yes, with `Server.Announce` and `Server.DeliverMessage` |
| `CalendarEvent/parse` | Yes, if the application reads the iCalendar file |

**Known differences**

- An empty text, `false` or 0 counts as a property that is not there.
- A rule with another calendar, such as `"rscale": "hebrew"`, is kept, but its dates cannot be calculated.
- A second 60 never matches, because Go has no leap seconds.
- Calculating the dates of one rule stops with `cannotCalculateOccurrences` after about a million steps.
- A search for single dates stops with `cannotCalculateOccurrences` if there are more than 10,000, or if one event is too much work. The error names that event. Other searches count such an event as a match.
- Everything that one request calculates together may take about five million steps. After that, `CalendarEvent/get` for single dates stops with `requestTooLarge`, `Principal/getAvailability` with `tooLarge`, and other calls with `cannotCalculateOccurrences`. What storage calculates itself, with `AddPersonal`, `TakePersonal` or `Instance`, does not count.
- An open connection does not repeat an alert that a client missed. Clients should also calculate them.
- If events with the same UID get another `privacy` in one call, and one of them is refused for another reason, the others still change.
- With `Config.HidesPrivate`, storage decides who may see private events.
- `CalendarEvent/changes` lists an event that became secret as destroyed. It does so again when the owner changes it later.
- All dates that differ from one series together can have 20 MB, counted with a copy of the event for each.

## Other standards

- **RFC 8887**, JMAP over a WebSocket: yes, with `Server.WebSocket`. Only over HTTP/1.1, and without compression. A page of another website can only connect if the application allows that website.
- **RFC 9404**, files in a normal request: yes, with `jmap.RegisterBlobs`. It has the digests `sha-256`, `sha-512` and `sha`. One call can open 1,000 files and read four times the maximum size of an upload. `Blob/lookup` finds what the application looks up, and never says that a file does not exist.
- **RFC 9425**, quotas: yes, in the package [quotas](../quotas). The application counts, and refuses what is too much.
- **RFC 9219**, the status of S/MIME signatures: yes, with `Config.Signatures` of [mail](../mail). The application checks the signatures.
- **RFC 8291**, encrypted push: yes, tested with the example in the RFC.
- **RFC 8292 and 9749**, signed push: yes, if the application sets a key.
- **RFC 2047, 2231 and 5322**, names, subjects and file names in messages: yes. Character sets are the ones that browsers support. For others the library guesses, and sets `isEncodingProblem`.

