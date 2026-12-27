package jmap

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"strings"
	"unicode"
)

// Set is a list in which the order does not matter. JMAP writes it as an object
// in which every value is true.
type Set[K ~string] map[K]bool

// SetOf returns a set with these members.
func SetOf[K ~string](members ...K) Set[K] {
	s := make(Set[K], len(members))
	for _, m := range members {
		s[m] = true
	}
	return s
}

// UnmarshalJSON implements [json.Unmarshaler].
func (s *Set[K]) UnmarshalJSON(b []byte) error {
	var m map[K]jsontext.Value
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	*s = make(Set[K], len(m))
	for k, v := range m {
		if v.Kind() != 't' {
			return fmt.Errorf("the value of %q is not true", k)
		}
		(*s)[k] = true
	}
	return nil
}

// Shares says who may do what with an object that is shared, by the ID of a
// principal (RFC 9670). R is a struct with the rights. JMAP writes it as null if
// it is empty.
type Shares[R any] map[ID]R

// MarshalJSON implements [json.Marshaler].
func (s Shares[R]) MarshalJSON() ([]byte, error) {
	if len(s) == 0 {
		return []byte("null"), nil
	}
	return json.Marshal(map[ID]R(s), json.Deterministic(true))
}

// Words splits a text that someone looks for. Every word must be found, and a
// piece in single or double quotes counts as one word (RFC 8621, section
// 4.4.1).
func Words(search string) []string {
	var out []string
	r := []rune(search)
	for i := 0; i < len(r); {
		if unicode.IsSpace(r[i]) {
			i++
			continue
		}
		var w strings.Builder
		if q := r[i]; (q == '"' || q == '\'') && closes(r[i+1:], q) {
			for i++; r[i] != q; i++ {
				if r[i] == '\\' {
					i++
				}
				w.WriteRune(r[i])
			}
			i++
		} else {
			for ; i < len(r) && !unicode.IsSpace(r[i]); i++ {
				w.WriteRune(r[i])
			}
		}
		if s := strings.TrimSpace(w.String()); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// closes reports whether a quote ends, which an apostrophe does not.
func closes(r []rune, q rune) bool {
	for i := 0; i < len(r); i++ {
		if r[i] == '\\' {
			i++
		} else if r[i] == q {
			return true
		}
	}
	return false
}
