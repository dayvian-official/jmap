// Package jsobject checks objects of JSContact (RFC 9553) and JSCalendar, which
// share their rules about types, names and values.
package jsobject

import (
	"fmt"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/dayvian-official/jmap"
)

// Problem is something in an object that the standard does not allow.
type Problem struct {
	Property string // of the outer object
	Path     string // to the place, such as "emails/e1/address"
	Text     string
}

func (p Problem) String() string { return p.Path + " " + p.Text }

// Check walks through a struct and returns what is wrong with it. The names of
// the Go types are those of the standard, because "@type" must be the same. A
// field can have the tag `js` with these rules, separated by commas:
//
//	required      the value is not empty
//	uri           a URI (RFC 3986)
//	language      a language tag (RFC 5646)
//	min=1 max=9   the range of a number that is there
//	enum=a|b      one of these or a value of a vendor, also for the keys of a map
//	form=x        what the function x in Forms accepts, also for the keys of a map
//	type=A|B      the values of "@type", if it is not the name of the Go type.
//	              With "*" it can be anything
//
// more checks what a tag cannot say. It gets a pointer to each struct, and
// returns the property and what is wrong with it, or two empty texts.
//
// A list or map with the rule "filled" cannot be there and be empty.
func Check(v any, more func(v any) (property, text string)) []Problem {
	c := checker{more: more}
	c.object(reflect.ValueOf(v).Elem(), nil)
	// Maps have no order, and the same mistake must give the same answer.
	slices.SortFunc(c.found, func(a, b Problem) int { return strings.Compare(a.String(), b.String()) })
	return c.found
}

// Forms are more forms that a text can have, by the name that a tag uses. Only
// change it in an init function.
var Forms = map[string]func(string) bool{"zone": IsTimeZone, "id": func(s string) bool { return jmap.ID(s).Valid() }}

type checker struct {
	more  func(any) (string, string)
	found []Problem
}

func (c *checker) add(path []string, text string) {
	c.found = append(c.found, Problem{path[0], strings.Join(path, "/"), text})
}

func (c *checker) object(v reflect.Value, path []string) {
	t := v.Type()
	at := func(name string) []string { return append(slices.Clone(path), name) }
	var names []string
	var other reflect.Value
	for i := range t.NumField() {
		f := t.Field(i)
		name, options, _ := strings.Cut(f.Tag.Get("json"), ",")
		switch {
		case !f.IsExported() || name == "-":
			continue
		case options == "embed":
			other = v.Field(i)
			continue
		}
		names = append(names, name)
		rules := parse(f.Tag.Get("js"))
		if name == "@type" {
			allowed := []string{t.Name()}
			if rules.types != nil {
				allowed = rules.types
			}
			if s := v.Field(i).String(); s != "" && !slices.Contains(allowed, s) && allowed[0] != "*" {
				c.add(at(name), "must be "+strings.Join(allowed, " or "))
			}
			continue
		}
		c.value(v.Field(i), at(name), rules)
	}
	if other.IsValid() {
		for _, key := range other.MapKeys() {
			if text := badName(key.String(), names); text != "" {
				c.add(at(key.String()), text)
			}
		}
	}
	if name, text := c.more(v.Addr().Interface()); text != "" {
		c.add(at(name), text)
	}
}

func (c *checker) value(v reflect.Value, path []string, r rules) {
	if v.IsZero() {
		if r.required {
			c.add(path, "is required")
		}
		return
	}
	if r.filled && (v.Kind() == reflect.Slice || v.Kind() == reflect.Map) && v.Len() == 0 {
		c.add(path, "is empty")
		return
	}
	switch v.Kind() {
	case reflect.Pointer:
		// An object that is there but empty is checked too.
		if isObject(v.Type().Elem()) {
			c.object(v.Elem(), path)
		} else if v.Elem().Kind() == reflect.String {
			if text := r.text(v.Elem().String()); text != "" {
				c.add(path, text)
			}
		}
	case reflect.Struct:
		if isObject(v.Type()) {
			c.object(v, path)
		}
	case reflect.Slice:
		for i := range v.Len() {
			at := append(slices.Clone(path), strconv.Itoa(i))
			if one := v.Index(i); one.Kind() == reflect.Struct {
				c.object(one, at)
			} else if one.IsZero() && r.min != nil && *r.min > 0 {
				c.add(at, "is out of range")
			} else {
				c.value(one, at, rules{min: r.min, max: r.max, enum: r.enum, form: r.form})
			}
		}
	case reflect.Map:
		for key, val := range v.Seq2() {
			at := append(slices.Clone(path), key.String())
			if text := r.text(key.String()); text != "" {
				c.add(at, text)
			}
			if val.Kind() == reflect.Struct {
				one := reflect.New(val.Type()).Elem() // more wants a pointer
				one.Set(val)
				c.object(one, at)
			}
		}
	case reflect.Int64:
		if n := v.Int(); r.min != nil && n < *r.min || r.max != nil && n > *r.max {
			c.add(path, "is out of range")
		}
	case reflect.String:
		if text := r.text(v.String()); text != "" {
			c.add(path, text)
		}
	}
}

// isObject leaves out the dates of package jmap.
func isObject(t reflect.Type) bool {
	return t.Kind() == reflect.Struct && t.PkgPath() != reflect.TypeFor[jmap.UTCDate]().PkgPath()
}

type rules struct {
	required, uri, language bool
	filled                  bool
	form                    string
	min, max                *int64
	enum, types             []string
}

func parse(tag string) (r rules) {
	for rule := range strings.SplitSeq(tag, ",") {
		name, value, _ := strings.Cut(rule, "=")
		number := func() *int64 {
			n, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				panic(err)
			}
			return &n
		}
		switch name {
		case "":
		case "required":
			r.required = true
		case "uri":
			r.uri = true
		case "language":
			r.language = true
		case "filled":
			r.filled = true
		case "form":
			if r.form = value; Forms[value] == nil {
				panic("jsobject: unknown form " + value)
			}
		case "min":
			r.min = number()
		case "max":
			r.max = number()
		case "enum":
			r.enum = strings.Split(value, "|")
		case "type":
			r.types = strings.Split(value, "|")
		default:
			panic(fmt.Sprintf("jsobject: unknown rule %q", rule))
		}
	}
	return r
}

func (r rules) text(s string) string {
	switch {
	case r.uri && !IsURI(s):
		return "is not a URI"
	case r.language && !IsLanguage(s):
		return "is not a language tag"
	case r.form != "" && !Forms[r.form](s):
		return "is not valid"
	case r.enum != nil && !slices.Contains(r.enum, s) && !IsVendor(s):
		return "is not a known value"
	}
	return ""
}

// badName says what is wrong with the name of a property that the struct does
// not have. Unknown names are allowed, because they can come from a newer
// version of the standard.
func badName(name string, known []string) string {
	if name == "extra" {
		return "is a reserved name"
	}
	for _, k := range known {
		if strings.EqualFold(k, name) {
			return "must be written as " + k
		}
	}
	plain := name != "" && !strings.ContainsFunc(name, func(r rune) bool { return r != '@' && !isAlnum(r) })
	if !plain && !IsVendor(name) {
		return "is not a valid name"
	}
	return ""
}

func isAlnum(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'
}

// IsVendor reports whether s is a name or value that a vendor made up, such as
// "example.com:color".
func IsVendor(s string) bool {
	prefix, name, ok := strings.Cut(s, ":")
	if !ok || name == "" || strings.ContainsFunc(name, func(r rune) bool { return unicode.IsControl(r) && r != '\t' || strings.ContainsRune(`"/~`, r) }) {
		return false
	}
	for label := range strings.SplitSeq(prefix, ".") {
		if label == "" || label[0] == '-' || label[len(label)-1] == '-' ||
			strings.ContainsFunc(label, func(r rune) bool { return r != '-' && r < 0x80 && !isAlnum(r) }) {
			return false
		}
	}
	return true
}

// IsURI reports whether s is a URI with a scheme.
func IsURI(s string) bool {
	if strings.ContainsFunc(s, func(r rune) bool { return r <= ' ' || r >= 0x7f || strings.ContainsRune("<>\"{}|\\^`", r) }) {
		return false
	}
	u, err := url.Parse(s)
	return err == nil && u.Scheme != "" && len(s) > len(u.Scheme)+1
}

// IsLanguage reports whether s looks like a language tag. It does not look up
// whether the language exists.
func IsLanguage(s string) bool {
	for i, part := range strings.Split(s, "-") {
		if part == "" || len(part) > 8 || strings.ContainsFunc(part, func(r rune) bool { return !isAlnum(r) || i == 0 && r <= '9' }) {
			return false
		}
	}
	return true
}

// IsTimeZone reports whether a text looks like a name of the IANA database, such
// as "Europe/Amsterdam". It does not look it up.
func IsTimeZone(s string) bool {
	for part := range strings.SplitSeq(s, "/") {
		if part == "" || strings.ContainsFunc(part, func(r rune) bool { return !isAlnum(r) && !strings.ContainsRune("_+-", r) }) {
			return false
		}
	}
	return len(s) <= 255
}
