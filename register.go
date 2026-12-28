package jmap

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
)

// Register adds an object type to the server. The name is the JMAP name, such
// as "Todo", and uri is the capability that clients ask for. For your own types
// that is a URL on a domain you own.
//
// The struct T needs a field ID with the tag `json:"id"`. Its other fields are
// the properties. The tag `jmap:"server"` marks a property that only the server
// sets, and `jmap:"immutable"` one that cannot change after creation. Use a
// pointer for a property that may be null.
//
// If clients may also set properties that the struct does not have, give it a
// field of type map[string]jsontext.Value with the tag `json:",embed"`. They end
// up there. Use [Checked] to refuse some of them.
//
// The store may also implement [Writer] or [Separate]. Register panics if the
// type cannot work, so a mistake shows when the program starts.
func Register[T any](s *Server, uri, name string, store Reader[T]) {
	if s.started {
		panic("jmap: Register was called after the first request")
	}
	if uri == "" || uri == CoreCapability || name == "" || strings.Contains(name, "/") {
		panic(fmt.Sprintf("jmap: cannot register %q with capability %q", name, uri))
	}
	s.init()
	if _, ok := s.methods[name+"/get"]; ok {
		panic("jmap: " + name + " is registered twice")
	}
	o := &objects[T]{kind: describe(reflect.TypeFor[T]()), capability: uri, store: store}
	if _, ok := s.caps[uri]; !ok {
		s.caps[uri] = capability{}
	}
	s.types = append(s.types, objectType{name, uri, func(ctx context.Context, account ID) (State, error) {
		_, state, err := store.Get(ctx, account, []ID{}, []string{"id"})
		return state, err
	}})
	s.methods[name+"/get"] = method{uri, o.get}
	s.methods[name+"/changes"] = method{uri, o.changes}

	w, isWriter := store.(Writer[T])
	sep, isSeparate := store.(Separate[T])
	switch {
	case isWriter && isSeparate:
		panic("jmap: the store of " + name + " implements both Writer and Separate")
	case isWriter:
		o.write = w.Write
	case isSeparate:
		o.separate = true
		o.write = func(ctx context.Context, account ID, fn func(Tx[T]) error) error {
			return fn(separateTx[T]{ctx, account, sep})
		}
	default:
		return
	}
	s.objects[name] = o
	s.methods[name+"/set"] = method{uri, o.set}
}

type separateTx[T any] struct {
	ctx     context.Context
	account ID
	s       Separate[T]
}

func (t separateTx[T]) State() (State, error) { return t.s.State(t.ctx, t.account) }
func (t separateTx[T]) Create(v *T) error     { return t.s.Create(t.ctx, t.account, v) }
func (t separateTx[T]) Destroy(id ID) error   { return t.s.Destroy(t.ctx, t.account, id) }
func (t separateTx[T]) SetDefault(id ID) (ID, error) {
	if s, ok := t.s.(interface {
		SetDefault(ctx context.Context, account, id ID) (ID, error)
	}); ok {
		return s.SetDefault(t.ctx, t.account, id)
	}
	return "", ErrForbidden
}
func (t separateTx[T]) Update(id ID, change func(*T) error) error {
	return t.s.Update(t.ctx, t.account, id, change)
}

type objects[T any] struct {
	kind
	capability string
	store      Reader[T]
	separate   bool
	write      func(context.Context, ID, func(Tx[T]) error) error
}

func (o *objects[T]) idOf(v *T) ID {
	return ID(reflect.ValueOf(v).Elem().FieldByIndex(o.id).String())
}

func (o *objects[T]) get(ctx context.Context, c *Call) (any, error) {
	var in struct {
		AccountID  *ID      `json:"accountId"`
		IDs        []ID     `json:"ids"`
		Properties []string `json:"properties"`
	}
	if err := c.decode(&in); err != nil {
		return nil, err
	}
	a, err := c.account(in.AccountID, o.capability)
	if err != nil {
		return nil, err
	}
	props := in.Properties
	if props != nil {
		for _, p := range props {
			if _, ok := o.props[p]; !ok && o.other == nil {
				return nil, badArguments(fmt.Sprintf("unknown property %q", p))
			}
		}
		props = append(props, "id")
		slices.Sort(props)
		props = slices.Compact(props)
	}
	limit := c.server.limits.ObjectsInGet
	if len(in.IDs) > limit {
		return nil, ErrRequestTooLarge
	}
	var ask []ID // nil asks for everything
	notFound := []ID{}
	if in.IDs != nil {
		ask = []ID{}
		seen := map[ID]bool{}
		for _, id := range in.IDs {
			if ref, ok := strings.CutPrefix(string(id), "#"); ok {
				if real, ok := c.created[ID(ref)]; ok {
					id = real
				}
			}
			if seen[id] {
				continue
			}
			seen[id] = true
			if id.Valid() {
				ask = append(ask, id)
			} else {
				notFound = append(notFound, id)
			}
		}
	}
	found, state, err := o.store.Get(ctx, a.ID, ask, props)
	if err != nil {
		return nil, err
	}
	if len(found) > limit {
		if ask == nil {
			return nil, ErrRequestTooLarge
		}
		return nil, fmt.Errorf("the store returned %d objects for %d IDs", len(found), len(ask))
	}
	list := make([]object, 0, len(found))
	missing := map[ID]bool{}
	for _, id := range ask {
		missing[id] = true
	}
	for i := range found {
		id := o.idOf(&found[i])
		if !id.Valid() || ask != nil && !missing[id] {
			return nil, fmt.Errorf("the store returned the unexpected or repeated ID %q", id)
		}
		delete(missing, id)
		v, err := encode(&found[i])
		if err != nil {
			return nil, err
		}
		if props != nil {
			for name := range v {
				if !slices.Contains(props, name) {
					delete(v, name)
				}
			}
		}
		list = append(list, v)
	}
	return struct {
		AccountID ID       `json:"accountId"`
		State     State    `json:"state"`
		List      []object `json:"list"`
		NotFound  []ID     `json:"notFound"`
	}{a.ID, state, list, append(notFound, sortedKeys(missing)...)}, nil
}

func (o *objects[T]) changes(ctx context.Context, c *Call) (any, error) {
	var in struct {
		AccountID  *ID    `json:"accountId"`
		SinceState *State `json:"sinceState"`
		MaxChanges *int64 `json:"maxChanges"`
	}
	if err := c.decode(&in); err != nil {
		return nil, err
	}
	a, err := c.account(in.AccountID, o.capability)
	if err != nil {
		return nil, err
	}
	if in.SinceState == nil {
		return nil, badArguments("sinceState is required")
	}
	// The result always fits in one /get.
	limit := c.server.limits.ObjectsInGet
	if in.MaxChanges != nil {
		if *in.MaxChanges < 1 {
			return nil, badArguments("maxChanges must be greater than 0")
		}
		limit = int(min(*in.MaxChanges, int64(limit)))
	}
	ch, err := o.store.Changes(ctx, a.ID, *in.SinceState, limit)
	if err != nil {
		return nil, err
	}
	var only *[]string
	seen := map[ID]bool{}
	for _, id := range slices.Concat(ch.Created, ch.Updated, ch.Destroyed) {
		if seen[id] {
			return nil, fmt.Errorf("the store listed the change of %q twice", id)
		}
		seen[id] = true
	}
	if len(seen) > limit {
		return nil, fmt.Errorf("the store returned %d changes, more than the limit of %d", len(seen), limit)
	}
	if ch.More && ch.New == *in.SinceState {
		return nil, errors.New("the store says there is more, but the state did not move")
	}
	if ctx.Value(updatedPropertiesKey{}) != nil {
		if only = &ch.Only; ch.Only == nil || len(ch.Created)+len(ch.Destroyed) > 0 {
			only = new([]string)
		}
	}
	return withNulls(struct {
		AccountID ID    `json:"accountId"`
		OldState  State `json:"oldState"`
		NewState  State `json:"newState"`
		More      bool  `json:"hasMoreChanges"`
		Created   []ID  `json:"created"`
		Updated   []ID  `json:"updated"`
		Destroyed []ID  `json:"destroyed"`

		Only *[]string `json:"updatedProperties,omitzero"`
	}{a.ID, *in.SinceState, ch.New, ch.More, list(ch.Created), list(ch.Updated), list(ch.Destroyed), only})
}

// list makes sure that an empty list is not null.
func list(ids []ID) []ID {
	if ids == nil {
		return []ID{}
	}
	return ids
}

type updatedPropertiesKey struct{}

// WithUpdatedProperties adds "updatedProperties" to the response of a /changes
// method. Use it with [Server.Wrap] for types that have it.
func WithUpdatedProperties(next Handler) Handler {
	return func(ctx context.Context, c *Call) (any, error) {
		return next(context.WithValue(ctx, updatedPropertiesKey{}, true), c)
	}
}

type onlyDestroyKey struct{}

// WithOnlyDestroy makes a /set method refuse everything but destroying objects,
// with the error "forbidden". Use it with [Server.Wrap] for types that only the
// server creates, such as notifications.
func WithOnlyDestroy(next Handler) Handler {
	return func(ctx context.Context, c *Call) (any, error) {
		return next(context.WithValue(ctx, onlyDestroyKey{}, true), c)
	}
}

type destroyFirstKey struct{}

// WithDestroyFirst makes a /set method destroy objects before it creates and
// changes others. Use it with [Server.Wrap] for types where a client can replace
// one object by another in a single call, although both cannot be there together.
func WithDestroyFirst(next Handler) Handler {
	return func(ctx context.Context, c *Call) (any, error) {
		return next(context.WithValue(ctx, destroyFirstKey{}, true), c)
	}
}

type setArguments struct {
	AccountID *ID           `json:"accountId"`
	IfInState *State        `json:"ifInState"`
	Create    map[ID]object `json:"create"`
	Update    map[ID]object `json:"update"`
	Destroy   []ID          `json:"destroy"`
}

func (in *setArguments) check(limit int) error {
	for id, v := range in.Create {
		if !id.Valid() || v == nil {
			return badArguments("create needs valid creation IDs and objects")
		}
	}
	for _, v := range in.Update {
		if v == nil {
			return badArguments("update needs an object for each ID")
		}
	}
	if len(in.Create)+len(in.Update)+len(in.Destroy) > limit {
		return ErrRequestTooLarge
	}
	return nil
}

type setResult struct {
	AccountID    ID             `json:"accountId"`
	OldState     State          `json:"oldState"`
	NewState     State          `json:"newState"`
	Created      map[ID]object  `json:"created"`
	Updated      map[ID]*object `json:"updated"`
	Destroyed    []ID           `json:"destroyed"`
	NotCreated   map[ID]*Error  `json:"notCreated"`
	NotUpdated   map[ID]*Error  `json:"notUpdated"`
	NotDestroyed map[ID]*Error  `json:"notDestroyed"`
}

func put[V any](m *map[ID]V, id ID, v V) {
	if *m == nil {
		*m = map[ID]V{}
	}
	(*m)[id] = v
}

func (o *objects[T]) set(ctx context.Context, c *Call) (any, error) {
	var in setArguments
	if err := c.decode(&in); err != nil {
		return nil, err
	}
	a, err := c.account(in.AccountID, o.capability)
	if err != nil {
		return nil, err
	}
	if a.ReadOnly {
		return nil, &Error{Type: "accountReadOnly"}
	}
	if err := in.check(c.server.limits.ObjectsInSet); err != nil {
		return nil, err
	}

	var s *setter[T]
	err = o.write(ctx, a.ID, func(tx Tx[T]) error {
		// A repeated transaction starts from nothing.
		s = &setter[T]{ctx: ctx, o: o, c: c, tx: tx, created: map[ID]ID{}, out: setResult{AccountID: a.ID}}
		s.standard, _ = ctx.Value(setDefaultKey{}).(ID)
		s.onlyDestroy = ctx.Value(onlyDestroyKey{}) != nil
		s.first = ctx.Value(destroyFirstKey{}) != nil
		return s.run(&in)
	})
	if err != nil {
		if o.separate && s != nil && s.changed {
			c.server.Changed(a.ID)
			c.report(err)
			return nil, &Error{Type: "serverPartialFail"}
		}
		return nil, err
	}
	if s == nil {
		return nil, errors.New("the store did not run the function passed to Write")
	}
	maps.Copy(c.created, s.created)
	if s.out.OldState != s.out.NewState {
		c.server.Changed(a.ID)
	}
	return s.answer, nil
}

// setter runs one /set inside a transaction.
type setter[T any] struct {
	ctx     context.Context
	o       *objects[T]
	c       *Call
	tx      Tx[T]
	created map[ID]ID // new in this call
	changed bool
	out     setResult
	answer  jsontext.Value

	standard    ID // to make the default, or empty
	onlyDestroy bool
	first       bool // destroy before the rest
}

func (s *setter[T]) find(ref ID) (ID, bool) {
	if id, ok := s.created[ref]; ok {
		return id, true
	}
	id, ok := s.c.created[ref]
	return id, ok
}

// target returns the ID that an update or destroy is about.
func (s *setter[T]) target(id ID) (ID, bool) {
	if ref, ok := strings.CutPrefix(string(id), "#"); ok {
		return s.find(ID(ref))
	}
	return id, id.Valid()
}

func (s *setter[T]) run(in *setArguments) (err error) {
	if s.out.OldState, err = s.tx.State(); err != nil {
		return err
	}
	if in.IfInState != nil && *in.IfInState != s.out.OldState {
		return &Error{Type: "stateMismatch"}
	}
	if s.first {
		if err := s.destroy(in.Destroy); err != nil {
			return err
		}
	}
	for _, key := range creationOrder(in.Create) {
		made, err := s.create(key, in.Create[key])
		if refused, err := s.outcome(err); err != nil {
			return err
		} else if refused != nil {
			put(&s.out.NotCreated, key, refused)
		} else {
			put(&s.out.Created, key, made)
		}
	}
	doomed := map[ID]bool{}
	for _, id := range in.Destroy {
		if real, ok := s.target(id); ok {
			doomed[real] = true
		}
	}
	for _, key := range sortedKeys(in.Update) {
		id, ok := s.target(key)
		var changed *object
		var err error
		switch {
		case !ok:
			id, err = key, ErrNotFound
		case doomed[id]:
			err = &Error{Type: "willDestroy"}
		default:
			changed, err = s.update(id, in.Update[key])
		}
		if refused, err := s.outcome(err); err != nil {
			return err
		} else if refused != nil {
			put(&s.out.NotUpdated, id, refused)
		} else {
			put(&s.out.Updated, id, changed)
		}
	}
	if !s.first {
		if err := s.destroy(in.Destroy); err != nil {
			return err
		}
	}
	if err := s.setDefault(); err != nil {
		return err
	}
	if s.out.NewState, err = s.tx.State(); err != nil {
		return err
	}
	// Encode before the commit, so a failure cannot hide a change.
	s.answer, err = withNulls(s.out)
	return err
}

func (s *setter[T]) destroy(ids []ID) error {
	done := map[ID]bool{}
	for _, key := range ids {
		id, ok := s.target(key)
		if !ok {
			put(&s.out.NotDestroyed, key, ErrNotFound)
			continue
		}
		if done[id] {
			continue
		}
		done[id] = true
		if refused, err := s.outcome(s.tx.Destroy(id)); err != nil {
			return err
		} else if refused != nil {
			put(&s.out.NotDestroyed, id, refused)
		} else {
			s.out.Destroyed = append(s.out.Destroyed, id)
		}
	}
	return nil
}

// withNulls encodes a response in which an empty list or map is null.
func withNulls(v any) (jsontext.Value, error) {
	return json.Marshal(v, json.Deterministic(true), json.FormatNilMapAsNull(true), json.FormatNilSliceAsNull(true))
}

// outcome separates a refused object from an error that stops the call.
func (s *setter[T]) outcome(err error) (*Error, error) {
	if err == nil {
		s.changed = true
	}
	if gone := s.ctx.Err(); gone != nil {
		return nil, gone // nobody waits for the rest
	}
	if err == nil {
		return nil, nil
	}
	if e, ok := errors.AsType[*Error](err); ok {
		return e, nil
	}
	if s.o.separate {
		s.c.report(err)
		return &Error{Type: "serverFail"}, nil
	}
	return nil, err
}

func (s *setter[T]) create(key ID, sent object) (object, error) {
	if s.onlyDestroy {
		return nil, ErrForbidden
	}
	v, err := s.o.build(sent, s.find)
	if err != nil {
		return nil, err
	}
	return s.add(key, v, sent)
}

// build makes a new object from what a client sent.
func (o *objects[T]) build(sent object, find lookup) (*T, error) {
	v := new(T)
	if d, ok := any(v).(Defaulter); ok {
		d.SetDefaults()
	}
	var bad []string
	for name := range sent {
		if o.props[name].server {
			bad = append(bad, name)
		}
	}
	if bad = append(bad, o.assign(reflect.ValueOf(v), sent, find)...); bad != nil {
		slices.Sort(bad)
		return nil, Invalid("", slices.Compact(bad)...)
	}
	return v, nil
}

// add stores a new object and returns what the client does not know yet.
func (s *setter[T]) add(key ID, v *T, sent object) (object, error) {
	if err := s.tx.Create(v); err != nil {
		return nil, err
	}
	id := s.o.idOf(v)
	if !id.Valid() {
		return nil, fmt.Errorf("the store created an object with the invalid ID %q", id)
	}
	now, err := encode(v)
	if err != nil {
		return nil, err
	}
	s.created[key] = id
	return difference(now, sent), nil
}

// update returns what the client does not know yet, or nil.
func (s *setter[T]) update(id ID, sent object) (*object, error) {
	if s.onlyDestroy {
		return nil, ErrForbidden
	}
	var v *T
	var expected object
	var refused error
	change := func(current *T) error {
		v, expected, refused = current, nil, nil
		expected, refused = s.apply(current, sent)
		return refused
	}
	err := s.tx.Update(id, change)
	switch {
	case err != nil:
		return nil, err
	case refused != nil:
		return nil, refused
	case v == nil:
		return nil, errors.New("the store updated an object without calling change")
	}
	now, err := encode(v)
	if err != nil {
		return nil, err
	}
	if diff := difference(now, expected); len(diff) > 0 {
		return &diff, nil
	}
	return nil, nil
}

// apply changes v as the client asked and returns what the client expects the
// object to look like.
func (s *setter[T]) apply(v *T, sent object) (object, error) {
	before, err := encode(v)
	if err != nil {
		return nil, err
	}
	patches := make([]patch, 0, len(sent))
	for path, value := range sent {
		patches = append(patches, patch{path, value})
	}
	changed, err := applyPatch(before, patches)
	if err != nil {
		return nil, err
	}
	var defaults reflect.Value
	if d, ok := any(new(T)).(Defaulter); ok {
		d.SetDefaults()
		defaults = reflect.ValueOf(d).Elem()
	}
	set := object{}
	expected := object{}
	for name, value := range before {
		expected[name] = value
	}
	var bad []string
	for name, value := range changed {
		p, ok := s.o.props[name]
		if !ok && s.o.other != nil {
			expected[name] = value
			s.o.setOther(reflect.ValueOf(v), name, value)
			continue
		}
		if !ok || (p.server || p.immutable) && !same(before[name], value) {
			bad = append(bad, name)
			continue
		}
		if p.server || p.immutable {
			continue
		}
		expected[name] = value
		if value != nil {
			set[name] = value
			continue
		}
		field := reflect.ValueOf(v).Elem().FieldByIndex(p.index)
		field.SetZero()
		if defaults.IsValid() {
			field.Set(defaults.FieldByIndex(p.index))
		}
	}
	if bad = append(bad, s.o.assign(reflect.ValueOf(v), set, s.find)...); bad != nil {
		slices.Sort(bad)
		return nil, Invalid("", bad...)
	}
	return expected, nil
}

// difference returns the properties of now that a client does not know from
// what it sent. A property that disappeared becomes null.
func difference(now, known object) object {
	out := object{}
	for name, value := range now {
		if old, ok := known[name]; !ok || !same(value, old) {
			out[name] = value
		}
	}
	for name, value := range known {
		if _, ok := now[name]; !ok && !isNull(value) {
			out[name] = jsontext.Value("null")
		}
	}
	return out
}

// creationOrder puts objects behind the ones they refer to. In a circle one
// object comes too early, and is refused because the reference is unknown.
func creationOrder(create map[ID]object) []ID {
	order := make([]ID, 0, len(create))
	seen := map[ID]bool{}
	var visit func(ID)
	visit = func(key ID) {
		if seen[key] {
			return
		}
		seen[key] = true
		for _, name := range sortedKeys(create[key]) {
			for ref := range creationRefs(create[key][name]) {
				if _, ok := create[ref]; ok {
					visit(ref)
				}
			}
		}
		order = append(order, key)
	}
	for _, key := range sortedKeys(create) {
		visit(key)
	}
	return order
}
