package main

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/dayvian-official/jmap"
	"github.com/dayvian-official/jmap/mail"
)

// custom starts a server for Alice with a changed configuration.
func custom(t *testing.T, change func(*mail.Config)) client {
	s := newStore()
	srv := &jmap.Server{URL: "http://localhost:8080", Blobs: blobStore{s}, Authenticate: login}
	c := mail.Config{Mailboxes: mailboxStore{s}, Threads: threadStore{s}, Emails: emailStore{s}, Identities: identityStore{s}, Submissions: submissionStore{s}, Vacation: vacationStore{s}}
	change(&c)
	mail.Register(srv, c)
	return client{t: t, srv: srv, user: "alice@example.com"}
}

func TestSendingForSomeoneElse(t *testing.T) {
	var asked []mail.Sending
	allow := true
	alice := custom(t, func(c *mail.Config) {
		c.MaySend = func(_ context.Context, account jmap.ID, s mail.Sending) (bool, error) {
			asked = append(asked, s)
			return allow, nil
		}
	})
	send := func(raw, envelope string, want ...string) {
		t.Helper()
		id := alice.add("alice", "m1", raw)
		alice.expect(`["EmailSubmission/set", {"accountId": "alice", "create": {"s": {"identityId": "i0", "emailId": "`+id+`"`+envelope+`}}}, "0"]`, want...)
	}
	const date = "Date: Wed, 23 Dec 2026 12:00:00 +0000\r\n"
	own := date + "From: alice@example.com\r\nTo: bob@example.com\r\n\r\nhi"
	behalf := date + "From: boss@example.com\r\nSender: alice@example.com\r\nTo: bob@example.com\r\n\r\nhi"
	received := "Resent-From: alice@example.com\r\n" + date + "From: carl@example.net\r\nTo: alice@example.com\r\n\r\nhi"
	redirect := `, "envelope": {"mailFrom": {"email": "alice@example.com"}, "rcptTo": [{"email": "bob@example.com"}]}`

	send(own, "", `"created":{"s":{`)
	if len(asked) != 0 {
		t.Errorf("asked about an own address: %+v", asked)
	}
	send(behalf, "", `"created":{"s":{`)
	send(received, redirect, `"created":{"s":{`)
	send(own, strings.Replace(redirect, "alice@example.com", "", 1), `"created":{"s":{`)
	if len(asked) != 3 {
		t.Fatalf("asked %d times", len(asked))
	}
	if a := asked[0]; a.Sender != "alice@example.com" || !slices.Equal(a.From, []string{"boss@example.com"}) || a.MailFrom != a.Sender || a.Identity.ID != "i0" || a.EmailID == "" {
		t.Errorf("got %+v", a)
	}
	if a := asked[1]; a.Sender != "" || a.From[0] != "carl@example.net" || a.MailFrom != "alice@example.com" || !slices.Equal(a.To, []string{"bob@example.com"}) || a.Message.Headers[0].Name != "Resent-From" {
		t.Errorf("got %+v", a)
	}
	allow = false
	send(behalf, "", `"type":"forbiddenFrom"`)
	send(own, strings.Replace(redirect, "alice@example.com", "carl@example.net", 1), `"type":"forbiddenMailFrom"`)
	// What is never right does not depend on the answer.
	allow = true
	send(own, strings.Replace(redirect, "alice@example.com", "a@b@c d", 1), `"type":"forbiddenMailFrom"`)
	send("From: a@example.net, b@example.net\r\n"+date+"To: bob@example.com\r\n\r\nhi", "", `"type":"invalidEmail"`)
}

type receipts struct {
	sent   []*mail.Receipt
	refuse error
	find   map[string]jmap.ID
}

func (r *receipts) Send(_ context.Context, _ jmap.ID, x *mail.Receipt) error {
	if r.refuse == nil {
		r.sent = append(r.sent, x)
	}
	return r.refuse
}
func (r *receipts) Find(_ context.Context, _ jmap.ID, id string) (jmap.ID, error) {
	return r.find[id], nil
}

func TestReceipts(t *testing.T) {
	r := &receipts{find: map[string]jmap.ID{}}
	alice := custom(t, func(c *mail.Config) { c.Receipts = r })
	alice.more = `, "` + mail.ReceiptCapability + `"`
	const asks = "Date: Wed, 23 Dec 2026 12:00:00 +0000\r\nFrom: carl@example.net\r\nTo: alice@example.com\r\nMessage-ID: <m1@example.net>\r\nDisposition-Notification-To: Carl <carl@example.net>\r\nOriginal-Recipient: rfc822; team@example.com\r\nSubject: é\r\n\r\nhé"
	email := alice.add("alice", "m1", asks)
	send := func(id, more, update string, want ...string) []string {
		t.Helper()
		got := alice.call(`["MDN/send", {"accountId": "alice", "identityId": "i0", "send": {"k": {"forEmailId": "` + id + `", "disposition": {"actionMode": "manual-action", "sendingMode": "mdn-sent-manually", "type": "displayed"}` + more + `}}, "onSuccessUpdateEmail": {` + update + `}}, "0"]`)
		has(t, got[0], want...)
		return got
	}
	const mark = `"#k": {"keywords/$mdnsent": true}`

	send(email, "", "", "invalidArguments")
	send(email, "", `"#k": {"keywords/$seen": true}`, "invalidArguments")
	send(email, "", mark+`, "e1": {"keywords/$seen": true}`, "invalidArguments")
	send("nothing", "", mark, `"type":"notFound"`, `"sent":null`)
	send(alice.add("alice", "m1", "From: a@example.net\r\n\r\nhi"), "", mark, `"type":"notFound"`)
	send(email, `, "finalRecipient": "rfc822; boss@example.com"`, mark, `"type":"forbiddenFrom"`)
	for more, property := range map[string]string{
		`, "originalMessageId": "x"`: "originalMessageId", `, "error": ["x"]`: "error", `, "reportingUA": "a\r\nDisposition: b"`: "reportingUA", `, "subject": "a\nb"`: "subject",
		`, "extensionFields": {"Disposition": "x"}`: "extensionFields", `, "extensionFields": {"X-A": "b\r\nc: d"}`: "extensionFields", `, "extensionFields": {"X A": "b"}`: "extensionFields",
	} {
		send(email, more, mark, `"properties":["`+property+`"]`)
	}
	r.refuse = mail.ErrReceiptSent
	send(email, "", mark, `"type":"mdnAlreadySent"`)
	r.refuse = nil
	if len(r.sent) != 0 {
		t.Fatalf("sent %d receipts that were refused", len(r.sent))
	}

	got := send(email, `, "subject": "Gelesen: é", "textBody": "Ja\nhé", "reportingUA": "app; 1.0", "includeOriginalMessage": true, "extensionFields": {"X-Two": "b", "X-One": "a"}`, mark,
		`"sent":{"k":{"finalRecipient":"rfc822; alice@example.com","originalMessageId":"<m1@example.net>","originalRecipient":"rfc822; team@example.com"}}`, `"notSent":null`)
	if len(got) != 2 {
		t.Fatalf("%s", got)
	}
	has(t, got[1], `"Email/set"`, `"updated":{"`+email+`":null}`)
	send(email, "", mark, `"type":"mdnAlreadySent"`)
	if len(r.sent) != 1 || string(r.sent[0].EmailID) != email || !slices.Equal(r.sent[0].To, []string{"carl@example.net"}) || r.sent[0].Automatic {
		t.Fatalf("got %+v", r.sent)
	}
	raw := string(r.sent[0].Raw)
	has(t, raw, "To: carl@example.net\r\n", "<alice@example.com>\r\n", "In-Reply-To: <m1@example.net>\r\n", "report-type=disposition-notification", "!Auto-Submitted",
		"Content-Type: message/disposition-notification\r\n", "Reporting-UA: app; 1.0\r\nOriginal-Recipient: rfc822; team@example.com\r\nFinal-Recipient: rfc822; alice@example.com\r\nOriginal-Message-ID: <m1@example.net>\r\nDisposition: manual-action/mdn-sent-manually; displayed\r\nX-One: a\r\nX-Two: b\r\n",
		"Content-Type: message/rfc822\r\nContent-Transfer-Encoding: 8bit\r\n")

	// Whoever gets it can read it.
	r.find["m1@example.net"] = "e77"
	parse := func(raw string, want ...string) {
		t.Helper()
		blob := alice.upload("alice", raw)
		alice.expect(`["MDN/parse", {"accountId": "alice", "blobIds": ["`+blob+`", "gone"]}, "0"]`, append(want, `"notFound":["gone"]`)...)
	}
	parse(raw, `"forEmailId":"e77"`, `"subject":"Gelesen: é"`, `"textBody":"Ja\nhé`, `"includeOriginalMessage":true`, `"error":null`, `"extensionFields":{"X-One":"a","X-Two":"b"}`,
		`"disposition":{"actionMode":"manual-action","sendingMode":"mdn-sent-manually","type":"displayed"}`, `"finalRecipient":"rfc822; alice@example.com"`, `"mdnGateway":null`, `"notParsable":null`)
	report := "From: a@example.net\r\nContent-Type: multipart/report; report-type=disposition-notification; boundary=b\r\n\r\n--b\r\n\r\nhi\r\n--b\r\nContent-Type: message/disposition-notification\r\n\r\nFinal-Recipient: rfc822; a@example.net\r\nDisposition: %s\r\nError: one\r\nError: two\r\n--b--"
	parse(strings.Replace(report, "%s", "automatic-action/MDN-sent-automatically; Processed/error", 1), `"type":"processed"`, `"sendingMode":"mdn-sent-automatically"`, `"error":["one","two"]`, `"forEmailId":null`, `"subject":null`)
	parse(strings.Replace(report, "%s", "displayed", 1), `"parsed":null`, `"notParsable":["`)
	parse(asks, `"parsed":null`, `"notParsable":["`)

	// Automatic, with only what the server fills in.
	second := alice.add("alice", "m1", strings.ReplaceAll(asks, "m1@", "m2@"))
	alice.call(`["MDN/send", {"accountId": "alice", "identityId": "i0", "send": {"k": {"forEmailId": "` + second + `", "disposition": {"actionMode": "automatic-action", "sendingMode": "mdn-sent-automatically", "type": "displayed"}},
		"twice": {"forEmailId": "` + second + `", "disposition": {"actionMode": "automatic-action", "sendingMode": "mdn-sent-automatically", "type": "displayed"}}}, "onSuccessUpdateEmail": {"#k": {"keywords": {"$mdnsent": true}}, "#twice": {"keywords": {"$mdnsent": true}}}}, "0"]`)
	if len(r.sent) != 2 || !r.sent[1].Automatic {
		t.Fatalf("%d receipts", len(r.sent))
	}
	has(t, string(r.sent[1].Raw), "Auto-Submitted: auto-replied\r\n", "Subject: Read receipt\r\n", "!message/rfc822")
}

func TestSignatures(t *testing.T) {
	alice := custom(t, func(c *mail.Config) {
		c.Signatures = func(_ context.Context, _ jmap.ID, emails []mail.Email) (map[jmap.ID]mail.Signature, error) {
			out := map[jmap.ID]mail.Signature{}
			for _, e := range emails {
				if e.BlobID == "" {
					t.Error("no blob")
				}
				if e.ID == emails[0].ID {
					out[e.ID] = mail.Signature{Status: mail.SignatureFailed, AtDelivery: mail.SignatureVerified, Errors: []string{"expired"}}
				}
			}
			return out, nil
		}
	})
	first, second := alice.add("alice", "m1", "From: a@example.net\r\n\r\n1"), alice.add("alice", "m1", "From: a@example.net\r\n\r\n2")
	alice.expect(`["Email/get", {"accountId": "alice", "ids": ["`+first+`", "`+second+`"], "properties": ["smimeStatus", "smimeStatusAtDelivery", "smimeErrors", "smimeVerifiedAt"]}, "0"]`,
		`{"id":"`+first+`","smimeErrors":["expired"],"smimeStatus":"signed/failed","smimeStatusAtDelivery":"signed/verified","smimeVerifiedAt":null}`,
		`{"id":"`+second+`","smimeErrors":null,"smimeStatus":null,"smimeStatusAtDelivery":null,"smimeVerifiedAt":null}`)
	alice.expect(`["Email/get", {"accountId": "alice", "ids": ["`+first+`"]}, "0"]`, "!smime")
	has(t, alice.http("GET", "/.well-known/jmap", "", "").Body.String(), `"`+mail.SignatureCapability+`":{}`)

	plain, _ := start(t)
	plain.expect(`["Email/get", {"accountId": "alice", "ids": [], "properties": ["smimeStatus"]}, "0"]`, "invalidArguments")
	plain.expect(`["Email/query", {"accountId": "alice", "filter": {"hasSmime": true}}, "0"]`, "unsupportedFilter")
}
