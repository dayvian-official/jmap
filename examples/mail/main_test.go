package main

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/dayvian-official/jmap"
	"github.com/dayvian-official/jmap/jmaptest"
	"github.com/dayvian-official/jmap/mail"
)

type client struct {
	t    *testing.T
	srv  *jmap.Server
	user string
	more string // capabilities
}

func start(t *testing.T) (alice, bob client) {
	srv, _ := newServer("http://localhost:8080")
	return client{t: t, srv: srv, user: "alice@example.com"}, client{t: t, srv: srv, user: "bob@example.com"}
}

func (c client) http(method, path, contentType, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", contentType)
	r.SetBasicAuth(c.user, "demo")
	w := httptest.NewRecorder()
	c.srv.ServeHTTP(w, r)
	return w
}

// call sends method calls and returns the responses as [name, result, id].
func (c client) call(calls string) []string {
	c.t.Helper()
	w := c.http("POST", "/jmap/api", "application/json", `{"using": ["urn:ietf:params:jmap:core", "urn:ietf:params:jmap:mail", "urn:ietf:params:jmap:submission", "urn:ietf:params:jmap:vacationresponse"`+c.more+`], "methodCalls": [`+calls+`]}`)
	var out struct {
		MethodResponses []any `json:"methodResponses"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != 200 {
		c.t.Fatalf("%d %s", w.Code, w.Body)
	}
	var list []string
	for _, r := range out.MethodResponses {
		b, _ := json.Marshal(r, json.Deterministic(true))
		list = append(list, string(b))
	}
	return list
}

// expect sends one call and checks that the only response contains the texts.
func (c client) expect(call string, want ...string) string {
	c.t.Helper()
	got := c.call(call)
	if len(got) != 1 {
		c.t.Fatalf("got %d responses: %s", len(got), got)
	}
	has(c.t, got[0], want...)
	return got[0]
}

func has(t *testing.T, got string, want ...string) {
	t.Helper()
	for _, w := range want {
		if no, ok := strings.CutPrefix(w, "!"); ok == strings.Contains(got, no) {
			t.Fatalf("want %s in\n%s", w, got)
		}
	}
}

func (c client) upload(account, content string) string {
	c.t.Helper()
	w := c.http("POST", "/jmap/upload/"+account, "message/rfc822", content)
	var out struct {
		BlobID string `json:"blobId"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != 200 {
		c.t.Fatalf("%d %s", w.Code, w.Body)
	}
	return out.BlobID
}

func between(s, from, to string) string {
	_, s, _ = strings.Cut(s, from)
	s, _, _ = strings.Cut(s, to)
	return s
}

// add imports a message and returns its ID.
func (c client) add(account, mailbox, raw string) string {
	c.t.Helper()
	got := c.expect(fmt.Sprintf(`["Email/import", {"accountId": %q, "emails": {"a": {"blobId": %q, "mailboxIds": {%q: true}}}}, "0"]`, account, c.upload(account, raw), mailbox), `"notCreated":null`)
	return between(got, `"id":"`, `"`)
}

func TestStorage(t *testing.T) {
	ctx := jmap.WithUser(t.Context(), users["alice@example.com"])
	s := newStore()
	jmaptest.Storage(t, jmaptest.Config[mail.Mailbox]{
		Store: mailboxStore{s}, Account: "alice", Context: ctx,
		New:     func(n int) mail.Mailbox { return mail.Mailbox{Name: fmt.Sprint("folder ", n)} },
		Change:  func(m *mail.Mailbox) { m.SortOrder++ },
		Refused: &mail.Mailbox{Name: "Inbox"},
	})
	jmaptest.Storage(t, jmaptest.Config[mail.Email]{
		Store: emailStore{s}, Account: "alice", Context: ctx,
		New:     func(n int) mail.Email { return newEmail(n, "m1") },
		Change:  func(e *mail.Email) { e.Keywords = mail.SetOf(fmt.Sprint("k", !e.Keywords["ktrue"])) },
		Refused: new(newEmail(0, "nowhere")),
	})
	jmaptest.Storage(t, jmaptest.Config[mail.Identity]{
		Store: identityStore{s}, Account: "alice", Context: ctx,
		New:     func(n int) mail.Identity { return mail.Identity{Email: "alice@example.com", Name: fmt.Sprint(n)} },
		Change:  func(i *mail.Identity) { i.Name += "x" },
		Refused: &mail.Identity{Email: "bob@example.com"},
	})
	jmaptest.Storage(t, jmaptest.Config[mail.Submission]{
		Store: submissionStore{s}, Account: "alice", Context: ctx,
		New:    func(int) mail.Submission { return mail.Submission{Envelope: &mail.Envelope{}} },
		Change: func(v *mail.Submission) { v.UndoStatus = mail.UndoCanceled },
	})
}

func newEmail(n int, mailbox jmap.ID) mail.Email {
	raw := fmt.Appendf(nil, "Subject: message %d\r\nMessage-ID: <%d@x>\r\n\r\ntext %d", n%4, n, n%3)
	m, err := mail.Parse(raw)
	if err != nil {
		panic(err)
	}
	return mail.Email{MailboxIDs: mail.SetOf(mailbox), Keywords: mail.Set[string]{}, Size: int64(len(raw)), Summary: m.Summary(), Raw: raw}
}

type plainQuery struct{ emailStore }

func (q plainQuery) Query(ctx context.Context, account jmap.ID, query jmap.Query[mail.EmailFilter]) (jmap.Result, error) {
	for _, by := range query.Sort { // the library does this for the store
		if !slices.Contains(sorts, by.Property) {
			return jmap.Result{}, jmap.ErrUnsupportedSort
		}
	}
	return q.emailStore.Query(ctx, account, mail.EmailQuery{Query: query})
}

func TestQueries(t *testing.T) {
	s := newStore()
	err := emailStore{s}.Write(t.Context(), "alice", func(tx jmap.Tx[mail.Email]) error {
		for n := range 9 {
			if err := tx.Create(new(newEmail(n, "m1"))); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	jmaptest.Queries(t, jmaptest.QueryConfig[mail.EmailFilter]{
		Store: plainQuery{emailStore{s}}, Account: "alice", Sorts: []string{"receivedAt", "size", "subject", "from", "sentAt"},
		Filters: []mail.EmailFilter{{Text: "message 1"}, {Body: "text 2"}, {InMailbox: "m1"}, {InMailbox: "m2"}, {Header: []string{"message-id", "3@x"}}},
	})
}

func TestEmails(t *testing.T) {
	alice, _ := start(t)
	id := alice.add("alice", "m1", "From: Ann <ann@x>\r\nReceived: by x; Wed, 23 Dec 2026 09:30:00 +0100\r\nReceived: by y; Tue, 22 Dec 2026 09:30:00 +0100\r\nSubject: Hi\r\n\r\nbody")
	get := func(want ...string) {
		t.Helper()
		alice.expect(`["Email/get", {"accountId": "alice", "ids": ["`+id+`"], "properties": ["keywords", "mailboxIds", "receivedAt", "header:FROM:asAddresses", "header:Subject"]}, "0"]`, want...)
	}
	set := func(patch string, want ...string) {
		t.Helper()
		alice.expect(`["Email/set", {"accountId": "alice", "update": {"`+id+`": `+patch+`}}, "0"]`, want...)
	}
	get(`"receivedAt":"2026-12-23T08:30:00Z"`, `"header:FROM:asAddresses":[{"email":"ann@x","name":"Ann"}]`, `"header:Subject":" Hi"`)
	set(`{"keywords/$Seen": true, "keywords/Work": true}`, `"notUpdated":null`)
	get(`"keywords":{"$seen":true,"work":true}`)
	set(`{"keywords/$seen": null, "mailboxIds": {"m2": true, "m4": true}}`, `"notUpdated":null`)
	get(`"keywords":{"work":true}`, `"mailboxIds":{"m2":true,"m4":true}`)
	for _, patch := range []string{`{"keywords/x": false}`, `{"keywords/a b": true}`, `{"mailboxIds": {}}`, `{"mailboxIds/m2": null, "mailboxIds/m4": null}`, `{"mailboxIds/m99": true}`,
		`{"subject": "x"}`, `{"receivedAt": "2020-01-01T00:00:00Z"}`, `{"draft": "x"}`, `{"size": 1}`, `{"header:X": "a"}`} {
		set(patch, `"updated":null`, `"type":"invalidProperties"`)
	}
	get(`"keywords":{"work":true}`, `"mailboxIds":{"m2":true,"m4":true}`)
	for _, sent := range []string{`{"subject": "x"}`, `{"mailboxIds": {}}`, `{"mailboxIds": {"m1": true}, "draft": "0"}`, `{"mailboxIds": {"m1": true}, "preview": "x"}`, `{"mailboxIds": {"m1": true}, "blobId": "x"}`} {
		alice.expect(`["Email/set", {"accountId": "alice", "create": {"0": `+sent+`}}, "0"]`, `"created":null`, `"type":"invalidProperties"`)
	}
	// A refused email leaves the others, and later calls can refer to them.
	got := alice.call(`["Mailbox/set", {"accountId": "alice", "create": {"box": {"name": "New"}}}, "0"],
		["Email/set", {"accountId": "alice", "create": {"good": {"mailboxIds": {"#box": true}, "subject": "Good"}, "bad": {"mailboxIds": {"#box": true}, "size": 1}}}, "1"],
		["Email/get", {"accountId": "alice", "ids": ["#good", "#bad"], "properties": ["subject"]}, "2"]`)
	has(t, got[1], `"good":{"blobId"`, `"notCreated":{"bad"`)
	has(t, got[2], `"subject":"Good"`, `"notFound":["#bad"]`)
	alice.expect(`["Email/get", {"accountId": "alice", "ids": ["`+id+`"], "properties": ["header:From:asDate"]}, "0"]`, `"invalidArguments"`)
	alice.expect(`["Email/import", {"accountId": "alice", "emails": {"a": {"blobId": "nothing", "mailboxIds": {"m1": true}}, "b": {"blobId": "`+alice.upload("alice", "no header")+`", "mailboxIds": {"m1": true}}}}, "0"]`,
		`"a":{"description":"there is no such file","properties":["blobId"],"type":"invalidProperties"}`, `"b":{"type":"invalidEmail"}`)
}

func TestFilesArePrivate(t *testing.T) {
	alice, bob := start(t)
	const raw = "Content-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\n\r\ntop\r\n--b\r\nContent-Type: message/rfc822\r\n\r\nSubject: in\r\nContent-Type: text/html\r\n\r\n<b>deep</b>\r\n--b--"
	private := alice.upload("team", raw)
	part := "p-2-" + private
	for _, blob := range []string{private, part, "p-1-" + part} {
		if w := alice.http("GET", "/jmap/download/team/"+blob+"/x", "", ""); w.Code != 200 {
			t.Errorf("alice cannot read %s: %d", blob, w.Code)
		}
		if w := bob.http("GET", "/jmap/download/team/"+blob+"/x", "", ""); w.Code != 404 {
			t.Errorf("bob can read %s: %d %s", blob, w.Code, w.Body)
		}
		bob.expect(`["Email/parse", {"accountId": "team", "blobIds": ["`+blob+`"]}, "0"]`, `"notFound":["`+blob+`"]`, `"parsed":null`)
		bob.expect(`["Email/set", {"accountId": "team", "create": {"a": {"mailboxIds": {"m1": true}, "attachments": [{"blobId": "`+blob+`"}]}}}, "0"]`, `"type":"blobNotFound"`, `"notFound":["`+blob+`"]`)
		bob.expect(`["Email/import", {"accountId": "team", "emails": {"a": {"blobId": "`+blob+`", "mailboxIds": {"m1": true}}}}, "0"]`, `"created":null`)
	}
	if got := alice.http("GET", "/jmap/download/team/p-1-"+part+"/x", "", "").Body.String(); got != "<b>deep</b>" {
		t.Errorf("got %q", got)
	}
	alice.expect(`["Email/parse", {"accountId": "team", "blobIds": ["`+part+`"], "properties": ["id", "subject", "bodyValues", "htmlBody"], "bodyProperties": ["blobId"], "fetchHTMLBodyValues": true}, "0"]`,
		`"id":null`, `"subject":"in"`, `"value":"<b>deep</b>"`, `"htmlBody":[{"blobId":"p-1-`+part+`"}]`)
	for _, blob := range []string{"p-3-" + private, "p--" + private, strings.Repeat("p-1-", 30) + private} {
		if w := alice.http("GET", "/jmap/download/team/"+blob+"/x", "", ""); w.Code != 404 {
			t.Errorf("%s: %d", blob, w.Code)
		}
	}
	// Once it is an email, everyone in the account may read it.
	id := alice.add("team", "m1", raw)
	got := bob.expect(`["Email/get", {"accountId": "team", "ids": ["`+id+`"], "properties": ["attachments"], "bodyProperties": ["blobId"]}, "0"]`, `"blobId":"p-2-`)
	if w := bob.http("GET", "/jmap/download/team/"+between(got, `"blobId":"`, `"`)+"/x", "", ""); w.Code != 200 {
		t.Errorf("bob cannot read an email of the team: %d", w.Code)
	}
	bob.expect(`["Email/get", {"accountId": "alice", "ids": []}, "0"]`, `"accountNotFound"`)
}

func TestSending(t *testing.T) {
	alice, bob := start(t)
	draft := func(extra string) string {
		return `["Email/set", {"accountId": "alice", "create": {"d": {"mailboxIds": {"m2": true}, "keywords": {"$draft": true}, "from": [{"name": null, "email": "alice@example.com"}],
			"to": [{"name": null, "email": "bob@example.com"}], "bcc": [{"name": null, "email": "secret@example.com"}], "subject": "Lunch"` + extra + `}}}, "0"]`
	}
	got := alice.call(draft("") + `, ["EmailSubmission/set", {"accountId": "alice", "create": {"s": {"identityId": "i0", "emailId": "#d"}},
		"onSuccessUpdateEmail": {"#s": {"mailboxIds/m2": null, "mailboxIds/m3": true, "keywords/$draft": null}}}, "1"],
		["Email/get", {"accountId": "alice", "ids": ["#d"], "properties": ["mailboxIds", "keywords", "bcc"]}, "2"]`)
	if len(got) != 4 {
		t.Fatalf("%s", got)
	}
	has(t, got[1], `"EmailSubmission/set"`, `"bob@example.com":{"delivered":"yes"`, `"secret@example.com":{"delivered":"no"`, `"undoStatus":"final"`)
	has(t, got[2], `["Email/set"`, `"notUpdated":null`, `"1"]`)
	has(t, got[3], `"mailboxIds":{"m3":true}`, `"keywords":{}`, `secret@example.com`)
	submission := between(got[1], `"id":"`, `"`)

	got = bob.call(`["Email/query", {"accountId": "bob", "filter": {"inMailbox": "m1"}}, "0"], ["Email/get", {"accountId": "bob", "#ids": {"resultOf": "0", "name": "Email/query", "path": "/ids"}, "properties": ["subject", "bcc", "headers"]}, "1"]`)
	has(t, got[1], `"subject":"Lunch"`, `"bcc":null`, `!secret`)

	// Nothing happens to the email if sending is refused.
	got = alice.call(draft(`, "header:Sender:asAddresses": [{"name": null, "email": "bob@example.com"}]`) + `, ["EmailSubmission/set", {"accountId": "alice", "create": {"s": {"identityId": "i0", "emailId": "#d"}}, "onSuccessDestroyEmail": ["#s"]}, "1"]`)
	if len(got) != 2 {
		t.Fatalf("%s", got)
	}
	has(t, got[1], `"type":"forbiddenFrom"`)
	alice.expect(`["EmailSubmission/set", {"accountId": "alice", "create": {"s": {"identityId": "i9", "emailId": "e999"}}}, "0"]`, `"properties":["emailId","identityId"]`)
	alice.expect(`["EmailSubmission/set", {"accountId": "alice", "update": {"`+submission+`": {"undoStatus": "canceled"}}}, "0"]`, `"type":"cannotUnsend"`)
	alice.expect(`["EmailSubmission/set", {"accountId": "alice", "update": {"`+submission+`": {"sendAt": "2030-01-01T00:00:00Z"}}}, "0"]`, `"type":"invalidProperties"`)
	alice.expect(`["EmailSubmission/query", {"accountId": "alice", "filter": {"undoStatus": "final"}, "sort": [{"property": "sentAt"}]}, "0"]`, `"ids":["`+submission+`"]`)

	// Destroying the record can take the email with it.
	got = alice.call(`["EmailSubmission/set", {"accountId": "alice", "destroy": ["` + submission + `"], "onSuccessDestroyEmail": ["` + submission + `"]}, "0"]`)
	if len(got) != 2 {
		t.Fatalf("%s", got)
	}
	has(t, got[1], `["Email/set"`, `"destroyed":["e`)
	alice.expect(`["Identity/set", {"accountId": "alice", "create": {"a": {"email": "bob@example.com"}, "b": {"email": "x\r\ny@z"}}, "destroy": ["i0"]}, "0"]`, `"a":{"type":"forbiddenFrom"}`, `"b":{"properties":["email"]`, `"i0":{"type":"forbidden"}`)

	// A client may guess the undoStatus, but it cannot start with "canceled".
	email := alice.add("alice", "m2", "Date: Wed, 23 Dec 2026 12:00:00 +0000\r\nFrom: alice@example.com\r\nTo: bob@example.com\r\n\r\nhi")
	for status, want := range map[string]string{"final": `"created":{"s":{`, "pending": `"undoStatus":"final"`, "canceled": `"properties":["undoStatus"]`} {
		alice.expect(`["EmailSubmission/set", {"accountId": "alice", "create": {"s": {"identityId": "i0", "emailId": "`+email+`", "undoStatus": "`+status+`"}}}, "0"]`, want)
	}
}

func TestCopy(t *testing.T) {
	alice, _ := start(t)
	id := alice.add("alice", "m1", "Subject: Copy me\r\n\r\nbody")
	copyOf := func(args string) string {
		return `["Email/copy", {"fromAccountId": "alice", "accountId": "team", ` + args + `}, "0"]`
	}
	one := `"create": {"c": {"id": "` + id + `", "mailboxIds": {"m1": true}}}`
	alice.expect(copyOf(`"ifFromInState": "x", `+one), `"stateMismatch"`)
	alice.expect(copyOf(`"create": {"c": {"id": "`+id+`", "mailboxIds": {"m1": true}, "subject": "x"}, "d": {"id": "e999", "mailboxIds": {"m1": true}}}`), `"created":null`, `"c":{`, `"type":"invalidProperties"`, `"d":{"type":"notFound"}`)
	got := alice.call(copyOf(`"onSuccessDestroyOriginal": true, ` + one))
	if len(got) != 2 {
		t.Fatalf("%s", got)
	}
	has(t, got[0], `"created":{"c":{"blobId"`, `!mailboxIds`)
	has(t, got[1], `["Email/set",{"accountId":"alice"`, `"destroyed":["`+id+`"]`)
	alice.expect(`["Email/query", {"accountId": "team", "filter": {"subject": "copy"}, "calculateTotal": true}, "0"]`, `"total":1`)
}

func TestMailboxes(t *testing.T) {
	alice, _ := start(t)
	got := alice.expect(`["Mailbox/set", {"accountId": "alice", "create": {"a": {"name": "A", "sortOrder": 9}, "b": {"name": "B", "parentId": "#a"}, "c": {"name": "0", "parentId": "#b"}}}, "0"]`, `"notCreated":null`)
	a, b, c := between(got, `"a":{"id":"`, `"`), between(got, `"b":{"id":"`, `"`), between(got, `"c":{"id":"`, `"`)
	has(t, got, `"isSubscribed":true`)
	query := func(args string, want ...string) {
		t.Helper()
		alice.expect(`["Mailbox/query", {"accountId": "alice", "sort": [{"property": "name"}], `+args+`}, "0"]`, want...)
	}
	query(`"filter": {"hasAnyRole": false}`, `"ids":["`+c+`","`+a+`","`+b+`"]`, `"canCalculateChanges":true`)
	query(`"filter": {"hasAnyRole": false}, "sortAsTree": true`, `"ids":["`+a+`","`+b+`","`+c+`"]`, `"canCalculateChanges":false`)
	query(`"filter": {"operator": "NOT", "conditions": [{"name": "b"}]}, "filterAsTree": true`, `!"`+c+`"`, `"`+a+`"`)
	query(`"filter": {"parentId": null, "role": null}`, `"ids":["`+a+`"]`)
	query(`"filter": {"parentId": 5}`, `"invalidArguments"`)
	for _, update := range []string{`"` + a + `": {"parentId": "` + c + `"}`, `"` + a + `": {"parentId": "` + a + `"}`, `"` + a + `": {"name": ""}`, `"` + a + `": {"role": "boss"}`, `"` + a + `": {"totalEmails": 1}`} {
		alice.expect(`["Mailbox/set", {"accountId": "alice", "update": {`+update+`}}, "0"]`, `"updated":null`, `"invalidProperties"`)
	}
	state := between(alice.expect(`["Mailbox/get", {"accountId": "alice", "ids": []}, "0"]`), `"state":"`, `"`)
	changes := `["Mailbox/changes", {"accountId": "alice", "sinceState": "` + state + `"}, "0"]`
	id := alice.add("alice", c, "Subject: x\r\n\r\ny")
	alice.expect(changes, `"updatedProperties":["totalEmails"`, `"updated":["`+c+`"]`)
	alice.expect(`["Mailbox/set", {"accountId": "alice", "destroy": ["`+a+`", "`+c+`"]}, "0"]`, `"destroyed":null`, `"mailboxHasChild"`, `"mailboxHasEmail"`)
	alice.expect(`["Mailbox/set", {"accountId": "alice", "destroy": ["`+c+`"], "onDestroyRemoveEmails": true}, "0"]`, `"destroyed":["`+c+`"]`)
	alice.expect(changes, `"updatedProperties":null`, `"destroyed":["`+c+`"]`)
	alice.expect(`["Email/get", {"accountId": "alice", "ids": ["`+id+`"]}, "0"]`, `"notFound":["`+id+`"]`)
}

// The example in RFC 8621, section 2, about the trash.
func TestUnreadThreads(t *testing.T) {
	alice, _ := start(t)
	first := alice.add("alice", "m1", "Subject: x\r\nMessage-ID: <1@x>\r\n\r\ny")
	alice.add("alice", "m6", "Subject: Re: x\r\nIn-Reply-To: <1@x>\r\n\r\ny")
	alice.expect(`["Email/set", {"accountId": "alice", "update": {"`+first+`": {"keywords/$seen": true}}}, "0"]`, `"notUpdated":null`)
	get := func(box string) string {
		return alice.expect(`["Mailbox/get", {"accountId": "alice", "ids": ["` + box + `"], "properties": ["unreadThreads"]}, "0"]`)
	}
	has(t, get("m1"), `"unreadThreads":0`)
	has(t, get("m6"), `"unreadThreads":1`)
	alice.expect(`["Email/query", {"accountId": "alice", "collapseThreads": true, "calculateTotal": true}, "0"]`, `"total":1`, `"canCalculateChanges":false`)
	alice.expect(`["Email/query", {"accountId": "alice", "calculateTotal": true, "sort": [{"property": "hasKeyword", "keyword": "$SEEN", "isAscending": false}]}, "0"]`, `"ids":["`+first+`"`, `"total":2`)
	for _, sort := range []string{`{"property": "hasKeyword"}`, `{"property": "size", "keyword": "x"}`, `{"property": "colour"}`} {
		alice.expect(`["Email/query", {"accountId": "alice", "sort": [`+sort+`]}, "0"]`, `["error"`)
	}
}

func TestSnippetsAndVacation(t *testing.T) {
	alice, _ := start(t)
	id := alice.add("alice", "m1", "Subject: Football & fun\r\nContent-Type: text/html\r\n\r\n<p title=foot>My <b>foot</b> &lt;script&gt;</p>")
	alice.expect(`["SearchSnippet/get", {"accountId": "alice", "filter": {"text": "foot"}, "emailIds": ["`+id+`", "e999"]}, "0"]`,
		`"subject":"<mark>Foot</mark>ball &amp; fun"`, `"preview":"My <mark>foot</mark> &lt;script&gt;"`, `"notFound":["e999"]`)
	alice.expect(`["SearchSnippet/get", {"accountId": "alice", "filter": {"operator": "NOT", "conditions": [{"text": "foot"}]}, "emailIds": ["`+id+`"]}, "0"]`, `"preview":null`, `"notFound":null`)
	alice.expect(`["VacationResponse/set", {"accountId": "alice", "create": {"a": {}}, "update": {"singleton": {"isEnabled": true}}, "destroy": ["singleton"]}, "0"]`, `"type":"singleton"`, `"willDestroy"`)
	alice.expect(`["VacationResponse/set", {"accountId": "alice", "update": {"singleton": {"isEnabled": true, "subject": "Away"}}}, "0"]`, `"updated":{"singleton":null}`)
	alice.expect(`["VacationResponse/get", {"accountId": "alice", "ids": null}, "0"]`, `"isEnabled":true`, `"textBody":null`)
	alice.expect(`["VacationResponse/changes", {"accountId": "alice", "sinceState": "0"}, "0"]`, `"unknownMethod"`)
}

func TestSignIn(t *testing.T) {
	srv, _ := newServer("http://localhost:8080")
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest("GET", "/.well-known/jmap", nil))
	if w.Code != http.StatusUnauthorized {
		t.Error(w.Code)
	}
}
