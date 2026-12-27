package jmap_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/dayvian-official/jmap"
)

type nodeFilter struct {
	Name   string `json:"name"`
	IsRoot *bool  `json:"isRoot"`
}

func (s *nodes) Query(_ context.Context, _ jmap.ID, q jmap.Query[nodeFilter]) (jmap.Result, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(q.Sort) > 0 && q.Sort[0].Property != "id" {
		return jmap.Result{}, jmap.ErrUnsupportedSort
	}
	var ids []jmap.ID
	for id, n := range s.m {
		if q.Filter.Match(func(f nodeFilter) bool {
			return (f.Name == "" || f.Name == n.Name) && (f.IsRoot == nil || *f.IsRoot == (n.Parent == nil))
		}) {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	if len(q.Sort) > 0 && q.Sort[0].Descending {
		slices.Reverse(ids)
	}
	r, err := q.Page(ids, s.state())
	r.Changes = true
	return r, err
}

// changer can also tell what changed in a list.
type changer struct{ *nodes }

func (changer) QueryChanges(_ context.Context, _ jmap.ID, q jmap.Since[nodeFilter]) (jmap.Delta, error) {
	return jmap.Delta{Removed: []jmap.ID{"n1"}, Added: []jmap.Added{{ID: "n9", Index: 4}, {ID: "n1", Index: 0}}, New: "q2", Total: 7}, nil
}

func many(n int) *nodes {
	s := &nodes{n: n, m: map[jmap.ID]Node{}}
	for i := range n {
		id := jmap.ID(fmt.Sprintf("n%02d", i))
		s.m[id] = Node{ID: id, Name: fmt.Sprint("name", i%2)}
	}
	return s
}

func TestQuery(t *testing.T) {
	s := many(8)
	srv := newServer(s, nil)
	srv.Collations = []string{"i;unicode-casemap"}
	jmap.RegisterQuery(srv, "Node", s)
	deep := strings.Repeat(`{"operator":"NOT","conditions":[`, 11) + `{}` + strings.Repeat(`]}`, 11)
	wide := `{"operator":"OR","conditions":[{}` + strings.Repeat(`,{}`, 300) + `]}`
	for _, x := range []struct{ args, want string }{
		{``, `"canCalculateChanges":false,"ids":["n00","n01","n02","n03","n04"],"limit":5,"position":0,"queryState":"s8"}`},
		{`"limit":2,"position":-3,"calculateTotal":true`, `"ids":["n05","n06"],"position":5,"queryState":"s8","total":8}`},
		{`"limit":0`, `"ids":[],"position":0`},
		{`"limit":99`, `"limit":5`},
		{`"limit":-1`, "invalidArguments"},
		{`"position":9007199254740992`, "invalidArguments"},
		{`"limit":1,"anchor":"n03","anchorOffset":-1,"position":7`, `"ids":["n02"]`},
		{`"anchor":"nope"`, "anchorNotFound"},
		{`"limit":1,"sort":[{"property":"id","isAscending":false,"collation":"i;unicode-casemap"}]`, `"ids":["n07"]`},
		{`"sort":[{"property":"id","collation":"nope"}]`, "unsupportedSort"},
		{`"sort":[{"property":"nope"}]`, "unsupportedSort"},
		{`"sort":[{"property":"id","extra":1}]`, "unsupportedSort"},
		{`"sort":[{}]`, "invalidArguments"},
		{`"filter":{"name":"name1"},"limit":2`, `"ids":["n01","n03"]`},
		{`"filter":{"operator":"NOT","conditions":[{"name":"name1"},{"isRoot":false}]},"limit":2`, `"ids":["n00","n02"]`},
		{`"filter":{"operator":"AND","conditions":[]},"limit":1`, `"ids":["n00"]`},
		{`"filter":{"operator":"OR","conditions":[]}`, `"ids":[]`},
		{`"filter":{"operator":"XOR","conditions":[]}`, "invalidArguments"},
		{`"filter":{"operator":"AND"}`, "invalidArguments"},
		{`"filter":{"nope":1}`, "unsupportedFilter"},
		{`"filter":{"name":1}`, "invalidArguments"},
		{`"filter":[]`, "invalidArguments"},
		{`"filter":` + deep, "unsupportedFilter"},
		{`"filter":` + wide, "unsupportedFilter"},
	} {
		if x.args != "" {
			x.args = "," + x.args
		}
		expect(t, calls(t, srv, `["Node/query",{"accountId":"a"`+x.args+`},"0"]`), x.want)
	}
	expect(t, calls(t, srv, `["Node/queryChanges",{"accountId":"a","sinceQueryState":"s1"},"0"]`), "cannotCalculateChanges")

	srv = newServer(s, nil)
	jmap.RegisterQuery(srv, "Node", changer{s})
	expect(t, calls(t, srv, `["Node/query",{"accountId":"a"},"0"]`), `"canCalculateChanges":true`)
	expect(t, calls(t, srv, `["Node/queryChanges",{"accountId":"a","sinceQueryState":"q1","calculateTotal":true},"0"]`),
		`"added":[{"id":"n1","index":0},{"id":"n9","index":4}],"newQueryState":"q2","oldQueryState":"q1","removed":["n1"],"total":7`)
	expect(t, calls(t, srv, `["Node/queryChanges",{"accountId":"a","sinceQueryState":"q1","maxChanges":2},"0"]`), "tooManyChanges")
}

type files struct {
	mu   sync.Mutex
	m    map[string][]byte
	lazy bool // does not read to the end
	hide bool // returns no Seeker
}

func (f *files) Upload(_ context.Context, account jmap.ID, _ string, r io.Reader) (jmap.ID, error) {
	if f.lazy {
		r = io.LimitReader(r, 2)
	}
	b, err := io.ReadAll(r)
	if err != nil {
		return "", err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	id := jmap.ID(fmt.Sprint("b", len(f.m)))
	f.m[string(account)+"/"+string(id)] = b
	return id, nil
}

func (f *files) Download(ctx context.Context, account, blob jmap.ID) (io.ReadCloser, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, ok := f.m[string(account)+"/"+string(blob)]
	if !ok || jmap.UserFrom(ctx).Name != "kim" {
		return nil, jmap.ErrNotFound
	}
	if f.hide {
		return io.NopCloser(iotest.OneByteReader(bytes.NewReader(b))), nil
	}
	return struct {
		io.ReadSeeker
		io.Closer
	}{bytes.NewReader(b), io.NopCloser(nil)}, nil
}

func send(h http.Handler, method, target string, body io.Reader, headers ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, body)
	r.Header.Set("Authorization", "yes")
	for i := 0; i < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestBlobs(t *testing.T) {
	f := &files{m: map[string][]byte{}}
	srv := newServer(seed(), nil)
	srv.Blobs, srv.Limits.SizeUpload = f, 10
	w := send(srv, "POST", "/jmap/upload/a", strings.NewReader("hello"), "Content-Type", "text/plain")
	if want := `{"accountId":"a","blobId":"b0","type":"text/plain","size":5}`; w.Code != 200 || w.Body.String() != want {
		t.Errorf("got %d %s", w.Code, w.Body)
	}
	for _, x := range []struct {
		target string
		body   io.Reader
		code   int
	}{
		{"/jmap/upload/a", strings.NewReader("12345678901"), 413},
		{"/jmap/upload/a", iotest.ErrReader(errors.New("cut")), 400},
		{"/jmap/upload/ro", strings.NewReader("x"), 403},
		{"/jmap/upload/zz", strings.NewReader("x"), 404},
	} {
		if w := send(srv, "POST", x.target, x.body); w.Code != x.code || len(f.m) != 1 {
			t.Errorf("%s gives %d with %d files, expected %d", x.target, w.Code, len(f.m), x.code)
		}
	}
	f.lazy = true
	if w := send(srv, "POST", "/jmap/upload/a", strings.NewReader("12345")); w.Code != 500 {
		t.Errorf("a store that stops early gives %d", w.Code)
	}
	f.lazy = false

	w = send(srv, "GET", "/jmap/download/a/b0/caf%C3%A9%2F%22x%22%0A.html?type=text/html", nil)
	h := w.Header()
	if w.Code != 200 || w.Body.String() != "hello" || h.Get("Content-Type") != "text/html" || h.Get("X-Content-Type-Options") != "nosniff" ||
		!strings.HasPrefix(h.Get("Content-Disposition"), "attachment; ") || strings.ContainsAny(h.Get("Content-Disposition"), "\n") ||
		!strings.Contains(h.Get("Content-Security-Policy"), "sandbox") || !strings.Contains(h.Get("Cache-Control"), "immutable") {
		t.Errorf("got %d %v %s", w.Code, h, w.Body)
	}
	if w := send(srv, "GET", "/jmap/download/a/b0/x?type=nonsense", nil, "Range", "bytes=1-2"); w.Code != 206 || w.Body.String() != "el" || w.Header().Get("Content-Type") != "application/octet-stream" {
		t.Errorf("a range gives %d %q %v", w.Code, w.Body, w.Header())
	}
	for _, target := range []string{"/jmap/download/a/b9/x", "/jmap/download/ro/b0/x", "/jmap/download/zz/b0/x", "/jmap/download/a/b.0/x"} {
		if w := send(srv, "GET", target, nil); w.Code != 404 || w.Header().Get("Cache-Control") != "" {
			t.Errorf("%s gives %d %v", target, w.Code, w.Header())
		}
	}
	f.hide = true
	if w := send(srv, "GET", "/jmap/download/a/b0/", nil); w.Body.String() != "hello" {
		t.Errorf("without a seeker: %d %s", w.Code, w.Body)
	}

	expect(t, calls(t, srv, `["Blob/copy",{"fromAccountId":"a","accountId":"none","blobIds":["b0","zz"]},"0"]`),
		`"copied":{"b0":"b`, `"notCopied":{"zz":{"type":"notFound"}}`)
	expect(t, calls(t, srv, `["Blob/copy",{"fromAccountId":"zz","accountId":"a","blobIds":[]},"0"]`), "fromAccountNotFound")
	expect(t, calls(t, srv, `["Blob/copy",{"fromAccountId":"a","accountId":"ro","blobIds":[]},"0"]`), "accountReadOnly")
	expect(t, send(srv, "GET", "/.well-known/jmap", nil).Body.String(), `"maxSizeUpload":10`)
}

// events reads an event stream line by line.
func events(t *testing.T, base, query, lastID string) (next func() string, stop func()) {
	t.Helper()
	return eventsWith(t, http.DefaultClient, base, query, lastID)
}

func eventsWith(t *testing.T, client *http.Client, base, query, lastID string) (next func() string, stop func()) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	r, _ := http.NewRequestWithContext(ctx, "GET", base+"/jmap/events?"+query, nil)
	r.Header.Set("Authorization", "yes")
	if lastID != "" {
		r.Header.Set("Last-Event-ID", lastID)
	}
	res, err := client.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != 200 || res.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("got %d %v", res.StatusCode, res.Header)
	}
	lines := bufio.NewReader(res.Body)
	return func() string {
		var b strings.Builder
		for {
			line, err := lines.ReadString('\n')
			if err != nil {
				return b.String() + "END"
			}
			if line == "\n" {
				return b.String()
			}
			b.WriteString(line)
		}
	}, func() { cancel(); res.Body.Close() }
}

func TestEvents(t *testing.T) {
	srv := newServer(seed(), nil)
	signIn := srv.Authenticate
	srv.Authenticate = func(r *http.Request) (jmap.User, error) {
		// All accounts share one store here. With more than one, a change in
		// the middle of reading the states would arrive as two events.
		u, err := signIn(r)
		if err == nil {
			u.Accounts = u.Accounts[:1]
		}
		return u, err
	}
	srv.SetEventGap(time.Millisecond)
	ts := httptest.NewServer(srv)
	defer ts.Close()
	change := `["Node/set",{"accountId":"a","create":{"k":{"name":"x"}}},"0"]`

	next, stop := events(t, ts.URL, "types=*&closeafter=no&ping=0", "")
	srv.Changed("a") // nothing really changed, so no event
	calls(t, srv, change)
	first := next()
	expect(t, first, "event: state\nid: ", `data: {"@type":"StateChange","changed":{"a":{"Node":"s3"}`)
	calls(t, srv, change)
	second := next()
	expect(t, second, `"Node":"s4"`)
	stop()

	id := func(event string) string { return strings.TrimPrefix(strings.Split(event, "\n")[1], "id: ") }
	// Someone who missed an event gets it at once, and the connection ends.
	next, stop = events(t, ts.URL, "types=Node,Other&closeafter=state&ping=0", id(first))
	expect(t, next(), `"Node":"s4"`)
	if got := next(); got != "END" {
		t.Errorf("closeafter=state goes on with %q", got)
	}
	stop()

	// Someone who is up to date waits for the next one.
	next, stop = events(t, ts.URL, "types=*&closeafter=state&ping=0", id(second))
	calls(t, srv, change)
	expect(t, next(), `"Node":"s5"`)
	stop()

	next, stop = events(t, ts.URL, "types=Other&closeafter=no&ping=1", "")
	defer stop()
	calls(t, srv, change)
	if got := next(); got != "event: ping\ndata: {\"interval\":5}\n" {
		t.Errorf("expected a ping and not %q", got)
	}

	// A message reaches only connections of this user that want its type.
	all, stopAll := events(t, ts.URL, "types=*&closeafter=state&ping=0", "")
	defer stopAll()
	alarms, stopAlarms := events(t, ts.URL, "types=Alarm&closeafter=state&ping=0", "")
	defer stopAlarms()
	alarm := func(account jmap.ID, text string) jmap.Message {
		return jmap.Message{Account: account, Type: "Alarm", Event: "alarm", Data: map[string]string{"text": text}}
	}
	srv.Announce("someone else", alarm("a", "wrong user"))
	srv.Announce("kim", alarm("other", "wrong account"))
	srv.Announce("kim", alarm("a", "one"))
	srv.Announce("kim", alarm("a", "two")) // closeafter is only about states
	for _, next := range []func() string{all, alarms} {
		for _, text := range []string{"one", "two"} {
			if got := next(); got != "event: alarm\ndata: {\"text\":\""+text+"\"}\n" {
				t.Errorf("message %q", got)
			}
		}
	}
	srv.Close()
	if got := next(); got != "END" {
		t.Errorf("after Close: %q", got)
	}
	for _, q := range []string{"", "types=*", "types=*&closeafter=maybe&ping=0", "types=*&closeafter=no&ping=-1"} {
		if w := send(srv, "GET", "/jmap/events?"+q, nil); w.Code != 400 {
			t.Errorf("%q gives %d", q, w.Code)
		}
	}
}

// A deadline for one event must not end a connection that is quiet after it.
// Over HTTP/2 a deadline ends the stream even when nothing is being written.
func TestEventsStayOpen(t *testing.T) {
	for _, http2 := range []bool{false, true} {
		srv := newServer(seed(), nil)
		srv.SetEventGap(time.Millisecond)
		srv.SetEventTimeout(200 * time.Millisecond)
		ts := httptest.NewUnstartedServer(srv)
		ts.EnableHTTP2 = http2
		ts.Config.WriteTimeout = 200 * time.Millisecond
		ts.StartTLS()
		next, stop := eventsWith(t, ts.Client(), ts.URL, "types=*&closeafter=no&ping=0", "")
		for range 2 {
			time.Sleep(500 * time.Millisecond)
			calls(t, srv, `["Node/set",{"accountId":"a","create":{"k":{"name":"x"}}},"0"]`)
			if got := next(); !strings.HasPrefix(got, "event: state") {
				t.Errorf("HTTP/2 %v: %q", http2, got)
				break
			}
		}
		stop()
		srv.Close()
		ts.Close()
	}
}

func TestEventsEndWithTheRights(t *testing.T) {
	srv := newServer(seed(), nil)
	signIn := srv.Authenticate
	var mu sync.Mutex
	revoked := false
	srv.Authenticate = func(r *http.Request) (jmap.User, error) {
		mu.Lock()
		defer mu.Unlock()
		if revoked {
			return jmap.User{}, jmap.ErrUnauthenticated
		}
		return signIn(r)
	}
	ts := httptest.NewServer(srv)
	defer ts.Close()
	next, stop := events(t, ts.URL, "types=*&closeafter=no&ping=0", "")
	defer stop()
	mu.Lock()
	revoked = true
	mu.Unlock()
	srv.Changed("a")
	if got := next(); got != "END" {
		t.Errorf("a revoked user got %q", got)
	}
}

type subscriptions struct {
	mu sync.Mutex
	m  map[jmap.ID]jmap.Subscription
}

func (s *subscriptions) List(_ context.Context, user string) ([]jmap.Subscription, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []jmap.Subscription
	for _, id := range slices.Sorted(maps.Keys(s.m)) {
		if s.m[id].User == user {
			out = append(out, s.m[id])
		}
	}
	return out, nil
}
func (s *subscriptions) Add(_ context.Context, v jmap.Subscription) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[v.ID] = v
	return nil
}
func (s *subscriptions) Replace(ctx context.Context, v jmap.Subscription) error {
	s.mu.Lock()
	_, ok := s.m[v.ID]
	s.mu.Unlock()
	if !ok {
		return jmap.ErrNotFound
	}
	return s.Add(ctx, v)
}
func (s *subscriptions) Delete(_ context.Context, _ string, id jmap.ID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, id)
	return nil
}

type pushed struct {
	header http.Header
	body   []byte
}

func TestPush(t *testing.T) {
	var mu sync.Mutex
	var got []pushed
	status := 201
	service := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		got = append(got, pushed{r.Header, b})
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(status)
	}))
	defer service.Close()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	subs := &subscriptions{m: map[jmap.ID]jmap.Subscription{}}
	srv := newServer(seed(), nil)
	srv.Push = &jmap.Push{Store: subs, Key: key, PerUser: 4}
	srv.Push.SetPushClient(service.Client())
	credential := "phone"
	signIn := srv.Authenticate
	srv.Authenticate = func(r *http.Request) (jmap.User, error) {
		u, err := signIn(r)
		u.Credential = credential
		return u, err
	}
	expect(t, send(srv, "GET", "/.well-known/jmap", nil).Body.String(), `"urn:ietf:params:jmap:webpush-vapid":{"applicationServerKey":"B`)

	for _, x := range []struct{ object, want string }{
		{`{"url":"` + service.URL + `"}`, `"properties":["deviceClientId"]`},
		{`{"deviceClientId":"d","url":"http://example.com"}`, `"properties":["url"]`},
		{`{"deviceClientId":"d","url":"https://user:pw@example.com"}`, `"properties":["url"]`},
		{`{"deviceClientId":"d","url":"` + service.URL + `","verificationCode":"x"}`, `"properties":["verificationCode"]`},
		{`{"deviceClientId":"d","url":"` + service.URL + `","expires":"2020-01-01T00:00:00Z"}`, `"properties":["expires"]`},
		{`{"deviceClientId":"d","url":"` + service.URL + `","expires":"2030-01-01T00:00:00+01:00"}`, `"properties":["expires"]`},
		{`{"deviceClientId":"d","url":"` + service.URL + `","keys":{"p256dh":"AAAA","auth":"AAAA"}}`, `"properties":["keys"]`},
	} {
		expect(t, calls(t, srv, `["PushSubscription/set",{"create":{"k":`+x.object+`}},"0"]`), x.want)
	}
	if len(got) != 0 || len(subs.m) != 0 {
		t.Fatalf("a refused subscription sent %d messages and stored %d", len(got), len(subs.m))
	}

	out := calls(t, srv, `["PushSubscription/set",{"create":{"k":{"deviceClientId":"d","url":"`+service.URL+`/secret","types":["Node"],"expires":"2099-01-01T00:00:00Z"}}},"0"]`)
	expect(t, out, `"created":{"k":{"expires":"20`, `"notCreated":null`)
	if strings.Contains(out, "accountId") || strings.Contains(out, "State") || strings.Contains(out, "2099") {
		t.Errorf("got %s", out)
	}
	var verify struct {
		Type string  `json:"@type"`
		ID   jmap.ID `json:"pushSubscriptionId"`
		Code string  `json:"verificationCode"`
	}
	if err := json.Unmarshal(got[0].body, &verify); err != nil || verify.Type != "PushVerification" || len(verify.Code) != 64 {
		t.Fatalf("got %s, %v", got[0].body, err)
	}
	if h := got[0].header; h.Get("TTL") == "" || !strings.HasPrefix(h.Get("Authorization"), "vapid t=") || h.Get("Content-Type") != "application/json" {
		t.Errorf("headers %v", h)
	}
	if strings.Contains(out, verify.Code) {
		t.Error("the response contains the code")
	}

	user := jmap.User{Name: "kim", Credential: "phone", Accounts: []jmap.Account{{ID: "a"}}}
	id := verify.ID
	if err := srv.Deliver(t.Context(), user, subs.m[id], "a"); err != nil || len(got) != 1 {
		t.Fatalf("an unverified address got a message: %v", err)
	}
	set := func(patch string) string {
		return calls(t, srv, `["PushSubscription/set",{"update":{"`+string(id)+`":`+patch+`}},"0"]`)
	}
	expect(t, set(`{"verificationCode":"wrong"}`), `"properties":["verificationCode"]`)
	expect(t, set(`{"url":"https://example.com"}`), `"properties":["url"]`)
	expect(t, set(`{"verificationCode":"`+verify.Code+`"}`), `"updated":{"`+string(id)+`":null}`)
	expect(t, set(`{"expires":"2099-01-01T00:00:00Z"}`), `"updated":{"`+string(id)+`":{"expires":"20`)

	if v := subs.m[id]; !v.Verified || !slices.Equal(v.Types, []string{"Node"}) || v.Code != verify.Code {
		t.Errorf("stored %+v", v)
	}
	if err := srv.Deliver(t.Context(), user, subs.m[id], "a", "other"); err != nil {
		t.Fatal(err)
	}
	if want := `{"@type":"StateChange","changed":{"a":{"Node":"s2"}}}`; string(got[1].body) != want {
		t.Errorf("got %s", got[1].body)
	}
	other := subs.m[id]
	other.Types = []string{"Node", "Alarm"}
	if len(got) != 2 {
		t.Fatalf("%d messages", len(got))
	}
	for _, x := range []struct {
		sub     jmap.Subscription
		account jmap.ID
	}{{other, "a"}, {other, "other"}, {subs.m[id], "a"}} { // only the first may arrive
		if err := srv.DeliverMessage(t.Context(), user, x.sub, jmap.Message{Account: x.account, Type: "Alarm", Data: map[string]string{"text": "wake up"}}); err != nil {
			t.Fatal(err)
		}
	}
	if len(got) != 3 || string(got[2].body) != `{"text":"wake up"}` {
		t.Errorf("got %d messages, the last is %s", len(got), got[len(got)-1].body)
	}
	status = 429
	err = srv.Deliver(t.Context(), user, subs.m[id], "a")
	if e, ok := errors.AsType[*jmap.PushError](err); !ok || e.Status != 429 || e.RetryAfter != 7*time.Second || e.Gone() {
		t.Errorf("got %v", err)
	}
	status = 410
	if e, ok := errors.AsType[*jmap.PushError](srv.Deliver(t.Context(), user, subs.m[id], "a")); !ok || !e.Gone() {
		t.Error("410 must mean gone")
	}
	status = 201

	get := calls(t, srv, `["PushSubscription/get",{"ids":null},"0"],["PushSubscription/get",{"properties":["url"]},"1"]`)
	expect(t, get, `"deviceClientId":"d"`, `"verificationCode":"`+verify.Code, `"notFound":[]`, `["error",{"type":"forbidden"},"1"]`)
	if strings.Contains(get, "secret") || strings.Contains(get, "keys") || strings.Contains(get, "state") {
		t.Errorf("got %s", get)
	}

	// Another credential of the same person sees nothing of it.
	credential = "laptop"
	expect(t, calls(t, srv, `["PushSubscription/get",{"ids":["`+string(id)+`"]},"0"]`), `"list":[],"notFound":["`+string(id)+`"]`)
	expect(t, set(`{"types":null}`), "notFound")
	expect(t, calls(t, srv, `["PushSubscription/set",{"destroy":["`+string(id)+`"]},"0"]`), "notFound")
	credential = "phone"

	// With keys the body is encrypted.
	n := len(got)
	expect(t, calls(t, srv, `["PushSubscription/set",{"create":{"e":{"deviceClientId":"e","url":"`+service.URL+`","keys":{
		"p256dh":"BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4","auth":"BTBZMqHH6r4Tts7J_aSIgg"}}}},"0"]`), `"notCreated":null`)
	if m := got[n]; m.header.Get("Content-Encoding") != "aes128gcm" || bytes.Contains(m.body, []byte("Verification")) {
		t.Errorf("the message is not encrypted: %v %q", m.header, m.body)
	}

	// An address that does not answer is refused, and creating is limited.
	status = 500
	create := `["PushSubscription/set",{"create":{"k":{"deviceClientId":"d","url":"` + service.URL + `"}}},"0"]`
	expect(t, calls(t, srv, create), `"properties":["url"]`)
	expect(t, calls(t, srv, create), `"properties":["url"]`)
	expect(t, calls(t, srv, create), `"type":"rateLimit"`)
	if len(subs.m) != 2 {
		t.Errorf("%d subscriptions are left, expected 2", len(subs.m))
	}
	expect(t, calls(t, srv, `["PushSubscription/set",{"destroy":["`+string(id)+`"]},"0"]`), `"destroyed":["`+string(id)+`"]`)

	// After a new server key the old subscriptions are useless.
	for id, s := range subs.m {
		s.ServerKey = "old"
		subs.m[id] = s
	}
	expect(t, calls(t, srv, `["PushSubscription/get",{},"0"]`), `"list":[]`)
	if len(subs.m) != 0 {
		t.Error("the subscription of the old key was not deleted")
	}
}
