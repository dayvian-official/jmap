package jmap

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
)

// Copy is one object that a client copies to another account.
type Copy[T any] struct {
	From, To ID // accounts
	Original *T // may not be changed
	New      *T // what will be stored, with the changes that the client asked for
}

// RegisterCopy adds the method /copy (RFC 8620, section 5.4) for a type that
// [Register] added before and that clients can change.
//
// prepare runs for each object before the store writes anything, and may change
// Copy.New. Use it for what belongs to one account, such as files, with
// [Server.CopyBlob]. An [*Error] refuses the object. It may be nil.
//
// If the account already has the object, the store returns an error of the type
// "alreadyExists" with "existingId" in Extra.
func RegisterCopy[T any](s *Server, name string, prepare func(ctx context.Context, c Copy[T]) error) {
	s.extend("RegisterCopy")
	o, ok := s.objects[name].(*objects[T])
	if !ok {
		panic("jmap: call Register for " + name + " before RegisterCopy, with a store that can write")
	}
	if _, ok := s.methods[name+"/copy"]; ok {
		panic("jmap: the copy of " + name + " is registered twice")
	}
	s.methods[name+"/copy"] = method{o.capability, func(ctx context.Context, c *Call) (any, error) {
		return o.copy(ctx, c, name, prepare)
	}}
}

type isCopyKey struct{}

// IsCopy reports whether an object is created by a /copy.
func IsCopy(ctx context.Context) bool { return ctx.Value(isCopyKey{}) != nil }

func (o *objects[T]) copy(ctx context.Context, c *Call, name string, prepare func(context.Context, Copy[T]) error) (any, error) {
	var in struct {
		From            *ID           `json:"fromAccountId"`
		IfFromInState   *State        `json:"ifFromInState"`
		AccountID       *ID           `json:"accountId"`
		IfInState       *State        `json:"ifInState"`
		Create          map[ID]object `json:"create"`
		DestroyOriginal bool          `json:"onSuccessDestroyOriginal"`
		DestroyInState  *State        `json:"destroyFromIfInState"`
	}
	if err := c.decode(&in); err != nil {
		return nil, err
	}
	to, err := c.account(in.AccountID, o.capability)
	if err != nil {
		return nil, err
	}
	if in.From == nil || in.Create == nil {
		return nil, badArguments("fromAccountId and create are required")
	}
	from, err := c.account(in.From, o.capability)
	if errors.Is(err, &Error{Type: "accountNotFound"}) {
		return nil, &Error{Type: "fromAccountNotFound"}
	} else if err != nil {
		return nil, &Error{Type: "fromAccountNotSupportedByMethod"}
	}
	if from.ID == to.ID {
		return nil, badArguments("the accounts must be different")
	}
	if to.ReadOnly {
		return nil, &Error{Type: "accountReadOnly"}
	}
	if err := (&setArguments{Create: in.Create}).check(min(c.server.limits.ObjectsInSet, c.server.limits.ObjectsInGet)); err != nil {
		return nil, err
	}

	refused, source := map[ID]*Error{}, map[ID]ID{}
	ids := []ID{}
	for _, key := range sortedKeys(in.Create) {
		var id ID
		if one := (&Call{Args: maps.Clone(in.Create[key])}); one.Take("id", &id) != nil || id == "" {
			refused[key] = Invalid("the ID of the original is required", "id")
			continue
		}
		if id = c.Resolve(id); !id.Valid() {
			refused[key] = ErrNotFound
			continue
		}
		source[key] = id
		ids = append(ids, id)
	}
	slices.Sort(ids)
	found, state, err := o.store.Get(ctx, from.ID, slices.Compact(ids), nil)
	if err != nil {
		return nil, err
	}
	if in.IfFromInState != nil && *in.IfFromInState != state {
		return nil, &Error{Type: "stateMismatch"}
	}
	originals := map[ID]*T{}
	for i := range found {
		originals[o.idOf(&found[i])] = &found[i]
	}

	type ready struct {
		sent object
		v    *T
	}
	made := map[ID]ready{}
	find := func(ref ID) (ID, bool) { id, ok := c.created[ref]; return id, ok }
	for _, key := range sortedKeys(source) {
		original := originals[source[key]]
		if original == nil {
			refused[key] = ErrNotFound
			continue
		}
		sent, err := encode(original)
		if err != nil {
			return nil, err
		}
		for name := range sent {
			if o.props[name].server {
				delete(sent, name)
			}
		}
		for name, value := range in.Create[key] {
			p, known := o.props[name]
			switch {
			case name == "id":
			case isNull(value) && known && !p.server && !nullable(reflect.TypeFor[T]().FieldByIndex(p.index).Type):
				delete(sent, name) // the copy does not have it
			default:
				sent[name] = value
			}
		}
		v, err := o.build(sent, find)
		if err == nil && prepare != nil {
			err = prepare(ctx, Copy[T]{from.ID, to.ID, original, v})
		}
		if e, ok := errors.AsType[*Error](err); ok {
			refused[key] = e
		} else if err != nil {
			return nil, err
		} else {
			made[key] = ready{sent, v}
		}
	}

	var s *setter[T]
	var answer jsontext.Value
	err = o.write(context.WithValue(ctx, isCopyKey{}, true), to.ID, func(tx Tx[T]) (err error) {
		s = &setter[T]{ctx: ctx, o: o, c: c, tx: tx, created: map[ID]ID{}, out: setResult{NotCreated: maps.Clone(refused)}}
		if s.out.OldState, err = tx.State(); err != nil {
			return err
		}
		if in.IfInState != nil && *in.IfInState != s.out.OldState {
			return &Error{Type: "stateMismatch"}
		}
		for _, key := range sortedKeys(made) {
			v := *made[key].v // a repeated transaction starts from the same object
			now, err := s.add(key, &v, made[key].sent)
			if refused, err := s.outcome(err); err != nil {
				return err
			} else if refused != nil {
				put(&s.out.NotCreated, key, refused)
			} else {
				put(&s.out.Created, key, now)
			}
		}
		if s.out.NewState, err = tx.State(); err != nil {
			return err
		}
		if len(s.out.NotCreated) == 0 {
			s.out.NotCreated = nil
		}
		answer, err = withNulls(struct {
			From       ID            `json:"fromAccountId"`
			AccountID  ID            `json:"accountId"`
			OldState   State         `json:"oldState"`
			NewState   State         `json:"newState"`
			Created    map[ID]object `json:"created"`
			NotCreated map[ID]*Error `json:"notCreated"`
		}{from.ID, to.ID, s.out.OldState, s.out.NewState, s.out.Created, s.out.NotCreated})
		return err
	})
	if err != nil {
		if o.separate && s != nil && s.changed {
			c.server.Changed(to.ID)
			c.report(err)
			return nil, &Error{Type: "serverPartialFail"}
		}
		return nil, err
	}
	if s == nil {
		return nil, fmt.Errorf("the store of %s did not run the function passed to Write", name)
	}
	maps.Copy(c.created, s.created)
	if s.out.OldState != s.out.NewState {
		c.server.Changed(to.ID)
	}
	if in.DestroyOriginal && len(s.created) > 0 {
		var gone []ID
		for key := range s.created {
			gone = append(gone, source[key])
		}
		slices.Sort(gone)
		args := map[string]any{"accountId": from.ID, "destroy": slices.Compact(gone)}
		if in.DestroyInState != nil {
			args["ifInState"] = *in.DestroyInState
		}
		if err := c.Then(name+"/set", args); err != nil {
			return nil, err
		}
	}
	return answer, nil
}
