package jmap

import "context"

// Checked returns a store that calls check for every object before a client
// creates or changes it, so that the rules of a type work for every storage. An
// [*Error] from check refuses the object.
//
// before is nil for a new object, and may not be changed. check may change
// after, for example to fill in a date, and the client then receives that.
// check can run inside a transaction of the store, so it must not use the store
// itself.
//
// The result implements [Writer] or [Separate] if the store does, but not
// [Querier].
func Checked[T any](store Reader[T], check func(ctx context.Context, account ID, before, after *T) error) Reader[T] {
	w, isWriter := store.(Writer[T])
	s, isSeparate := store.(Separate[T])
	switch {
	case isWriter && isSeparate:
		panic("jmap: the store implements both Writer and Separate")
	case isWriter:
		return checkedWriter[T]{store, w, check}
	case isSeparate:
		return checkedSeparate[T]{store, s, check}
	}
	return store
}

type checkedWriter[T any] struct {
	Reader[T]
	w     Writer[T]
	check func(context.Context, ID, *T, *T) error
}

func (c checkedWriter[T]) Write(ctx context.Context, account ID, fn func(Tx[T]) error) error {
	return c.w.Write(ctx, account, func(tx Tx[T]) error {
		return fn(checkedTx[T]{tx, func(before, after *T) error { return c.check(ctx, account, before, after) }})
	})
}

type checkedTx[T any] struct {
	Tx[T]
	check func(before, after *T) error
}

func (t checkedTx[T]) Create(v *T) error {
	if err := t.check(nil, v); err != nil {
		return err
	}
	return t.Tx.Create(v)
}

func (t checkedTx[T]) Update(id ID, change func(*T) error) error {
	return t.Tx.Update(id, checkedChange(change, t.check))
}

func (t checkedTx[T]) SetDefault(id ID) (ID, error) { return setDefault(t.Tx, id) }

// checkedChange relies on a change that replaces maps and lists as a whole, so
// that a shallow copy keeps the old values.
func checkedChange[T any](change func(*T) error, check func(before, after *T) error) func(*T) error {
	return func(v *T) error {
		before := *v
		if err := change(v); err != nil {
			return err
		}
		return check(&before, v)
	}
}

type checkedSeparate[T any] struct {
	Reader[T]
	s     Separate[T]
	check func(context.Context, ID, *T, *T) error
}

func (c checkedSeparate[T]) State(ctx context.Context, account ID) (State, error) {
	return c.s.State(ctx, account)
}

func (c checkedSeparate[T]) Create(ctx context.Context, account ID, v *T) error {
	if err := c.check(ctx, account, nil, v); err != nil {
		return err
	}
	return c.s.Create(ctx, account, v)
}

func (c checkedSeparate[T]) Update(ctx context.Context, account, id ID, change func(*T) error) error {
	return c.s.Update(ctx, account, id, checkedChange(change, func(before, after *T) error { return c.check(ctx, account, before, after) }))
}

func (c checkedSeparate[T]) Destroy(ctx context.Context, account, id ID) error {
	return c.s.Destroy(ctx, account, id)
}

func (c checkedSeparate[T]) SetDefault(ctx context.Context, account, id ID) (ID, error) {
	return separateTx[T]{ctx, account, c.s}.SetDefault(id)
}

// DefaultTx is an optional addition to [Tx], for a type with a property
// "isDefault" that is true for one object, such as an address book. See
// [WithSetDefault].
type DefaultTx interface {
	// SetDefault makes this object the default and returns the one that was
	// it before, or an empty ID. An [*Error] leaves everything as it is, and
	// the client does not hear about it.
	SetDefault(id ID) (before ID, err error)
}

type setDefaultKey struct{}

// WithSetDefault adds the argument "onSuccessSetIsDefault" to a /set method.
// Use it with [Server.Wrap]. If all changes succeed, the transaction is asked to
// make that object the default, for which it implements [DefaultTx]. A store that
// is [Separate] has a method SetDefault with a context and an account before the
// ID.
func WithSetDefault(next Handler) Handler {
	return func(ctx context.Context, c *Call) (any, error) {
		var id ID
		if err := c.Take("onSuccessSetIsDefault", &id); err != nil {
			return nil, err
		}
		return next(context.WithValue(ctx, setDefaultKey{}, id), c)
	}
}

func setDefault(tx any, id ID) (ID, error) {
	if d, ok := tx.(DefaultTx); ok {
		return d.SetDefault(id)
	}
	return "", ErrForbidden
}

// setDefault makes an object the default if everything else succeeded. The
// standards say to ignore it if that is not possible.
func (s *setter[T]) setDefault() error {
	if s.standard == "" || len(s.out.NotCreated)+len(s.out.NotUpdated)+len(s.out.NotDestroyed) > 0 {
		return nil
	}
	id, ok := s.target(s.standard)
	if !ok {
		return nil
	}
	before, err := setDefault(s.tx, id)
	if refused, err := s.outcome(err); err != nil || refused != nil || before == id {
		return err
	}
	tell := func(id ID, value string) {
		for ref, made := range s.out.Created {
			if s.created[ref] == id {
				made["isDefault"] = []byte(value)
				return
			}
		}
		now := object{}
		if known := s.out.Updated[id]; known != nil {
			now = *known
		}
		now["isDefault"] = []byte(value)
		put(&s.out.Updated, id, &now)
	}
	tell(id, "true")
	if before != "" {
		tell(before, "false")
	}
	return nil
}
