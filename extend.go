package jmap

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"slices"
	"strings"
)

// Handler answers one method call. The result must become a JSON object. An
// [*Error] reaches the client, and any other error becomes "serverFail".
type Handler func(ctx context.Context, c *Call) (any, error)

// Call is one method call, for methods that you write yourself.
type Call struct {
	// Args are the arguments, in which references to earlier results are
	// already replaced.
	Args map[string]jsontext.Value

	server     *Server
	user       User
	capability string
	created    map[ID]ID // creation IDs of the whole request
	using      map[string]bool
	left       int
	report     func(error)
	then       []followUp
}

type followUp struct {
	name string
	args jsontext.Value
}

// Left returns how many bytes the answers to this request may still have
// together. A method that can return a lot stops before that, with
// [ErrRequestTooLarge].
func (c *Call) Left() int { return c.left }

// Decode reads all arguments into a struct and refuses unknown ones.
func (c *Call) Decode(v any) error { return c.decode(v) }

// Take reads one argument into v and removes it. It leaves v alone if the
// argument is not there or null.
func (c *Call) Take(name string, v any) error {
	raw, ok := c.Args[name]
	if !ok {
		return nil
	}
	delete(c.Args, name)
	if isNull(raw) {
		return nil
	}
	if err := json.Unmarshal(raw, v, json.RejectUnknownMembers(true)); err != nil {
		return badArguments("wrong value for " + name)
	}
	return nil
}

// With returns a call with other arguments, to pass to the next [Handler].
func (c *Call) With(args any) (*Call, error) {
	b, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	next := *c
	next.Args, next.then = nil, nil
	return &next, json.Unmarshal(b, &next.Args)
}

// Account returns the account with this ID if the user may use the method in
// it. The ID is a pointer because a client can leave it out.
func (c *Call) Account(id *ID) (Account, error) { return c.account(id, c.capability) }

// Resolve replaces a reference to an object that this request created, such as
// "#new". It returns every other ID as it is.
func (c *Call) Resolve(id ID) ID {
	if ref, ok := strings.CutPrefix(string(id), "#"); ok {
		if real, ok := c.created[ID(ref)]; ok {
			return real
		}
	}
	return id
}

// Created remembers the ID of a new object, so later calls can refer to it.
func (c *Call) Created(ref, id ID) { c.created[ref] = id }

// Uses reports whether this request may use a type, such as "Email". The type has
// to be registered, and the client has to ask for its capability.
func (c *Call) Uses(name string) bool {
	return slices.ContainsFunc(c.server.types, func(t objectType) bool { return t.name == name && c.using[t.capability] })
}

// Limits returns the limits of the server.
func (c *Call) Limits() Limits { return c.server.limits }

// Changed wakes the clients that wait for changes. See [Server.Changed].
func (c *Call) Changed(account ID) { c.server.Changed(account) }

// Report passes an error to [Server.OnError] without ending the call.
func (c *Call) Report(err error) { c.report(err) }

// Then runs another method after this one, if this one succeeds. The client
// receives its response as well.
func (c *Call) Then(method string, args any) error {
	if _, ok := c.server.methods[method]; !ok {
		return errors.New("there is no method " + method)
	}
	b, err := json.Marshal(args)
	if err != nil {
		return err
	}
	c.then = append(c.then, followUp{method, b})
	return nil
}

// Handle adds a method, such as "Todo/archive". Use it for what [Register]
// cannot do.
func (s *Server) Handle(uri, name string, h Handler) {
	s.extend("Handle")
	if _, ok := s.methods[name]; ok || uri == "" || h == nil {
		panic("jmap: cannot add the method " + name)
	}
	if _, ok := s.caps[uri]; !ok {
		s.caps[uri] = capability{}
	}
	s.methods[name] = method{uri, h}
}

// Wrap replaces a method that was added before. The function receives the
// existing one, for example to give it an extra argument.
func (s *Server) Wrap(name string, wrap func(next Handler) Handler) {
	s.extend("Wrap")
	m, ok := s.methods[name]
	if !ok {
		panic("jmap: there is no method " + name)
	}
	m.run = wrap(m.run)
	s.methods[name] = m
}

// Remove takes away a method that [Register] added but that this type does not
// have.
func (s *Server) Remove(name string) {
	s.extend("Remove")
	delete(s.methods, name)
}

// Describe sets what clients read about a capability: one value for the server,
// and one for each account. Both must become JSON objects.
func (s *Server) Describe(uri string, server any, account func(Account) any) {
	s.extend("Describe")
	s.caps[uri] = capability{server, account}
}

// DescribeUser is like the function for an account in [Server.Describe], for what
// also depends on the user. Nothing is shown if it returns nil. It can describe a
// capability that only accounts have, which clients then cannot ask for.
func (s *Server) DescribeUser(uri string, account func(User, Account) any) {
	s.extend("DescribeUser")
	s.perUser[uri] = account
}

// Watch adds a type that clients only hear about through push, with a function
// that returns its state.
func (s *Server) Watch(uri, name string, state func(ctx context.Context, account ID) (State, error)) {
	s.extend("Watch")
	s.types = append(s.types, objectType{name, uri, state})
}

func (s *Server) extend(what string) {
	if s.started {
		panic("jmap: " + what + " was called after the first request")
	}
	s.init()
}

// capability is what the session object says about a capability.
type capability struct {
	server  any
	account func(Account) any
}

func (c capability) value() any {
	if c.server == nil {
		return struct{}{}
	}
	return c.server
}

func (c capability) of(a Account) any {
	if c.account == nil {
		return struct{}{}
	}
	return c.account(a)
}
