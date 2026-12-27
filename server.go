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
	"time"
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

	// Blobs stores files. Without it clients cannot upload anything.
	Blobs Blobs

	// Push sends notifications to addresses of clients. Without it clients
	// can only keep a connection open.
	Push *Push

	// WebSocket lets clients send everything over one connection. Without it
	// they use normal requests.
	WebSocket *WebSocket

	// Collations are the names of the algorithms that sorting supports, such
	// as "i;unicode-casemap".
	Collations []string

	once         sync.Once
	limits       Limits
	started      bool
	methods      map[string]method
	objects      map[string]any // the *objects of each type that clients can change
	caps         map[string]capability
	perUser      map[string]func(User, Account) any
	types        []objectType
	mux          *http.ServeMux
	eventGap     time.Duration
	eventTimeout time.Duration // for a client to accept one event

	closeOnce sync.Once
	closed    chan struct{}

	mu        sync.Mutex
	active    map[string]int
	listeners map[*listener]bool
}

// Limits protect the server. Clients can read them.
type Limits struct {
	SizeRequest        int // bytes in one request, default 10,000,000
	ConcurrentRequests int // requests at the same time per user, default 4
	CallsInRequest     int // default 16
	ObjectsInGet       int // default 500
	ObjectsInSet       int // default 500
	SizeUpload         int // bytes in one file, default 50,000,000
	ConcurrentUploads  int // uploads at the same time per user, default 4
	ConcurrentEvents   int // open event connections and WebSockets per user, default 10

	// Clients cannot read these two.
	SizeResponse        int // bytes in all answers to one request, default 100,000,000
	ConcurrentDownloads int // downloads at the same time per user, default 10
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
			SizeRequest:         def(l.SizeRequest, 10_000_000),
			ConcurrentRequests:  def(l.ConcurrentRequests, 4),
			CallsInRequest:      def(l.CallsInRequest, 16),
			ObjectsInGet:        def(l.ObjectsInGet, 500),
			ObjectsInSet:        def(l.ObjectsInSet, 500),
			SizeUpload:          def(l.SizeUpload, 50_000_000),
			ConcurrentUploads:   def(l.ConcurrentUploads, 4),
			ConcurrentEvents:    def(l.ConcurrentEvents, 10),
			SizeResponse:        def(l.SizeResponse, 100_000_000),
			ConcurrentDownloads: def(l.ConcurrentDownloads, 10),
		}
		s.init()
		s.active = map[string]int{}
		s.listeners = map[*listener]bool{}
		s.closed = make(chan struct{})
		s.eventGap = time.Second
		s.eventTimeout = 30 * time.Second
		s.mux = http.NewServeMux()
		s.route("GET /.well-known/jmap", s.serveSession)
		s.route("POST /jmap/api", s.serveAPI)
		s.route("GET /jmap/events", s.serveEvents)
		if s.Blobs != nil {
			s.route("POST /jmap/upload/{account}", s.serveUpload)
			s.route("GET /jmap/download/{account}/{blob}/{name...}", s.serveDownload)
		} else {
			delete(s.methods, "Blob/copy")
		}
		if s.Push != nil {
			s.Push.start(s)
		}
		if s.WebSocket != nil {
			s.WebSocket.start(s)
		}
		s.started = true
	})
}

func (s *Server) init() {
	if s.methods != nil {
		return
	}
	s.caps = map[string]capability{CoreCapability: {}}
	s.objects = map[string]any{}
	s.perUser = map[string]func(User, Account) any{}
	s.methods = map[string]method{"Core/echo": {CoreCapability, echo}, "Blob/copy": {CoreCapability, copyBlobs}}
}

// ServeHTTP implements [http.Handler].
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.start()
	s.mux.ServeHTTP(w, r)
}

// route adds a page that is only for people who are signed in.
func (s *Server) route(pattern string, handle func(http.ResponseWriter, *http.Request, User)) {
	s.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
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
	})
}

func (s *Server) report(r *http.Request, method string, err error) {
	if s.OnError != nil {
		s.OnError(r, method, err)
		return
	}
	slog.ErrorContext(r.Context(), "jmap: request failed", "method", method, "error", err)
}

type session struct {
	Capabilities    map[string]any     `json:"capabilities"`
	Accounts        map[ID]AccountInfo `json:"accounts"`
	PrimaryAccounts map[string]ID      `json:"primaryAccounts"`
	Username        string             `json:"username"`
	APIURL          string             `json:"apiUrl"`
	DownloadURL     string             `json:"downloadUrl"`
	UploadURL       string             `json:"uploadUrl"`
	EventSourceURL  string             `json:"eventSourceUrl"`
	State           string             `json:"state"`
}

// AccountInfo is what clients read about an account. See [Server.AccountInfo].
type AccountInfo struct {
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
		Accounts:        map[ID]AccountInfo{},
		PrimaryAccounts: map[string]ID{},
		Username:        u.Name,
		APIURL:          s.URL + "/jmap/api",
		DownloadURL:     s.URL + "/jmap/download/{accountId}/{blobId}/{name}?type={type}",
		UploadURL:       s.URL + "/jmap/upload/{accountId}",
		EventSourceURL:  s.URL + "/jmap/events?types={types}&closeafter={closeafter}&ping={ping}",
	}
	for uri, c := range s.caps {
		out.Capabilities[uri] = c.value()
	}
	core := coreCapability{
		CollationAlgorithms:   s.Collations,
		MaxSizeRequest:        s.limits.SizeRequest,
		MaxConcurrentRequests: s.limits.ConcurrentRequests,
		MaxCallsInRequest:     s.limits.CallsInRequest,
		MaxObjectsInGet:       s.limits.ObjectsInGet,
		MaxObjectsInSet:       s.limits.ObjectsInSet,
	}
	if s.Blobs != nil {
		core.MaxSizeUpload, core.MaxConcurrentUpload = s.limits.SizeUpload, s.limits.ConcurrentUploads
	}
	out.Capabilities[CoreCapability] = core
	able := map[string]int{} // the number of accounts with a capability
	for _, a := range u.Accounts {
		for c := range s.caps {
			if !a.Unlisted && a.supports(c) {
				able[c]++
			}
		}
	}
	for _, a := range u.Accounts {
		if a.Unlisted {
			continue
		}
		out.Accounts[a.ID] = s.AccountInfo(u, a)
		for c := range s.caps {
			if c == CoreCapability || c == vapidCapability || c == WebSocketCapability || !a.supports(c) {
				continue
			}
			if _, ok := out.PrimaryAccounts[c]; !ok && (a.Personal || able[c] == 1) {
				out.PrimaryAccounts[c] = a.ID
			}
		}
	}
	b, err := json.Marshal(out, json.Deterministic(true))
	if err != nil {
		panic(err) // only strings, numbers and maps
	}
	sum := sha256.Sum256(b)
	out.State = hex.EncodeToString(sum[:8])
	return out
}

// AccountInfo describes an account of a user as the session does. Use it for
// properties that contain accounts, once the server is running.
func (s *Server) AccountInfo(u User, a Account) AccountInfo {
	caps := map[string]any{}
	for c, info := range s.caps {
		if c != CoreCapability && c != vapidCapability && c != WebSocketCapability && a.supports(c) {
			caps[c] = info.of(a)
		}
	}
	for c, describe := range s.perUser {
		if _, ok := s.caps[c]; ok && !a.supports(c) {
			continue
		}
		if v := describe(u, a); v != nil {
			caps[c] = v
		}
	}
	return AccountInfo{a.Name, a.Personal, a.ReadOnly, caps}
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
	respond(w, status, "application/problem+json", &requestProblem{Type: typ, Status: status, Limit: limit, Detail: detail})
}

type requestProblem struct {
	Type   string `json:"type"`
	Status int    `json:"status"`
	Limit  string `json:"limit,omitzero"`
	Detail string `json:"detail"`
}
