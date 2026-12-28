package jmap

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"

	"github.com/dayvian-official/jmap/internal/work"
)

type arguments = map[string]jsontext.Value

type method struct {
	capability string
	run        Handler
}

type invocation struct {
	name string
	args jsontext.Value
	id   string
}

func (i *invocation) UnmarshalJSON(b []byte) error {
	var parts []jsontext.Value
	if err := json.Unmarshal(b, &parts); err != nil {
		return err
	}
	if len(parts) != 3 || parts[0].Kind() != '"' || parts[1].Kind() != '{' || parts[2].Kind() != '"' {
		return errors.New("a method call is [name, arguments, id]")
	}
	i.args = parts[1]
	return errors.Join(json.Unmarshal(parts[0], &i.name), json.Unmarshal(parts[2], &i.id))
}

func (i invocation) MarshalJSON() ([]byte, error) {
	return json.Marshal([]any{i.name, i.args, i.id})
}

const requestError = "urn:ietf:params:jmap:error:"

func (s *Server) serveAPI(w http.ResponseWriter, r *http.Request, u User) {
	leave := s.enter("api", u.Name, s.limits.ConcurrentRequests)
	if leave == nil {
		problem(w, http.StatusBadRequest, requestError+"limit", "maxConcurrentRequests", "Too many requests at the same time.")
		return
	}
	defer leave()

	if t, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || t != "application/json" {
		problem(w, http.StatusBadRequest, requestError+"notJSON", "", "The content type must be application/json.")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, int64(s.limits.SizeRequest)))
	if err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			problem(w, http.StatusBadRequest, requestError+"limit", "maxSizeRequest", "The request is too large.")
		}
		return // otherwise the client is gone
	}
	answer, wrong := s.answer(r, u, body)
	if wrong != nil {
		respond(w, wrong.Status, "application/problem+json", wrong)
	} else if answer != nil {
		respond(w, http.StatusOK, "application/json", answer)
	}
}

// apiResponse is the Response object of RFC 8620, section 3.4.
type apiResponse struct {
	Type            string       `json:"@type,omitzero"` // only over a WebSocket, as is the next one
	RequestID       *string      `json:"requestId,omitzero"`
	MethodResponses []invocation `json:"methodResponses"`
	CreatedIDs      map[ID]ID    `json:"createdIds,omitzero"`
	SessionState    string       `json:"sessionState"`
}

// answer carries out a request. It returns nothing if the client is gone.
func (s *Server) answer(r *http.Request, u User, body []byte) (*apiResponse, *requestProblem) {
	refuse := func(typ, limit, detail string) (*apiResponse, *requestProblem) {
		return nil, &requestProblem{Type: requestError + typ, Status: http.StatusBadRequest, Limit: limit, Detail: detail}
	}
	// IsValid also refuses duplicate names and invalid UTF-8, as I-JSON asks.
	if !jsontext.Value(body).IsValid() {
		return refuse("notJSON", "", "The request is not valid I-JSON.")
	}
	var req struct {
		Using       []string     `json:"using"`
		MethodCalls []invocation `json:"methodCalls"`
		CreatedIDs  map[ID]ID    `json:"createdIds"`
	}
	if err := json.Unmarshal(body, &req); err != nil || req.Using == nil || req.MethodCalls == nil || !validCreated(req.CreatedIDs) {
		return refuse("notRequest", "", "The request needs \"using\" and \"methodCalls\", and each call is [name, arguments, id].")
	}
	using := map[string]bool{}
	for _, c := range req.Using {
		if _, ok := s.caps[c]; !ok {
			return refuse("unknownCapability", "", fmt.Sprintf("The server does not support %q.", c))
		}
		using[c] = true
	}
	if len(req.MethodCalls) > s.limits.CallsInRequest {
		return refuse("limit", "maxCallsInRequest", "The request has too many method calls.")
	}

	created := req.CreatedIDs
	if created == nil {
		created = map[ID]ID{}
	}
	ctx := work.With(WithUser(r.Context(), u))
	refs := references{budget: s.limits.SizeRequest, largest: s.limits.SizeRequest}
	responses := make([]invocation, 0, len(req.MethodCalls))
	left := s.limits.SizeResponse
	for _, in := range req.MethodCalls {
		if ctx.Err() != nil {
			return nil, nil // the client is gone
		}
		m, ok := s.methods[in.name]
		if !ok || !using[m.capability] {
			m.run = unknownMethod
		}
		queue := []followUp{{in.name, in.args}}
		for i := 0; i < len(queue); i++ {
			if i > 0 {
				m = s.methods[queue[i].name]
			}
			var out jsontext.Value
			var then []followUp
			err := error(ErrRequestTooLarge)
			if left > 0 || i > 0 { // what follows from a call that worked must happen
				out, then, err = s.run(ctx, r, u, m, queue[i], using, created, &refs, left)
			}
			left -= len(out)
			res := invocation{queue[i].name, out, in.id}
			if err != nil {
				res = invocation{"error", s.clientError(r, queue[i].name, err), in.id}
			} else if i == 0 {
				queue = append(queue, then...)
			}
			refs.add(res)
			responses = append(responses, res)
		}
	}
	answer := &apiResponse{MethodResponses: responses, SessionState: s.session(u).State}
	if req.CreatedIDs != nil {
		answer.CreatedIDs = created
	}
	return answer, nil
}

func validCreated(m map[ID]ID) bool {
	for k, v := range m {
		if !k.Valid() || !v.Valid() {
			return false
		}
	}
	return true
}

// enter counts something that a user may only do a few times at once. It
// returns the function that ends it, or nil if there are too many.
func (s *Server) enter(what, name string, limit int) (leave func()) {
	key := what + " " + name
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active[key] >= limit {
		return nil
	}
	s.active[key]++
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.active[key]--; s.active[key] == 0 {
			delete(s.active, key)
		}
	}
}

func unknownMethod(context.Context, *Call) (any, error) { return nil, &Error{Type: "unknownMethod"} }

func (s *Server) run(ctx context.Context, r *http.Request, u User, m method, in followUp, using map[string]bool, created map[ID]ID, refs *references, left int) (out jsontext.Value, then []followUp, err error) {
	defer func() {
		if p := recover(); p != nil {
			if p == http.ErrAbortHandler {
				panic(p)
			}
			out, then, err = nil, nil, fmt.Errorf("panic: %v", p)
		}
	}()
	var args arguments
	if err := json.Unmarshal(in.args, &args); err != nil {
		return nil, nil, badArguments("")
	}
	if err := refs.resolve(args); err != nil {
		return nil, nil, err
	}
	c := &Call{Args: args, server: s, user: u, capability: m.capability, created: created, using: using, left: left, report: func(err error) { s.report(r, in.name, err) }}
	res, err := m.run(ctx, c)
	if err != nil {
		return nil, nil, err
	}
	b, err := json.Marshal(res, json.Deterministic(true))
	return b, c.then, err
}

// clientError hides everything that is not an *Error.
func (s *Server) clientError(r *http.Request, method string, err error) jsontext.Value {
	e, ok := errors.AsType[*Error](err)
	if !ok {
		s.report(r, method, err)
		e = &Error{Type: "serverFail", Description: "The server could not process this call."}
	}
	b, err := json.Marshal(e)
	if err != nil {
		return jsontext.Value(`{"type":"serverFail"}`)
	}
	return b
}

// decode reads the arguments into a struct and refuses unknown ones.
func (c *Call) decode(v any) error {
	b, err := json.Marshal(c.Args)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v, json.RejectUnknownMembers(true)); err != nil {
		if e, ok := errors.AsType[*json.SemanticError](err); ok && e.JSONPointer != "" {
			return badArguments("wrong or unknown argument at " + string(e.JSONPointer))
		}
		return badArguments("")
	}
	return nil
}

func (c *Call) account(id *ID, capability string) (Account, error) {
	if id == nil {
		return Account{}, badArguments("accountId is required")
	}
	for _, a := range c.user.Accounts {
		if a.ID == *id {
			if capability != "" && !a.supports(capability) {
				return a, &Error{Type: "accountNotSupportedByMethod"}
			}
			return a, nil
		}
	}
	return Account{}, &Error{Type: "accountNotFound"}
}

func echo(_ context.Context, c *Call) (any, error) { return c.Args, nil }

// references resolves arguments that point into earlier responses (RFC 8620,
// section 3.7). The budget limits the work, because references can multiply.
type references struct {
	budget    int
	largest   int // answer that may be parsed
	responses []response
}

type response struct {
	invocation
	parsed any
}

func (f *references) add(i invocation) { f.responses = append(f.responses, response{invocation: i}) }

var errReference = &Error{Type: "invalidResultReference"}

func (f *references) resolve(args arguments) error {
	for name, raw := range args {
		target, ok := strings.CutPrefix(name, "#")
		if !ok {
			continue
		}
		if _, both := args[target]; both {
			return badArguments("both " + target + " and " + name + " are given")
		}
		var ref struct {
			ResultOf *string `json:"resultOf"`
			Name     *string `json:"name"`
			Path     *string `json:"path"`
		}
		if json.Unmarshal(raw, &ref) != nil || ref.ResultOf == nil || ref.Name == nil || ref.Path == nil {
			return errReference
		}
		v, err := f.lookup(*ref.ResultOf, *ref.Name, *ref.Path)
		if err != nil {
			return err
		}
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		if err := f.spend(len(b)); err != nil {
			return err
		}
		delete(args, name)
		args[target] = b
	}
	return nil
}

func (f *references) spend(n int) error {
	if f.budget -= n; f.budget < 0 {
		return &Error{Type: "requestTooLarge", Description: "The references produce too much data."}
	}
	return nil
}

func (f *references) lookup(id, name, path string) (any, error) {
	for i := range f.responses {
		r := &f.responses[i]
		if r.id != id {
			continue
		}
		if r.name != name {
			return nil, errReference
		}
		if r.parsed == nil {
			if len(r.args) > f.largest {
				return nil, &Error{Type: "requestTooLarge", Description: "The answer is too large to refer to."}
			}
			if err := json.Unmarshal(r.args, &r.parsed); err != nil {
				return nil, err
			}
		}
		if path == "" {
			return r.parsed, nil
		}
		if path[0] != '/' {
			return nil, errReference
		}
		return f.walk(r.parsed, strings.Split(path[1:], "/"))
	}
	return nil, errReference
}

func (f *references) walk(v any, path []string) (any, error) {
	for i, token := range path {
		if err := f.spend(1); err != nil {
			return nil, err
		}
		switch t := v.(type) {
		case map[string]any:
			name, ok := unescape(token)
			if !ok {
				return nil, errReference
			}
			if v, ok = t[name]; !ok {
				return nil, errReference
			}
		case []any:
			if token != "*" {
				n, ok := index(token, len(t))
				if !ok {
					return nil, errReference
				}
				v = t[n]
				continue
			}
			all := []any{}
			for _, item := range t {
				if err := f.spend(1); err != nil {
					return nil, err
				}
				got, err := f.walk(item, path[i+1:])
				if err != nil {
					return nil, err
				}
				if list, ok := got.([]any); ok {
					if err := f.spend(len(list)); err != nil {
						return nil, err
					}
					all = append(all, list...)
				} else {
					all = append(all, got)
				}
			}
			return all, nil
		default:
			return nil, errReference
		}
	}
	return v, nil
}

// index reads an array index as RFC 6901 writes it, without leading zeros.
func index(token string, length int) (int, bool) {
	if token == "" || len(token) > 9 || len(token) > 1 && token[0] == '0' {
		return 0, false
	}
	n := 0
	for _, c := range []byte(token) {
		if c < '0' || c > '9' {
			return 0, false
		}
		n = n*10 + int(c-'0')
	}
	return n, n < length
}

// unescape decodes one token of a JSON Pointer (RFC 6901).
func unescape(token string) (string, bool) {
	if !strings.Contains(token, "~") {
		return token, true
	}
	var b strings.Builder
	for i := 0; i < len(token); i++ {
		if token[i] != '~' {
			b.WriteByte(token[i])
			continue
		}
		i++
		if i == len(token) || token[i] != '0' && token[i] != '1' {
			return "", false
		}
		b.WriteByte("~/"[token[i]-'0'])
	}
	return b.String(), true
}
