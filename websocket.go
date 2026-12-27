package jmap

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

// WebSocketCapability is the capability of RFC 8887.
const WebSocketCapability = "urn:ietf:params:jmap:websocket"

// WebSocket sets up JMAP over a WebSocket (RFC 8887). The address is /jmap/ws,
// and a proxy in front of the server has to pass the headers Upgrade and
// Connection on. It works over HTTP/1.1, which clients choose by themselves.
//
// [Server.Authenticate] gets the request that opened the connection again for
// every message, so that it notices when someone signs out.
type WebSocket struct {
	// Origins are other websites that may connect, such as
	// "https://mail.example.com". The website of the server itself always may.
	// A browser sends cookies along for every website, so without this check
	// any page could read the data of a visitor. Programs that are not a
	// browser do not say where they come from, and always may.
	Origins []string

	idle time.Duration // before a client that says nothing gets a ping
}

func (o *WebSocket) start(s *Server) {
	if o.idle == 0 {
		o.idle = time.Minute
	}
	s.route("GET /jmap/ws", s.serveWebSocket)
	s.caps[WebSocketCapability] = capability{server: map[string]any{
		"url": "ws" + strings.TrimPrefix(s.URL, "http") + "/jmap/ws", "supportsPush": true,
	}}
}

func (o *WebSocket) allows(s *Server, origin string) bool {
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false // such as "null", from a page without a website
	}
	return slices.ContainsFunc(append([]string{s.URL}, o.Origins...), func(allowed string) bool { return strings.EqualFold(allowed, origin) })
}

// hasToken looks for a word in a header with a list.
func hasToken(h http.Header, name, token string) bool {
	for _, line := range h.Values(name) {
		for word := range strings.SplitSeq(line, ",") {
			if strings.EqualFold(strings.TrimSpace(word), token) {
				return true
			}
		}
	}
	return false
}

func (s *Server) serveWebSocket(w http.ResponseWriter, r *http.Request, u User) {
	refuse := func(status int, detail string) { problem(w, status, "about:blank", "", detail) }
	key, err := base64.StdEncoding.DecodeString(r.Header.Get("Sec-WebSocket-Key"))
	switch {
	case !hasToken(r.Header, "Connection", "upgrade") || !hasToken(r.Header, "Upgrade", "websocket"):
		w.Header().Set("Upgrade", "websocket")
		refuse(http.StatusUpgradeRequired, "This address is only for a WebSocket.")
		return
	case r.Header.Get("Sec-WebSocket-Version") != "13":
		w.Header().Set("Sec-WebSocket-Version", "13")
		refuse(http.StatusUpgradeRequired, "Use version 13 of the WebSocket protocol.")
		return
	case err != nil || len(key) != 16:
		refuse(http.StatusBadRequest, "The Sec-WebSocket-Key is wrong.")
		return
	case !hasToken(r.Header, "Sec-WebSocket-Protocol", "jmap"):
		refuse(http.StatusBadRequest, "Ask for the subprotocol jmap.")
		return
	case !s.WebSocket.allows(s, r.Header.Get("Origin")):
		refuse(http.StatusForbidden, "This website may not connect.")
		return
	}
	leave := s.enter("events", u.Name, s.limits.ConcurrentEvents)
	if leave == nil {
		refuse(http.StatusTooManyRequests, "Too many open connections.")
		return
	}
	defer leave()
	conn, buffer, err := http.NewResponseController(w).Hijack()
	if err != nil {
		s.report(r, "websocket", err)
		refuse(http.StatusNotImplemented, "The server cannot open a WebSocket here.")
		return
	}
	defer conn.Close()
	// The server may have set deadlines for a normal request.
	_ = conn.SetDeadline(time.Time{})

	// The reader of net/http ends the request when a deadline passes, so only
	// take what it has already read.
	early, _ := buffer.Reader.Peek(buffer.Reader.Buffered())
	in := bufio.NewReader(io.MultiReader(bytes.NewReader(bytes.Clone(early)), conn))

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	ws := &socket{s: s, r: r.WithContext(ctx), user: u, conn: conn, in: in, cancel: cancel, enable: make(chan *pushEnable)}
	accept := sha1.Sum([]byte(r.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	if ws.write([]byte("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Protocol: jmap\r\nSec-WebSocket-Accept: "+
		base64.StdEncoding.EncodeToString(accept[:])+"\r\n\r\n")) != nil {
		return
	}
	var running sync.WaitGroup
	defer running.Wait() // after cancel and Close, which end them
	defer conn.Close()
	defer func() {
		// Closing with something unread would throw away our last words.
		cancel()
		_ = conn.SetReadDeadline(time.Now().Add(time.Second))
		_, _ = io.CopyN(io.Discard, conn, int64(s.limits.SizeRequest))
	}()
	running.Go(ws.push)
	running.Go(func() {
		select {
		case <-ctx.Done():
		case <-s.closed:
			ws.close(closeAway)
		}
	})
	ws.listen(&running)
}

// Codes for closing a connection (RFC 6455, section 7.4.1).
const (
	closeNormal      = 1000
	closeAway        = 1001
	closeProtocol    = 1002
	closeUnsupported = 1003
	closePolicy      = 1008
	closeTooBig      = 1009
	closeError       = 1011
)

const (
	frameText   = 1
	frameBinary = 2
	frameClose  = 8
	framePing   = 9
	framePong   = 10
)

// socket is one open connection.
type socket struct {
	s      *Server
	r      *http.Request
	user   User // who opened it
	conn   net.Conn
	in     *bufio.Reader
	cancel context.CancelFunc
	enable chan *pushEnable

	mu     sync.Mutex // for writing
	closed bool
}

type pushEnable struct {
	types map[string]bool // nil for all
	since string          // state that the client knows, or empty
	off   bool
}

// write sends everything, as long as the client keeps reading.
func (c *socket) write(b []byte) error {
	for len(b) > 0 {
		n := min(len(b), 1<<16)
		_ = c.conn.SetWriteDeadline(time.Now().Add(c.s.eventTimeout))
		if _, err := c.conn.Write(b[:n]); err != nil {
			c.stop()
			return err
		}
		b = b[n:]
	}
	return nil
}

// stop ends everything that belongs to the connection.
func (c *socket) stop() {
	c.cancel()
	_ = c.conn.SetReadDeadline(time.Now())
}

// wait sets how long the client has for what comes next.
func (c *socket) wait(d time.Duration) error {
	_ = c.conn.SetReadDeadline(time.Now().Add(d))
	return c.r.Context().Err() // looked up last, because stop can come in between
}

func (c *socket) frame(kind byte, content []byte) {
	head := []byte{0x80 | kind}
	switch n := len(content); {
	case n < 126:
		head = append(head, byte(n))
	case n < 1<<16:
		head = binary.BigEndian.AppendUint16(append(head, 126), uint16(n))
	default:
		head = binary.BigEndian.AppendUint64(append(head, 127), uint64(n))
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	if kind == frameClose {
		c.closed = true
	}
	if len(content) < 1<<12 {
		_ = c.write(append(head, content...))
	} else if c.write(head) == nil {
		_ = c.write(content)
	}
}

// close says goodbye and ends the connection.
func (c *socket) close(code int) {
	c.frame(frameClose, binary.BigEndian.AppendUint16(nil, uint16(code)))
	c.stop()
}

func (c *socket) send(v any) {
	b, err := json.Marshal(v, json.Deterministic(true))
	if err != nil {
		c.s.report(c.r, "websocket", err)
		c.close(closeError)
		return
	}
	c.frame(frameText, b)
}

// socketError ends a connection with a code.
type socketError int

func (e socketError) Error() string {
	return fmt.Sprint("jmap: the client broke the rules, code ", int(e))
}

// next reads one frame (RFC 6455, section 5.2).
func (c *socket) next(limit int) (kind byte, final bool, content []byte, err error) {
	var head [8]byte
	if _, err := io.ReadFull(c.in, head[:2]); err != nil {
		return 0, false, nil, err
	}
	kind, final = head[0]&15, head[0]&0x80 != 0
	size := uint64(head[1] & 127)
	control := kind >= frameClose
	if head[0]&0x70 != 0 || head[1]&0x80 == 0 || control && (!final || size > 125) {
		return 0, false, nil, socketError(closeProtocol)
	}
	switch size {
	case 126:
		if _, err := io.ReadFull(c.in, head[:2]); err != nil {
			return 0, false, nil, err
		}
		size = uint64(binary.BigEndian.Uint16(head[:2]))
	case 127:
		if _, err := io.ReadFull(c.in, head[:8]); err != nil {
			return 0, false, nil, err
		}
		size = binary.BigEndian.Uint64(head[:8])
	}
	if !control && size > uint64(limit) {
		return kind, final, nil, socketError(closeTooBig)
	}
	var mask [4]byte
	if _, err := io.ReadFull(c.in, mask[:]); err != nil {
		return 0, false, nil, err
	}
	// Reading in steps does not take memory for what never comes, and gives a
	// slow client more time.
	for left := int(size); left > 0; {
		n := min(left, 1<<16)
		content = append(content, make([]byte, n)...)
		if err := c.wait(time.Minute); err != nil {
			return 0, false, nil, err
		}
		if _, err := io.ReadFull(c.in, content[len(content)-n:]); err != nil {
			return 0, false, nil, err
		}
		left -= n
	}
	for i := range content {
		content[i] ^= mask[i&3]
	}
	return kind, final, content, nil
}

// listen reads until the connection ends.
func (c *socket) listen(running *sync.WaitGroup) {
	var message []byte
	started := false // a message in several frames
	pinged := false
	for {
		if c.wait(c.s.WebSocket.idle) != nil {
			return
		}
		if _, err := c.in.Peek(1); err != nil {
			if e, ok := errors.AsType[net.Error](err); ok && e.Timeout() && !pinged && c.r.Context().Err() == nil {
				pinged = true
				c.frame(framePing, nil)
				continue
			}
			return
		}
		pinged = false
		if c.wait(time.Minute) != nil {
			return
		}
		kind, final, content, err := c.next(c.s.limits.SizeRequest - len(message))
		if code, ok := errors.AsType[socketError](err); ok {
			if code == closeTooBig {
				c.send(socketProblem{"RequestError", nil, requestProblem{requestError + "limit", http.StatusBadRequest, "maxSizeRequest", "The request is too large."}})
			}
			c.close(int(code))
			return
		} else if err != nil {
			return
		}
		switch {
		case kind == frameClose:
			c.close(closeNormal)
			return
		case kind == framePing:
			c.frame(framePong, content)
			continue
		case kind == framePong:
			continue
		case kind == frameBinary:
			c.close(closeUnsupported)
			return
		case kind > frameBinary || (kind == 0) != started:
			c.close(closeProtocol)
			return
		}
		message, started = append(message, content...), !final
		if final {
			c.receive(message, running)
			message = nil
		}
	}
}

type socketProblem struct {
	Type      string         `json:"@type"`
	RequestID *string        `json:"requestId"`
	Problem   requestProblem `json:",embed"`
}

// receive starts what a message asks for.
func (c *socket) receive(message []byte, running *sync.WaitGroup) {
	var in struct {
		Type      string   `json:"@type"`
		ID        *string  `json:"id"`
		DataTypes []string `json:"dataTypes"`
		PushState *string  `json:"pushState"`
	}
	refuse := func(typ, limit, detail string) {
		c.send(socketProblem{"RequestError", in.ID, requestProblem{requestError + typ, http.StatusBadRequest, limit, detail}})
	}
	if err := json.Unmarshal(message, &in); err != nil {
		if _, ok := errors.AsType[*json.SemanticError](err); ok {
			refuse("notRequest", "", "The message is not an object with the right properties.")
		} else {
			refuse("notJSON", "", "The message is not valid I-JSON.")
		}
		return
	}
	switch in.Type {
	case "WebSocketPushDisable":
		c.toggle(&pushEnable{off: true})
	case "WebSocketPushEnable":
		p := &pushEnable{}
		if in.DataTypes != nil {
			p.types = map[string]bool{}
			for _, name := range in.DataTypes {
				p.types[name] = true
			}
		}
		if in.PushState != nil {
			p.since = *in.PushState
		}
		c.toggle(p)
	case "Request":
		leave := c.s.enter("api", c.user.Name, c.s.limits.ConcurrentRequests)
		if leave == nil {
			refuse("limit", "maxConcurrentRequests", "Too many requests at the same time.")
			return
		}
		running.Go(func() {
			defer leave()
			defer c.recover()
			u, ok := c.signIn()
			if !ok {
				return
			}
			answer, wrong := c.s.answer(c.r, u, message)
			if wrong != nil {
				c.send(socketProblem{"RequestError", in.ID, *wrong})
			} else if answer != nil {
				answer.Type, answer.RequestID = "Response", in.ID
				c.send(answer)
			}
		})
	default:
		refuse("notRequest", "", "The @type must be Request, WebSocketPushEnable or WebSocketPushDisable.")
	}
}

// recover ends the connection instead of the whole program.
func (c *socket) recover() {
	if p := recover(); p != nil {
		if p != http.ErrAbortHandler {
			c.s.report(c.r, "websocket", fmt.Errorf("panic: %v", p))
		}
		c.close(closeError)
	}
}

// signIn checks whether this is still the same person.
func (c *socket) signIn() (User, bool) {
	u, err := c.s.Authenticate(c.r.WithContext(c.r.Context())) // a copy, which it may change
	if err == nil && u.Name == c.user.Name {
		return u, true
	}
	if c.r.Context().Err() == nil {
		if err != nil && !errors.Is(err, ErrUnauthenticated) {
			c.s.report(c.r, "websocket", err)
			c.close(closeError)
		} else {
			c.close(closePolicy)
		}
	}
	return User{}, false
}

func (c *socket) toggle(p *pushEnable) {
	select {
	case c.enable <- p:
	case <-c.r.Context().Done():
	}
}

// push tells the client what changed, from when it asks for that.
func (c *socket) push() {
	defer c.recover()
	ctx := c.r.Context()
	var l *listener
	var known states
	stop := func() {
		if l != nil {
			c.s.mu.Lock()
			defer c.s.mu.Unlock()
			delete(c.s.listeners, l)
			l = nil
		}
	}
	defer stop()
	check := time.NewTicker(signInAgain)
	defer check.Stop()
	var gap <-chan time.Time // while it is open, changes are collected
	for {
		var wake chan struct{}
		var messages chan Message
		var again <-chan time.Time
		if l != nil {
			messages, again = l.messages, check.C
			if gap == nil {
				wake = l.wake
			}
		}
		var asked *pushEnable
		var message *Message
		select {
		case <-ctx.Done():
			return
		case <-gap:
			gap = nil
			continue
		case asked = <-c.enable:
			stop()
			if asked.off {
				continue
			}
		case m := <-messages:
			message = &m
		case <-wake:
		case <-again:
		}
		u, ok := c.signIn()
		if !ok {
			return
		}
		if asked != nil {
			l = &listener{wake: make(chan struct{}, 1), user: u.Name, want: asked.types, messages: make(chan Message, 100)}
		}
		// Listen before looking at the states, so no change falls in between.
		c.s.listen(l, u)
		if message != nil {
			if slices.ContainsFunc(u.Accounts, func(a Account) bool { return a.ID == message.Account }) {
				c.send(message.Data)
			}
			continue
		}
		current, err := c.s.states(ctx, u, l.want)
		if err != nil {
			if ctx.Err() == nil {
				c.s.report(c.r, "websocket", err)
				c.close(closeError)
			}
			return
		}
		changed := current.changed(known)
		if asked != nil && (asked.since == "" || asked.since == current.id()) {
			changed = nil // it starts from here
		}
		known = current
		if len(changed) > 0 {
			c.send(stateChange{"StateChange", changed, current.id()})
			gap = time.After(c.s.eventGap)
		}
	}
}
