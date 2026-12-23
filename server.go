package jmap

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
)

// Server answers JMAP requests. Set the fields and call [Register] before it
// receives the first request.
type Server struct {
	// URL is the public address without a path, such as
	// "https://jmap.example.com". The server handles /.well-known/jmap and
	// everything below /jmap/.
	URL string

	// Authenticate returns the person who sent the request. It returns
	// [ErrUnauthenticated] if the credentials are missing or wrong. Any other
	// error is a failure of the server.
	Authenticate func(*http.Request) (User, error)

	// Challenge is the WWW-Authenticate header for a request without valid
	// credentials. The default asks for a name and password.
	Challenge string

	// Limits has a safe default for every field that is zero.
	Limits Limits

	// OnError receives errors that the client does not see. The default
	// writes them to the standard logger of log/slog.
	OnError func(r *http.Request, method string, err error)

	once    sync.Once
	limits  Limits
	started bool
	methods map[string]method
	caps    map[string]bool

	mu     sync.Mutex
	active map[string]int
}

// Limits protect the server. Clients can read them.
type Limits struct {
	SizeRequest        int // bytes in one request, default 10,000,000
	ConcurrentRequests int // requests at the same time per user, default 4
	CallsInRequest     int // default 16
	ObjectsInGet       int // default 500
	ObjectsInSet       int // default 500
}

func (s *Server) start() {
	s.once.Do(func() {
		if s.Authenticate == nil {
			panic("jmap: Server.Authenticate is not set")
		}
		if !strings.HasPrefix(s.URL, "https://") && !strings.HasPrefix(s.URL, "http://") || strings.Count(s.URL, "/") != 2 {
			panic("jmap: Server.URL must look like https://jmap.example.com, without a path")
		}
		def := func(v, d int) int {
			if v <= 0 {
				return d
			}
			return v
		}
		l := s.Limits
		s.limits = Limits{
			SizeRequest:        def(l.SizeRequest, 10_000_000),
			ConcurrentRequests: def(l.ConcurrentRequests, 4),
			CallsInRequest:     def(l.CallsInRequest, 16),
			ObjectsInGet:       def(l.ObjectsInGet, 500),
			ObjectsInSet:       def(l.ObjectsInSet, 500),
		}
		s.init()
		s.active = map[string]int{}
		s.started = true
	})
}

func (s *Server) init() {
	if s.methods != nil {
		return
	}
	s.caps = map[string]bool{CoreCapability: true}
	s.methods = map[string]method{"Core/echo": {CoreCapability, echo}}
}

// ServeHTTP implements [http.Handler].
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.start()
	var allow string
	var handle func(http.ResponseWriter, *http.Request, User)
	switch r.URL.Path {
	case "/.well-known/jmap":
		allow, handle = http.MethodGet, s.serveSession
	case "/jmap/api":
		allow, handle = http.MethodPost, s.serveAPI
	default:
		http.NotFound(w, r)
		return
	}
	if r.Method != allow {
		w.Header().Set("Allow", allow)
		problem(w, http.StatusMethodNotAllowed, "about:blank", "", "Use "+allow+".")
		return
	}
	u, err := s.Authenticate(r)
	switch {
	case errors.Is(err, ErrUnauthenticated):
		c := s.Challenge
		if c == "" {
			c = `Basic realm="jmap", charset="UTF-8"`
		}
		w.Header().Set("WWW-Authenticate", c)
		problem(w, http.StatusUnauthorized, "about:blank", "", "Sign in first.")
		return
	case err != nil:
		s.report(r, "", err)
		problem(w, http.StatusInternalServerError, "about:blank", "", "Signing in failed on the server.")
		return
	}
	handle(w, r, u)
}

func (s *Server) report(r *http.Request, method string, err error) {
	if s.OnError != nil {
		s.OnError(r, method, err)
		return
	}
	slog.ErrorContext(r.Context(), "jmap: request failed", "method", method, "error", err)
}

type session struct {
	Capabilities    map[string]any        `json:"capabilities"`
	Accounts        map[ID]sessionAccount `json:"accounts"`
	PrimaryAccounts map[string]ID         `json:"primaryAccounts"`
	Username        string                `json:"username"`
	APIURL          string                `json:"apiUrl"`
	DownloadURL     string                `json:"downloadUrl"`
	UploadURL       string                `json:"uploadUrl"`
	EventSourceURL  string                `json:"eventSourceUrl"`
	State           string                `json:"state"`
}

type sessionAccount struct {
	Name         string         `json:"name"`
	IsPersonal   bool           `json:"isPersonal"`
	IsReadOnly   bool           `json:"isReadOnly"`
	Capabilities map[string]any `json:"accountCapabilities"`
}

type coreCapability struct {
	MaxSizeUpload         int      `json:"maxSizeUpload"`
	MaxConcurrentUpload   int      `json:"maxConcurrentUpload"`
	MaxSizeRequest        int      `json:"maxSizeRequest"`
	MaxConcurrentRequests int      `json:"maxConcurrentRequests"`
	MaxCallsInRequest     int      `json:"maxCallsInRequest"`
	MaxObjectsInGet       int      `json:"maxObjectsInGet"`
	MaxObjectsInSet       int      `json:"maxObjectsInSet"`
	CollationAlgorithms   []string `json:"collationAlgorithms"`
}

func (s *Server) session(u User) session {
	out := session{
		Capabilities:    map[string]any{},
		Accounts:        map[ID]sessionAccount{},
		PrimaryAccounts: map[string]ID{},
		Username:        u.Name,
		APIURL:          s.URL + "/jmap/api",
		DownloadURL:     s.URL + "/jmap/download/{accountId}/{blobId}/{name}?type={type}",
		UploadURL:       s.URL + "/jmap/upload/{accountId}",
		EventSourceURL:  s.URL + "/jmap/events?types={types}&closeafter={closeafter}&ping={ping}",
	}
	for c := range s.caps {
		out.Capabilities[c] = struct{}{}
	}
	out.Capabilities[CoreCapability] = coreCapability{
		MaxSizeRequest:        s.limits.SizeRequest,
		MaxConcurrentRequests: s.limits.ConcurrentRequests,
		MaxCallsInRequest:     s.limits.CallsInRequest,
		MaxObjectsInGet:       s.limits.ObjectsInGet,
		MaxObjectsInSet:       s.limits.ObjectsInSet,
	}
	for _, a := range u.Accounts {
		caps := map[string]any{}
		for c := range s.caps {
			if c == CoreCapability || !a.supports(c) {
				continue
			}
			caps[c] = struct{}{}
			if _, ok := out.PrimaryAccounts[c]; !ok && a.Personal {
				out.PrimaryAccounts[c] = a.ID
			}
		}
		out.Accounts[a.ID] = sessionAccount{a.Name, a.Personal, a.ReadOnly, caps}
	}
	b, err := json.Marshal(out, json.Deterministic(true))
	if err != nil {
		panic(err) // only strings, numbers and maps
	}
	sum := sha256.Sum256(b)
	out.State = hex.EncodeToString(sum[:8])
	return out
}

func (s *Server) serveSession(w http.ResponseWriter, _ *http.Request, u User) {
	w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
	respond(w, http.StatusOK, "application/json", s.session(u))
}

func respond(w http.ResponseWriter, status int, contentType string, v any) {
	b, err := json.Marshal(v, json.Deterministic(true))
	if err != nil {
		http.Error(w, "cannot encode the response", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_, _ = w.Write(b)
}

// problem sends an error for the whole request (RFC 8620, section 3.6.1).
func problem(w http.ResponseWriter, status int, typ, limit, detail string) {
	respond(w, status, "application/problem+json", struct {
		Type   string `json:"type"`
		Status int    `json:"status"`
		Limit  string `json:"limit,omitzero"`
		Detail string `json:"detail"`
	}{typ, status, limit, detail})
}
