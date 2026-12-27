package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/dayvian-official/jmap"
	"github.com/dayvian-official/jmap/mail"
)

// limited starts a server with small limits that counts what it reads.
func limited(t *testing.T) (client, *countingBlobs) {
	s := newStore()
	b := &countingBlobs{Blobs: blobStore{s}}
	srv := &jmap.Server{URL: "http://localhost:8080", Authenticate: login, Blobs: b, Limits: jmap.Limits{SizeResponse: 1_000_000, ConcurrentDownloads: 3}}
	mail.Register(srv, mail.Config{Mailboxes: mailboxStore{s}, Threads: threadStore{s}, Emails: emailStore{s}, Identities: identityStore{s}, Submissions: submissionStore{s},
		Vacation: vacationStore{s}, Limits: mail.Limits{Message: 1_000_000}})
	return client{t: t, srv: srv, user: "alice@example.com"}, b
}

type countingBlobs struct {
	jmap.Blobs
	reads atomic.Int64
}

func (b *countingBlobs) Download(ctx context.Context, account, id jmap.ID) (io.ReadCloser, error) {
	b.reads.Add(1)
	return b.Blobs.Download(ctx, account, id)
}

func (c client) size(calls string) (int, string) {
	c.t.Helper()
	w := c.http("POST", "/jmap/api", "application/json", `{"using":["urn:ietf:params:jmap:core","urn:ietf:params:jmap:mail"],"methodCalls":[`+calls+`]}`)
	if w.Code != 200 {
		c.t.Fatal(w.Code, w.Body)
	}
	return w.Body.Len(), w.Body.String()
}

// A small request must not give an answer without end.
func TestAnswersAreLimited(t *testing.T) {
	alice, _ := limited(t)
	parts := alice.add("alice", "m1", "Subject: x\r\nContent-Type: multipart/mixed; boundary=b\r\n\r\n"+strings.Repeat("--b\r\nContent-Type: a/b\r\n\r\n\r\n", 1900)+"--b--\r\n")
	long := "Subject: x\r\nabcdefghijkl: " + strings.Repeat("y", 100_000) + "\r\n\r\nhi"
	header, headerFile := alice.add("alice", "m1", long), alice.upload("alice", long)
	body := alice.add("alice", "m1", "Subject: x\r\n\r\n"+strings.Repeat("0123456789012345678\n", 20_000))
	names := func(n int) string {
		var out []string
		for i := range n {
			name := []byte("abcdefghijkl")
			for bit := range name {
				if i>>bit&1 == 1 {
					name[bit] -= 'a' - 'A'
				}
			}
			out = append(out, fmt.Sprintf(`"header:%s"`, name))
		}
		return strings.Join(out, ",")
	}
	for name, c := range map[string]struct{ calls, want string }{
		"many properties":         {`["Email/get",{"accountId":"alice","ids":["` + header + `"],"properties":[` + names(201) + `]},"0"]`, "invalidArguments"},
		"many part properties":    {`["Email/get",{"accountId":"alice","ids":["` + parts + `"],"properties":["attachments"],"bodyProperties":[` + names(201) + `]},"0"]`, "invalidArguments"},
		"every part":              {`["Email/get",{"accountId":"alice","ids":["` + parts + `"],"properties":["attachments"],"bodyProperties":[` + names(200) + `]},"0"]`, "requestTooLarge"},
		"one header, many names":  {`["Email/get",{"accountId":"alice","ids":["` + header + `"],"properties":[` + names(100) + `]},"0"]`, "requestTooLarge"},
		"the same with a parse":   {`["Email/parse",{"accountId":"alice","blobIds":["` + headerFile + `"],"properties":[` + names(100) + `]},"0"]`, "requestTooLarge"},
		"a normal number of them": {`["Email/get",{"accountId":"alice","ids":["` + header + `"],"properties":[` + names(3) + `]},"0"]`, "yyyy"},
	} {
		if n, got := alice.size(c.calls); n > 1_500_000 || !strings.Contains(got, c.want) {
			t.Errorf("%s: %d bytes, %.200s", name, n, got)
		}
	}
	// The calls in one request share the limit.
	var calls []string
	for i := range 16 {
		calls = append(calls, fmt.Sprintf(`["Email/get",{"accountId":"alice","ids":["%s"],"properties":["bodyValues"],"fetchTextBodyValues":true},"%d"]`, body, i))
	}
	n, got := alice.size(strings.Join(calls, ","))
	if worked := strings.Count(got, `"Email/get"`); n > 1_500_000 || worked != 2 || strings.Count(got, "requestTooLarge") != 14 {
		t.Errorf("%d bytes, %d calls worked", n, worked)
	}
	// A method that does not look at the limit itself.
	calls = nil
	for i := range 16 {
		calls = append(calls, fmt.Sprintf(`["Core/echo",{"x":"%s"},"%d"]`, strings.Repeat("x", 300_000), i))
	}
	if n, got := alice.size(strings.Join(calls, ",")); n > 1_500_000 || strings.Count(got, "requestTooLarge") != 12 {
		t.Errorf("%d bytes, %d calls refused", n, strings.Count(got, "requestTooLarge"))
	}
}

// The receiver could see another sender than the one that was checked.
func TestSenderBehindALineThatIsNoField(t *testing.T) {
	alice, _ := limited(t)
	for line, want := range map[string]string{"X-Fine: yes": `"created":{"s"`, "not a field": "invalidEmail"} {
		id := alice.add("alice", "m1", "From: alice@example.com\r\nDate: Wed, 23 Dec 2026 09:30:00 +0100\r\nTo: bob@example.com\r\n"+line+"\r\n\r\nhi")
		if got := alice.call(`["EmailSubmission/set",{"accountId":"alice","create":{"s":{"identityId":"i0","emailId":"` + id + `"}}},"0"]`); !strings.Contains(got[0], want) {
			t.Errorf("%s: %s", line, got)
		}
	}
}

func TestReadingIsLimited(t *testing.T) {
	alice, b := limited(t)
	big := alice.upload("alice", "Subject: x\r\n\r\n"+strings.Repeat("0123456789", 50_000))
	b.reads.Store(0)
	_, got := alice.size(`["Email/set",{"accountId":"alice","create":{"a":{"mailboxIds":{"m1":true},"attachments":[` + strings.TrimSuffix(strings.Repeat(`{"blobId":"`+big+`","type":"a/b"},`, 400), ",") + `]}}},"0"]`)
	if b.reads.Load() > 10 || !strings.Contains(got, "tooLarge") {
		t.Errorf("%d reads for one message: %.300s", b.reads.Load(), got)
	}

	many := alice.upload("alice", "Subject: x\r\nContent-Type: multipart/mixed; boundary=b\r\n\r\n"+strings.Repeat("--b\r\n\r\nabc\r\n", 400)+"--b--\r\n")
	var ids []string
	for i := range 400 {
		ids = append(ids, fmt.Sprintf(`"p-%d-%s"`, i+1, many))
	}
	b.reads.Store(0)
	_, got = alice.size(`["Blob/copy",{"fromAccountId":"alice","accountId":"team","blobIds":[` + strings.Join(ids, ",") + `]},"0"]`)
	if b.reads.Load() != 1 || strings.Contains(got, `"notCopied":{`) {
		t.Errorf("%d reads for the parts of one message: %.300s", b.reads.Load(), got)
	}
}

// waiting is a client that reads nothing until it is released.
type waiting struct {
	*httptest.ResponseRecorder
	once    sync.Once
	reached *sync.WaitGroup
	release chan bool
}

func (w *waiting) Write(p []byte) (int, error) {
	w.once.Do(func() { w.reached.Done(); <-w.release })
	return w.ResponseRecorder.Write(p)
}

func TestDownloadsAreLimited(t *testing.T) {
	alice, _ := limited(t)
	path := "/jmap/download/alice/" + alice.upload("alice", "hello") + "/x"
	var reached, done sync.WaitGroup
	release := make(chan bool)
	for range 3 {
		reached.Add(1)
		done.Go(func() {
			r := httptest.NewRequest("GET", path, nil)
			r.SetBasicAuth("alice@example.com", "demo")
			alice.srv.ServeHTTP(&waiting{ResponseRecorder: httptest.NewRecorder(), reached: &reached, release: release}, r)
		})
	}
	reached.Wait()
	if w := alice.http("GET", path, "", ""); w.Code != 429 {
		t.Errorf("the fourth download: %d", w.Code)
	}
	close(release)
	done.Wait()
	if w := alice.http("GET", path, "", ""); w.Code != 200 {
		t.Errorf("after the others: %d", w.Code)
	}
}

func TestDeepFolders(t *testing.T) {
	s := newStore()
	parent := jmap.ID("m1")
	for i := range 2000 {
		id := jmap.ID(fmt.Sprint("x", i))
		s.accounts["alice"].mailboxes[id] = mail.Mailbox{ID: id, Name: "a", ParentID: new(parent)}
		parent = id
	}
	srv := &jmap.Server{URL: "http://localhost:8080", Authenticate: login, Blobs: blobStore{s}}
	mail.Register(srv, mail.Config{Mailboxes: mailboxStore{s}, Threads: threadStore{s}, Emails: emailStore{s}})
	_, got := client{t: t, srv: srv, user: "alice@example.com"}.size(`["Mailbox/query",{"accountId":"alice","sortAsTree":true,"filterAsTree":true},"0"]`)
	if !strings.Contains(got, `"x0","x1","x2"`) || !strings.Contains(got, `"x96","x97"`) {
		t.Errorf("%.300s", got)
	}
}

// Someone with only a shared account needs a primary account too.
func TestPrimaryAccount(t *testing.T) {
	s := newStore()
	for n, want := range map[int]bool{1: true, 2: false} {
		srv := &jmap.Server{URL: "http://localhost:8080", Blobs: blobStore{s}}
		srv.Authenticate = authenticate(n)
		mail.Register(srv, mail.Config{Mailboxes: mailboxStore{s}, Threads: threadStore{s}, Emails: emailStore{s}})
		got := client{t: t, srv: srv, user: "x"}.http("GET", "/.well-known/jmap", "", "").Body.String()
		if strings.Contains(got, `"primaryAccounts":{"urn:ietf:params:jmap:mail":"a0"}`) != want {
			t.Errorf("%d shared accounts: %s", n, got)
		}
	}
}

func authenticate(accounts int) func(*http.Request) (jmap.User, error) {
	u := jmap.User{Name: "x"}
	for i := range accounts {
		u.Accounts = append(u.Accounts, jmap.Account{ID: jmap.ID(fmt.Sprint("a", i))})
	}
	return func(*http.Request) (jmap.User, error) { return u, nil }
}
