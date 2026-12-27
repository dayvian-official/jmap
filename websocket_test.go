package jmap_test

import (
	"bufio"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dayvian-official/jmap"
)

// wsClient is a small client that can also break the rules.
type wsClient struct {
	*testing.T
	conn net.Conn
	in   *bufio.Reader
}

func dial(t *testing.T, ts *httptest.Server, headers ...string) (*wsClient, *http.Response) {
	t.Helper()
	conn, err := net.Dial("tcp", ts.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	r, _ := http.NewRequest("GET", ts.URL+"/jmap/ws", nil)
	for _, h := range append([]string{"Authorization: yes", "Connection: keep-alive, Upgrade", "Upgrade: websocket", "Sec-WebSocket-Version: 13", "Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==", "Sec-WebSocket-Protocol: other, jmap"}, headers...) {
		name, value, _ := strings.Cut(h, ": ")
		if value == "" {
			r.Header.Del(name)
		} else {
			r.Header.Set(name, value)
		}
	}
	if err := r.Write(conn); err != nil {
		t.Fatal(err)
	}
	in := bufio.NewReader(conn)
	res, err := http.ReadResponse(in, r)
	if err != nil {
		t.Fatal(err)
	}
	return &wsClient{t, conn, in}, res
}

func (c *wsClient) frame(first byte, content string) {
	c.Helper()
	head := []byte{first}
	switch n := len(content); {
	case n < 126:
		head = append(head, 0x80|byte(n))
	case n < 1<<16:
		head = binary.BigEndian.AppendUint16(append(head, 0x80|126), uint16(n))
	default:
		head = binary.BigEndian.AppendUint64(append(head, 0x80|127), uint64(n))
	}
	head = append(head, 1, 2, 3, 4)
	b := []byte(content)
	for i := range b {
		b[i] ^= byte(i&3) + 1
	}
	_, _ = c.conn.Write(append(head, b...)) // the server may have closed it
}

func (c *wsClient) text(s string) { c.Helper(); c.frame(0x81, s) }

// next returns the next frame as its kind and content.
func (c *wsClient) next() string {
	c.Helper()
	var head [10]byte
	if _, err := io.ReadFull(c.in, head[:2]); err != nil {
		return "END"
	}
	size := int(head[1])
	switch size {
	case 126:
		_, _ = io.ReadFull(c.in, head[:2])
		size = int(binary.BigEndian.Uint16(head[:2]))
		head[0] = 0x81
	case 127:
		_, _ = io.ReadFull(c.in, head[:8])
		size = int(binary.BigEndian.Uint64(head[:8]))
		head[0] = 0x81
	}
	content := make([]byte, size)
	if _, err := io.ReadFull(c.in, content); err != nil {
		return "END"
	}
	switch head[0] {
	case 0x81:
		return string(content)
	case 0x88:
		return fmt.Sprint("close ", binary.BigEndian.Uint16(content))
	case 0x89:
		return "ping " + string(content)
	case 0x8a:
		return "pong " + string(content)
	}
	return fmt.Sprintf("frame %x %s", head[0], content)
}

func (c *wsClient) want(texts ...string) string {
	c.Helper()
	got := c.next()
	for _, text := range texts {
		if !strings.Contains(got, text) {
			c.Errorf("want %s in %.300s", text, got)
		}
	}
	return got
}

func wsServer(t *testing.T, change func(*jmap.Server)) (*jmap.Server, *httptest.Server) {
	srv := newServer(seed(), nil)
	srv.WebSocket = &jmap.WebSocket{Origins: []string{"https://mail.test"}}
	if change != nil {
		change(srv)
	}
	srv.SetEventGap(time.Millisecond)
	ts := httptest.NewUnstartedServer(srv)
	ts.Config.ReadTimeout, ts.Config.WriteTimeout = 300*time.Millisecond, 300*time.Millisecond
	ts.Start()
	t.Cleanup(func() { srv.Close(); ts.Close() })
	return srv, ts
}

const socketEcho = `{"@type":"Request","id":"R1","using":["urn:ietf:params:jmap:core"],"methodCalls":[["Core/echo",{"hello":true},"b3ff"]]}`

func TestWebSocket(t *testing.T) {
	srv, ts := wsServer(t, nil)
	expect(t, send(srv, "GET", "/.well-known/jmap", nil).Body.String(), `"urn:ietf:params:jmap:websocket":{"supportsPush":true,"url":"wss://jmap.test/jmap/ws"}`)
	c, res := dial(t, ts, "Origin: https://jmap.test")
	if res.StatusCode != 101 || res.Header.Get("Sec-WebSocket-Accept") != "s3pPLMBiTxaQ9kYGzzhZRbK+xOo=" || res.Header.Get("Sec-WebSocket-Protocol") != "jmap" {
		t.Fatalf("got %d %v", res.StatusCode, res.Header)
	}

	// The example of RFC 8887, section 4.4.
	c.text(socketEcho)
	c.want(`{"@type":"Response"`, `"methodResponses":[["Core/echo",{"hello":true},"b3ff"]]`, `"requestId":"R1"`, `"sessionState":"`)
	c.text("The quick brown fox jumps\n over the lazy dog.")
	c.want(`"@type":"RequestError"`, `"requestId":null`, `"type":"urn:ietf:params:jmap:error:notJSON"`, `"status":400`)

	time.Sleep(400 * time.Millisecond) // the deadlines of a normal request are over
	c.frame(0x01, socketEcho[:10])     // in pieces, with a ping in between
	c.frame(0x89, "hi")
	c.frame(0x00, socketEcho[10:20])
	c.frame(0x80, socketEcho[20:])
	c.want("pong hi")
	c.want(`"requestId":"R1"`)
	c.text(strings.Replace(socketEcho, "true", `"`+strings.Repeat("x", 70_000)+`"`, 1))
	if got := c.want(`"requestId":"R1"`); len(got) < 70_000 {
		t.Errorf("a long answer has %d bytes", len(got))
	}
	c.frame(0x8a, "a pong that nobody asked for")
	for message, want := range map[string]string{
		`{"@type":"Request","id":"x","using":["urn:nothing"],"methodCalls":[]}`: `"requestId":"x","type":"urn:ietf:params:jmap:error:unknownCapability","status":400`,
		`{"@type":"Request","id":"y"}`:                                          `"requestId":"y","type":"urn:ietf:params:jmap:error:notRequest","status":400`,
		`{"@type":"Other"}`:                                                     "error:notRequest",
		`{"@type":5}`:                                                           "error:notRequest",
		`[]`:                                                                    "error:notRequest",
		"\xff":                                                                  "error:notJSON",
	} {
		c.text(message)
		c.want(want)
	}
	c.frame(0x88, "\x03\xe8")
	c.want("close 1000")
	if got := c.next(); got != "END" {
		t.Errorf("after closing: %s", got)
	}
}

func TestWebSocketRefuses(t *testing.T) {
	srv, ts := wsServer(t, func(srv *jmap.Server) { srv.Limits.ConcurrentEvents = 100 })
	for header, want := range map[string]int{
		"Authorization: ":           401,
		"Upgrade: ":                 426,
		"Connection: close":         426,
		"Sec-WebSocket-Version: 8":  426,
		"Sec-WebSocket-Key: short":  400,
		"Sec-WebSocket-Protocol: ":  400,
		"Origin: https://evil.test": 403,
		"Origin: http://jmap.test":  403,
		"Origin: null":              403,
		"Origin: https://mail.test": 101,
		"Origin: https://MAIL.test": 101,
	} {
		if _, res := dial(t, ts, header); res.StatusCode != want {
			t.Errorf("%s gives %d, want %d", header, res.StatusCode, want)
		}
	}
	for what, x := range map[string]struct {
		send func(*wsClient)
		want string
	}{
		"binary":              {func(c *wsClient) { c.frame(0x82, "{}") }, "close 1003"},
		"reserved bit":        {func(c *wsClient) { c.frame(0xc1, "{}") }, "close 1002"},
		"unknown kind":        {func(c *wsClient) { c.frame(0x83, "{}") }, "close 1002"},
		"nothing to continue": {func(c *wsClient) { c.frame(0x80, "{}") }, "close 1002"},
		"not finished":        {func(c *wsClient) { c.frame(0x01, "{"); c.frame(0x81, "{}") }, "close 1002"},
		"long ping":           {func(c *wsClient) { c.frame(0x89, strings.Repeat("a", 126)) }, "close 1002"},
		"ping in pieces":      {func(c *wsClient) { c.frame(0x09, "") }, "close 1002"},
		"no mask":             {func(c *wsClient) { _, _ = c.conn.Write([]byte{0x81, 2, '{', '}'}) }, "close 1002"},
	} {
		c, _ := dial(t, ts)
		x.send(c)
		if got := c.next(); got != x.want {
			t.Errorf("%s: got %q, want %q", what, got, x.want)
		}
	}
	// Too large, in one frame and in several.
	for _, frames := range []int{1, 4} {
		c, _ := dial(t, ts)
		for i := range frames {
			first := byte(0)
			if i == 0 {
				first = 1
			}
			c.frame(first, strings.Repeat("a", 100_001/frames+1))
		}
		c.want(`"limit":"maxSizeRequest"`)
		c.want("close 1009")
	}
	c, _ := dial(t, ts)
	_, _ = c.conn.Write([]byte{0x81, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}) // the size is negative as a signed number
	c.want(`"limit":"maxSizeRequest"`)

	// A server without it does not have the address.
	plain := newServer(seed(), nil)
	if w := send(plain, "GET", "/jmap/ws", nil); w.Code != 404 {
		t.Errorf("got %d", w.Code)
	}
	if w := send(srv, "GET", "/jmap/ws", nil); w.Code != 426 {
		t.Errorf("got %d", w.Code)
	}
}

func TestWebSocketPush(t *testing.T) {
	srv, ts := wsServer(t, nil)
	change := `["Node/set",{"accountId":"a","create":{"k":{"name":"x"}}},"0"]`
	c, _ := dial(t, ts)
	calls(t, srv, change) // nobody asked yet
	sync := func() {      // the server has done everything before this
		t.Helper()
		c.text(socketEcho)
		c.want("Core/echo")
	}
	c.text(`{"@type":"WebSocketPushEnable","dataTypes":["Node"]}`)
	sync()
	time.Sleep(50 * time.Millisecond)
	calls(t, srv, change)
	first := c.want(`{"@type":"StateChange","changed":{"a":{"Node":"s4"}`, `"pushState":"`)
	state := between(first, `"pushState":"`, `"`)
	srv.Announce("kim", jmap.Message{Account: "a", Type: "Alarm", Data: map[string]string{"@type": "Alarm"}}) // not asked for
	c.text(`{"@type":"WebSocketPushDisable"}`)
	sync()
	calls(t, srv, change)
	sync()

	// Someone who missed a change gets it at once, and with the same state nothing.
	c.text(`{"@type":"WebSocketPushEnable","dataTypes":null,"pushState":"` + state + `"}`)
	latest := c.want(`"Node":"s5"`)
	c.text(`{"@type":"WebSocketPushEnable","dataTypes":null,"pushState":"` + between(latest, `"pushState":"`, `"`) + `"}`)
	sync()
	time.Sleep(50 * time.Millisecond)
	srv.Announce("kim", jmap.Message{Account: "a", Type: "Alarm", Data: map[string]string{"@type": "Alarm"}})
	c.want(`{"@type":"Alarm"}`)

	srv.Close()
	c.want("close 1001")
}

func between(s, from, to string) string {
	_, s, _ = strings.Cut(s, from)
	s, _, _ = strings.Cut(s, to)
	return s
}

func TestWebSocketLimits(t *testing.T) {
	var revoked atomic.Bool
	hold := make(chan struct{})
	var once sync.Once
	defer once.Do(func() { close(hold) })
	_, ts := wsServer(t, func(srv *jmap.Server) {
		signIn := srv.Authenticate
		srv.Authenticate = func(r *http.Request) (jmap.User, error) {
			if revoked.Load() {
				return jmap.User{}, jmap.ErrUnauthenticated
			}
			return signIn(r)
		}
		srv.Limits.ConcurrentRequests, srv.Limits.ConcurrentEvents = 2, 2
		srv.WebSocket.SetIdle(100 * time.Millisecond)
		srv.Handle(using, "Node/wait", func(ctx context.Context, _ *jmap.Call) (any, error) {
			select {
			case <-hold:
			case <-ctx.Done():
				t.Error("the request ended too early")
			}
			return struct{}{}, nil
		})
	})
	c, _ := dial(t, ts)
	c.want("ping ") // it says nothing
	c.frame(0x8a, "")
	wait := `{"@type":"Request","id":"%d","using":["` + using + `"],"methodCalls":[["Node/wait",{},"0"]]}`
	// Pings can come at any time from here.
	want := func(texts ...string) {
		t.Helper()
		got := c.next()
		for ; strings.HasPrefix(got, "ping "); got = c.next() {
			c.frame(0x8a, "")
		}
		expect(t, got, texts...)
	}
	c.text(fmt.Sprintf(wait, 1))
	c.text(fmt.Sprintf(wait, 2))
	c.text(fmt.Sprintf(wait, 3))
	want(`"limit":"maxConcurrentRequests"`, `"requestId":"3"`)
	once.Do(func() { close(hold) })
	want("Node/wait")
	want("Node/wait")

	go func() { // the first connection stays alive
		for range 30 {
			c.frame(0x8a, "")
			time.Sleep(50 * time.Millisecond)
		}
	}()
	second, _ := dial(t, ts)
	if _, res := dial(t, ts); res.StatusCode != 429 {
		t.Errorf("a third connection gives %d", res.StatusCode)
	}
	second.want("ping ")
	second.want("END") // it does not answer

	revoked.Store(true)
	c.text(socketEcho)
	for got := c.next(); got != "close 1008"; got = c.next() {
		if got != "ping " {
			t.Fatalf("someone who signed out got %s", got)
		}
	}
}

// FuzzWebSocket sends anything after a correct start. The server must not crash
// or keep the connection.
func FuzzWebSocket(f *testing.F) {
	f.Add([]byte{0x81, 0x82, 0, 0, 0, 0, '{', '}'})
	f.Add([]byte{0x01, 0x80, 0, 0, 0, 0, 0x80, 0xfe, 0, 1, 0, 0, 0, 0, '1', 0x88, 0x80, 0, 0, 0, 0})
	srv := newServer(seed(), nil)
	srv.WebSocket = &jmap.WebSocket{}
	srv.Limits.ConcurrentEvents = 1000
	srv.OnError = func(_ *http.Request, _ string, err error) { panic(err) }
	ts := httptest.NewServer(srv)
	f.Cleanup(ts.Close)
	f.Fuzz(func(t *testing.T, b []byte) {
		c, _ := dial(t, ts)
		_, _ = c.conn.Write(b)
		_ = c.conn.(*net.TCPConn).CloseWrite()
		if _, err := io.Copy(io.Discard, c.in); err != nil && strings.Contains(err.Error(), "timeout") {
			t.Error("the connection stays open")
		}
	})
}
