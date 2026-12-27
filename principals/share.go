package principals

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/dayvian-official/jmap"
)

// CheckShares refuses a change of "shareWith" that the signed-in user may not
// make: without mayShare every change, and otherwise giving a right that this
// user does not have, or sharing with the owner of the account. mine is what the
// user may do with the object. R is a struct in which every field is a bool.
//
// Storage still has to check that each new principal exists.
func CheckShares[R comparable](ctx context.Context, account jmap.ID, mayShare bool, mine R, before, after jmap.Shares[R]) error {
	if maps.Equal(before, after) {
		return nil
	}
	if !mayShare {
		return jmap.ErrForbidden
	}
	var owner jmap.ID
	for _, a := range jmap.UserFrom(ctx).Accounts {
		if a.ID == account {
			owner = a.Owner.ID
		}
	}
	allowed := rights(mine)
	for id, now := range after {
		was, known := before[id]
		if known && was == now {
			continue
		}
		if id == owner && owner != "" {
			return jmap.Invalid("the owner of the account already has all rights", "shareWith")
		}
		had := rights(was)
		for name, on := range rights(now) {
			if on && !had[name] && !allowed[name] {
				return &jmap.Error{Type: "forbidden", Description: "You cannot give a right that you do not have."}
			}
		}
	}
	return nil
}

// Change is what a change of "shareWith" means for one principal.
type Change[R any] struct {
	Principal jmap.ID
	Old, New  *R // nil if it is not shared
}

// Compare lists the principals whose rights changed, for making a
// [Notification] for each of them.
func Compare[R comparable](before, after jmap.Shares[R]) []Change[R] {
	ids := maps.Clone(after)
	if ids == nil {
		ids = jmap.Shares[R]{}
	}
	maps.Copy(ids, before)
	var out []Change[R]
	for _, id := range slices.Sorted(maps.Keys(ids)) {
		c := Change[R]{Principal: id}
		if r, ok := before[id]; ok {
			c.Old = &r
		}
		if r, ok := after[id]; ok {
			c.New = &r
		}
		if c.Old == nil || c.New == nil || *c.Old != *c.New {
			out = append(out, c)
		}
	}
	return out
}

// Rights are the rights in a [Notification]. JMAP writes it as null if it is nil.
type Rights map[string]bool

// MarshalJSON implements [json.Marshaler].
func (r Rights) MarshalJSON() ([]byte, error) {
	if r == nil {
		return []byte("null"), nil
	}
	return json.Marshal(map[string]bool(r), json.Deterministic(true))
}

// RightsOf makes the rights in a [Notification] from the struct of a type. It
// returns nil for a nil pointer.
func RightsOf[R comparable](r *R) Rights {
	if r == nil {
		return nil
	}
	return rights(*r)
}

func rights(r any) map[string]bool {
	v := reflect.ValueOf(r)
	out := map[string]bool{}
	for f, value := range v.Fields() {
		if value.Kind() != reflect.Bool {
			panic(fmt.Sprintf("principals: %v.%s is not a bool", v.Type(), f.Name))
		}
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "" {
			name = f.Name
		}
		out[name] = value.Bool()
	}
	return out
}
