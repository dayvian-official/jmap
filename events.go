package jmap

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Changed wakes the clients that keep a connection open to hear about changes
// in this account. The library calls it after every successful /set. Call it
// yourself, in every process that serves clients, when something changes in
// another way. Calling it too often is harmless.
func (s *Server) Changed(account ID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for l := range s.listeners {
		if l.accounts[account] {
			select {
			case l.wake <- struct{}{}:
			default: // it is already awake
			}
		}
	}
}

// Close ends the open event connections. Pass it to
// [http.Server.RegisterOnShutdown], because they would hold up a shutdown.
func (s *Server) Close() {
	s.start()
	s.closeOnce.Do(func() { close(s.closed) })
}

// Message is something for clients that is not a change of a state, such as an
// alert of a calendar. They get it if they ask for its type.
type Message struct {
	Account ID
	Type    string // such as "CalendarAlert"
	Event   string // its name on an open connection, such as "calendarAlert"
	Data    any    // becomes a JSON object
}

// Announce sends a message to the connections that this user has open. Call it
// in every process that serves clients. A client that is not connected does not
// get it later. [Server.DeliverMessage] is for push subscriptions.
func (s *Server) Announce(user string, m Message) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for l := range s.listeners {
		if l.user == user && l.accounts[m.Account] && (l.want == nil || l.want[m.Type]) {
			select {
			case l.messages <- m:
			default: // it does not read them
			}
		}
	}
}

type listener struct {
	wake     chan struct{}
	accounts map[ID]bool

	user     string
	want     map[string]bool // types, or nil for all
	messages chan Message
}

func (s *Server) listen(l *listener, u User) {
	accounts := map[ID]bool{}
	for _, a := range u.Accounts {
		accounts[a.ID] = true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	l.accounts = accounts
	s.listeners[l] = true
}

// objectType is what push needs to know about a registered type.
type objectType struct {
	name, capability string
	state            func(ctx context.Context, account ID) (State, error)
}

// states maps an account and a type to its state.
type states map[ID]map[string]State

// changed returns what is different from old.
func (s states) changed(old states) states {
	out := states{}
	for account, types := range s {
		for name, state := range types {
			if was, ok := old[account][name]; !ok || was != state {
				if out[account] == nil {
					out[account] = map[string]State{}
				}
				out[account][name] = state
			}
		}
	}
	return out
}

func (s states) id() string {
	b, _ := json.Marshal(s, json.Deterministic(true)) // only strings
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:12])
}

type stateChange struct {
	Type      string `json:"@type"`
	Changed   states `json:"changed"`
	PushState string `json:"pushState,omitzero"` // only over a WebSocket
}

// states asks the stores for the current states that the user may see. A nil
// want means all types.
func (s *Server) states(ctx context.Context, u User, want map[string]bool) (states, error) {
	ctx = WithUser(ctx, u)
	out := states{}
	for _, a := range u.Accounts {
		types := map[string]State{}
		for _, t := range s.types {
			if want != nil && !want[t.name] || a.Unlisted || !a.supports(t.capability) {
				continue
			}
			state, err := t.state(ctx, a.ID)
			if errors.Is(err, ErrForbidden) || errors.Is(err, ErrNotFound) {
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("the state of %s: %w", t.name, err)
			}
			types[t.name] = state
		}
		out[a.ID] = types
	}
	return out, nil
}

const (
	minPing     = 5
	maxPing     = 300
	signInAgain = 5 * time.Minute
)

// serveEvents keeps a connection open (RFC 8620, section 7.3).
func (s *Server) serveEvents(w http.ResponseWriter, r *http.Request, u User) {
	q := r.URL.Query()
	var want map[string]bool
	if types := q.Get("types"); types != "*" {
		want = map[string]bool{}
		for t := range strings.SplitSeq(types, ",") {
			want[t] = true
		}
	}
	closeAfter := q.Get("closeafter")
	ping, err := strconv.ParseUint(q.Get("ping"), 10, 32)
	if len(want) == 1 && want[""] || closeAfter != "state" && closeAfter != "no" || err != nil {
		problem(w, http.StatusBadRequest, "about:blank", "", "Use types=*, closeafter=no or state, and ping with a number of seconds.")
		return
	}
	if ping > 0 {
		ping = min(max(ping, minPing), maxPing)
	}
	leave := s.enter("events", u.Name, s.limits.ConcurrentEvents)
	if leave == nil {
		problem(w, http.StatusTooManyRequests, "about:blank", "", "Too many open event connections.")
		return
	}
	defer leave()

	// Listen before looking at the states, so no change falls in between.
	l := &listener{wake: make(chan struct{}, 1), user: u.Name, want: want, messages: make(chan Message, 100)}
	s.listen(l, u)
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.listeners, l)
	}()
	known, err := s.states(r.Context(), u, want)
	if err != nil {
		s.httpError(w, r, "events", err)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no") // nginx would hold events back
	control := http.NewResponseController(w)
	_ = control.SetReadDeadline(time.Time{}) // not every server has one
	send := func(event, id string, data any) bool {
		b, err := json.Marshal(data, json.Deterministic(true))
		if err != nil {
			return false
		}
		if id != "" {
			id = "id: " + id + "\n"
		}
		_ = control.SetWriteDeadline(time.Now().Add(s.eventTimeout))
		_, err = fmt.Fprintf(w, "event: %s\n%sdata: %s\n\n", event, id, b)
		if err != nil || control.Flush() != nil {
			return false
		}
		_ = control.SetWriteDeadline(time.Time{})
		return true
	}
	_ = control.SetWriteDeadline(time.Now().Add(s.eventTimeout))
	w.WriteHeader(http.StatusOK)
	if control.Flush() != nil || r.Method == http.MethodHead {
		return
	}
	// Over HTTP/2 a deadline that passes ends the connection, also when it is
	// only quiet. So there is one while sending, and none in between.
	_ = control.SetWriteDeadline(time.Time{})
	defer func() { _ = control.SetWriteDeadline(time.Now().Add(s.eventTimeout)) }()

	if last := r.Header.Get("Last-Event-ID"); last != "" && last != known.id() {
		if !send("state", known.id(), stateChange{Type: "StateChange", Changed: known}) || closeAfter == "state" {
			return
		}
	}

	interval := time.Duration(ping) * time.Second
	pings := time.NewTimer(interval)
	if ping == 0 {
		pings.Stop()
	}
	defer pings.Stop()
	check := time.NewTicker(signInAgain)
	defer check.Stop()
	for {
		var message *Message
		select {
		case <-r.Context().Done():
			return
		case <-s.closed:
			return
		case m := <-l.messages:
			message = &m
		case <-pings.C:
			if !send("ping", "", map[string]uint64{"interval": ping}) {
				return
			}
			pings.Reset(interval)
			continue
		case <-l.wake:
		case <-check.C:
		}
		// The rights may be gone, and a new account may have come.
		now, err := s.Authenticate(r)
		if err != nil || now.Name != u.Name {
			if err != nil && !errors.Is(err, ErrUnauthenticated) {
				s.report(r, "events", err)
			}
			return
		}
		s.listen(l, now)
		if message != nil {
			if slices.ContainsFunc(now.Accounts, func(a Account) bool { return a.ID == message.Account }) && !send(message.Event, "", message.Data) {
				return
			}
			continue
		}
		current, err := s.states(r.Context(), now, want)
		if err != nil {
			if r.Context().Err() == nil {
				s.report(r, "events", err)
			}
			return // the client connects again and gets what it missed
		}
		changed := current.changed(known)
		known = maps.Clone(current)
		if len(changed) == 0 {
			continue
		}
		if !send("state", current.id(), stateChange{Type: "StateChange", Changed: changed}) || closeAfter == "state" {
			return
		}
		if ping > 0 {
			pings.Reset(interval)
		}
		// Collect further changes for a moment.
		select {
		case <-r.Context().Done():
			return
		case <-s.closed:
			return
		case <-time.After(s.eventGap):
		}
	}
}
