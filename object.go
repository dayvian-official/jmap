package jmap

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"iter"
	"reflect"
	"slices"
	"strings"
)

// Defaulter is implemented by *T if some properties do not start at the zero
// value. SetDefaults runs on a new object before the client's values are read,
// and gives the value of a property that a client resets.
type Defaulter interface{ SetDefaults() }

// kind describes the struct behind an object type.
type kind struct {
	id    []int
	props map[string]property
	other []int // the map with all other properties, or nil
}

type property struct {
	index             []int
	server, immutable bool
}

type object = map[string]jsontext.Value

var idType = reflect.TypeFor[ID]()

func describe(t reflect.Type) kind {
	if t.Kind() != reflect.Struct {
		panic(fmt.Sprintf("jmap: %v is not a struct", t))
	}
	k := kind{props: map[string]property{}}
	for _, f := range reflect.VisibleFields(t) {
		tag := f.Tag.Get("json")
		if f.Anonymous || !f.IsExported() || tag == "-" {
			continue
		}
		if len(f.Index) > 1 {
			panic(fmt.Sprintf("jmap: %v embeds a struct, which is not supported", t))
		}
		name, options, _ := strings.Cut(tag, ",")
		if name == "" && slices.Contains(strings.Split(options, ","), "embed") {
			if f.Type.Kind() != reflect.Map || f.Type.Elem() != reflect.TypeFor[jsontext.Value]() || k.other != nil {
				panic(fmt.Sprintf("jmap: %v.%s can only be one map[string]jsontext.Value", t, f.Name))
			}
			k.other = f.Index
			continue
		}
		if name == "" {
			name = f.Name
		}
		p := property{index: f.Index}
		switch v := f.Tag.Get("jmap"); v {
		case "":
		case "server":
			p.server = true
		case "immutable":
			p.immutable = true
		default:
			panic(fmt.Sprintf("jmap: %v.%s has the unknown tag jmap:%q", t, f.Name, v))
		}
		if name == "id" {
			if f.Type != idType {
				panic(fmt.Sprintf("jmap: %v.%s must have type jmap.ID", t, f.Name))
			}
			k.id, p.server = f.Index, true
		}
		k.props[name] = p
	}
	if k.id == nil {
		panic(fmt.Sprintf("jmap: %v needs a field ID jmap.ID with the tag `json:\"id\"`", t))
	}
	return k
}

func encode(v any) (object, error) {
	b, err := json.Marshal(v, json.Deterministic(true))
	if err != nil {
		return nil, err
	}
	var o object
	err = json.Unmarshal(b, &o)
	return o, err
}

func isNull(v jsontext.Value) bool { return v == nil || v.Kind() == 'n' }

// same compares two values. A missing value equals null.
func same(a, b jsontext.Value) bool {
	if isNull(a) || isNull(b) {
		return isNull(a) && isNull(b)
	}
	a, b = a.Clone(), b.Clone()
	return a.Canonicalize() == nil && b.Canonicalize() == nil && bytes.Equal(a, b)
}

func sortedKeys[K ~string, V any](m map[K]V) []K {
	keys := make([]K, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// lookup finds the ID behind a creation ID.
type lookup func(ID) (ID, bool)

// assign stores values in the struct that v points to and returns the names
// of the properties that were refused.
func (k kind) assign(v reflect.Value, values object, find lookup) (bad []string) {
	for _, name := range sortedKeys(values) {
		p, ok := k.props[name]
		if !ok {
			if k.other == nil {
				bad = append(bad, name)
			} else {
				value := values[name]
				if isNull(value) {
					value = nil
				}
				k.setOther(v, name, value)
			}
			continue
		}
		field, raw := v.Elem().FieldByIndex(p.index), values[name]
		field.SetZero()
		if isNull(raw) && !nullable(field.Type()) {
			bad = append(bad, name)
			continue
		}
		one, err := json.Marshal(object{name: raw})
		if err == nil {
			err = json.Unmarshal(one, v.Interface(), json.RejectUnknownMembers(true))
		}
		if err != nil || !resolveIDs(field, find) {
			bad = append(bad, name)
		}
	}
	return bad
}

// setOther stores a property that the struct has no field for. The map is
// replaced, because a store may still use the old one. A nil value removes the
// property.
func (k kind) setOther(v reflect.Value, name string, value jsontext.Value) {
	field := v.Elem().FieldByIndex(k.other)
	m := reflect.MakeMap(field.Type())
	for key, val := range field.Seq2() {
		m.SetMapIndex(key, val)
	}
	var val reflect.Value // the zero Value deletes the key
	if value != nil {
		val = reflect.ValueOf(value.Clone())
	}
	m.SetMapIndex(reflect.ValueOf(name).Convert(field.Type().Key()), val)
	if m.Len() == 0 {
		field.SetZero()
		return
	}
	field.Set(m)
}

func nullable(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Map, reflect.Interface, reflect.Struct:
		return true
	}
	return false
}

// resolveIDs replaces creation references inside v and reports whether all
// IDs in it are valid.
func resolveIDs(v reflect.Value, find lookup) bool {
	if v.Type() == idType {
		id := ID(v.String())
		if ref, ok := strings.CutPrefix(string(id), "#"); ok {
			if id, ok = find(ID(ref)); !ok {
				return false
			}
			v.SetString(string(id))
		}
		return id.Valid()
	}
	switch v.Kind() {
	case reflect.Pointer:
		return v.IsNil() || resolveIDs(v.Elem(), find)
	case reflect.Slice, reflect.Array:
		if !holdsIDs(v.Type().Elem(), nil) {
			return true
		}
		for i := range v.Len() {
			if !resolveIDs(v.Index(i), find) {
				return false
			}
		}
	case reflect.Map:
		if v.IsNil() || !holdsIDs(v.Type().Key(), nil) && !holdsIDs(v.Type().Elem(), nil) {
			return true
		}
		out := reflect.MakeMapWithSize(v.Type(), v.Len())
		for key, val := range v.Seq2() {
			k, e := reflect.New(key.Type()).Elem(), reflect.New(val.Type()).Elem()
			k.Set(key)
			e.Set(val)
			if !resolveIDs(k, find) || !resolveIDs(e, find) {
				return false
			}
			out.SetMapIndex(k, e)
		}
		v.Set(out)
	case reflect.Struct:
		for i := range v.NumField() {
			f := v.Type().Field(i)
			if !f.IsExported() || !holdsIDs(f.Type, nil) {
				continue
			}
			// An empty ID in a nested struct is a property that was left out.
			if f.Type == idType && v.Field(i).Len() == 0 {
				continue
			}
			if !resolveIDs(v.Field(i), find) {
				return false
			}
		}
	}
	return true
}

// holdsIDs reports whether values of type t can contain an ID.
func holdsIDs(t reflect.Type, seen []reflect.Type) bool {
	if t == idType {
		return true
	}
	if slices.Contains(seen, t) {
		return false
	}
	seen = append(seen, t)
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Array:
		return holdsIDs(t.Elem(), seen)
	case reflect.Map:
		return holdsIDs(t.Key(), seen) || holdsIDs(t.Elem(), seen)
	case reflect.Struct:
		for i := range t.NumField() {
			if f := t.Field(i); f.IsExported() && holdsIDs(f.Type, seen) {
				return true
			}
		}
	}
	return false
}

type patch struct {
	path  string
	value jsontext.Value
}

func badPatch(description string) *Error {
	return &Error{Type: "invalidPatch", Description: description}
}

// applyPatch returns the properties of o that the patches touch, with their
// new value. A nil value removes the property (RFC 8620, section 5.3).
func applyPatch(o object, patches []patch) (object, error) {
	groups := map[string][]patch{}
	whole := map[string]bool{}
	for _, p := range patches {
		token, rest, deeper := strings.Cut(p.path, "/")
		name, ok := unescape(token)
		if !ok {
			return nil, badPatch("a path is not a valid JSON Pointer")
		}
		whole[name] = whole[name] || !deeper
		groups[name] = append(groups[name], patch{rest, p.value})
	}
	out := object{}
	for name, group := range groups {
		if whole[name] {
			if len(group) > 1 {
				return nil, badPatch("one path is the start of another")
			}
			out[name] = group[0].value
			if isNull(group[0].value) {
				out[name] = nil
			}
			continue
		}
		if o[name].Kind() != '{' {
			return nil, badPatch("a path goes through something that is not an object")
		}
		var inner object
		if err := json.Unmarshal(o[name], &inner); err != nil {
			return nil, err
		}
		changed, err := applyPatch(inner, group)
		if err != nil {
			return nil, err
		}
		for k, v := range changed {
			if v == nil {
				delete(inner, k)
			} else {
				inner[k] = v
			}
		}
		if out[name], err = json.Marshal(inner, json.Deterministic(true)); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// creationRefs yields every string in v that looks like a creation reference.
// Too many is harmless, because it only affects the order.
func creationRefs(v jsontext.Value) iter.Seq[ID] {
	return func(yield func(ID) bool) {
		d := jsontext.NewDecoder(bytes.NewReader(v))
		for {
			t, err := d.ReadToken()
			if err != nil {
				return
			}
			if t.Kind() != '"' {
				continue
			}
			if ref, ok := strings.CutPrefix(t.String(), "#"); ok && !yield(ID(ref)) {
				return
			}
		}
	}
}
