package mail

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/dayvian-official/jmap"
)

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

const (
	maxTerms    = 50
	maxSnippet  = 255     // bytes
	maxSearched = 1 << 18 // bytes of the subject and of the text
)

// terms collects the words that a filter looks for in the subject and the text.
func terms(f *jmap.Filter[EmailFilter], subject, body *[]string) {
	if f == nil || f.Operator == "NOT" {
		return
	}
	for i := range f.Conditions {
		terms(&f.Conditions[i], subject, body)
	}
	add := func(to *[]string, s string) {
		for _, w := range Words(s) {
			if w = lower(clean(w)); w != "" && len(*to) < maxTerms {
				*to = append(*to, w)
			}
		}
	}
	add(subject, f.Condition.Text)
	add(subject, f.Condition.Subject)
	add(body, f.Condition.Text)
	add(body, f.Condition.Body)
}

// lower returns s in lower case. Every character keeps its size, so a place in
// the result is the same place in s.
func lower(s string) string {
	return strings.Map(func(r rune) rune {
		if l := unicode.ToLower(r); utf8.RuneLen(l) == utf8.RuneLen(r) {
			return l
		}
		return r
	}, s)
}

// finder finds terms in a text from left to right. It remembers where each term
// comes next, so the work does not depend on what the text and the terms are.
type finder struct {
	text  string
	terms []string
	next  []int
}

func newFinder(text string, terms []string) *finder {
	f := &finder{text, terms, make([]int, len(terms))}
	for i := range f.next {
		f.next[i] = -1
	}
	return f
}

// find returns the first match that starts at from or later. At the same place
// the longest term wins.
func (f *finder) find(from int) (at, length int) {
	at = len(f.text)
	for i, t := range f.terms {
		if f.next[i] < from {
			if n := strings.Index(f.text[from:], t); n >= 0 {
				f.next[i] = from + n
			} else {
				f.next[i] = len(f.text)
			}
		}
		if n := f.next[i]; n < at || n == at && n < len(f.text) && len(t) > length {
			at, length = n, len(t)
		}
	}
	return at, length
}

// highlight returns HTML with the terms marked, or nil if there are none in s.
// A limit above 0 is the maximum size, and gives the piece around the first
// match.
func highlight(s string, terms []string, limit int) any {
	s = strings.ToValidUTF8(s, "\uFFFD")
	f := newFinder(lower(s), terms)
	at, length := f.find(0)
	if length == 0 {
		return nil
	}
	from := 0
	if limit > 0 && at > 40 {
		from = at - 40
		for !utf8.RuneStart(s[from]) {
			from++
		}
		if n := strings.IndexByte(s[from:at], ' '); n >= 0 { // start at a word
			from += n + 1
		}
	}
	var out strings.Builder
	add := func(piece string) bool {
		if limit > 0 && out.Len()+len(piece) > limit {
			return false
		}
		out.WriteString(piece)
		return true
	}
	for from < len(s) {
		for from < at {
			_, n := utf8.DecodeRuneInString(s[from:])
			if !add(escape(s[from : from+n])) {
				return out.String()
			}
			from += n
		}
		if length == 0 || !add("<mark>"+escape(s[at:at+length])+"</mark>") {
			break
		}
		from = at + length
		at, length = f.find(from)
	}
	return out.String()
}

var escaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&#34;", "'", "&#39;")

func escape(s string) string { return escaper.Replace(s) }

func (m *server) snippets(ctx context.Context, c *jmap.Call) (any, error) {
	var in struct {
		AccountID *jmap.ID       `json:"accountId"`
		Filter    jsontext.Value `json:"filter"`
		EmailIDs  []jmap.ID      `json:"emailIds"`
	}
	if err := c.Decode(&in); err != nil {
		return nil, err
	}
	a, err := c.Account(in.AccountID)
	if err != nil {
		return nil, err
	}
	if in.EmailIDs == nil {
		return nil, &jmap.Error{Type: "invalidArguments", Description: "emailIds is required"}
	}
	if len(in.EmailIDs) > c.Limits().ObjectsInGet {
		return nil, jmap.ErrRequestTooLarge
	}
	filter, err := jmap.ParseFilter[EmailFilter](in.Filter)
	if err != nil {
		return nil, err
	}
	if err := (emails{m}).normalise(filter); err != nil {
		return nil, err
	}
	var subject, body []string
	terms(filter, &subject, &body)

	ids := []jmap.ID{}
	missing := map[jmap.ID]bool{}
	for _, id := range in.EmailIDs {
		id = c.Resolve(id)
		if !missing[id] && id.Valid() {
			ids = append(ids, id)
		}
		missing[id] = true
	}
	found, _, err := m.Emails.Get(ctx, a.ID, ids, []string{"blobId", "id", "subject"})
	if err != nil {
		return nil, err
	}
	type snippet struct {
		EmailID jmap.ID `json:"emailId"`
		Subject any     `json:"subject"`
		Preview any     `json:"preview"`
	}
	list := []snippet{}
	for _, e := range found {
		if err := ctx.Err(); err != nil {
			return nil, err // the client is gone
		}
		out := snippet{EmailID: e.ID}
		if len(subject)+len(body) > 0 {
			raw, err := m.load(ctx, a.ID, e.BlobID)
			if errors.Is(err, jmap.ErrNotFound) {
				continue
			}
			if err != nil {
				return nil, err
			}
			parsed, err := Parse(raw)
			if err != nil {
				parsed = broken(raw)
			}
			if raw, ok := last(parsed.Headers, "Subject"); ok {
				out.Subject = highlight(parseText(raw[:min(len(raw), maxSearched)]), subject, 0)
			}
			text := parsed.Text()
			if len(text) > maxSearched {
				text = strings.ToValidUTF8(text[:maxSearched], "")
			}
			out.Preview = highlight(collapse(text), body, maxSnippet)
		}
		delete(missing, e.ID)
		list = append(list, out)
	}
	return struct {
		AccountID jmap.ID   `json:"accountId"`
		List      []snippet `json:"list"`
		NotFound  any       `json:"notFound"`
	}{a.ID, list, orNull(nonEmpty(sortedKeys(missing)))}, nil
}

func nonEmpty[T any](list []T) []T {
	if len(list) == 0 {
		return nil
	}
	return list
}
