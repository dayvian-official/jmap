package mail

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"strings"
	"unicode"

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
	maxSnippet  = 255 // bytes
	maxSearched = 1 << 18
)

// terms collects the words that a filter looks for in the subject and the text.
func terms(f *jmap.Filter[EmailFilter], subject, body *[][]rune) {
	if f == nil || f.Operator == "NOT" {
		return
	}
	for i := range f.Conditions {
		terms(&f.Conditions[i], subject, body)
	}
	add := func(to *[][]rune, s string) {
		for _, w := range Words(s) {
			if len(*to) < maxTerms {
				*to = append(*to, lower([]rune(clean(w))))
			}
		}
	}
	add(subject, f.Condition.Text)
	add(subject, f.Condition.Subject)
	add(body, f.Condition.Text)
	add(body, f.Condition.Body)
}

func lower(r []rune) []rune {
	out := make([]rune, len(r))
	for i, c := range r {
		out[i] = unicode.ToLower(c)
	}
	return out
}

// match returns the length of the longest term at the start of r, or 0.
func match(r []rune, terms [][]rune) int {
	longest := 0
next:
	for _, t := range terms {
		if len(t) <= longest || len(t) > len(r) {
			continue
		}
		for i := range t {
			if r[i] != t[i] {
				continue next
			}
		}
		longest = len(t)
	}
	return longest
}

// highlight returns HTML with the terms marked, or nil if there are none in s.
// A limit above 0 is the maximum size, and gives the piece around the first
// match.
func highlight(s string, terms [][]rune, limit int) any {
	r := []rune(s)
	low := lower(r)
	first := -1
	for i := range low {
		if match(low[i:], terms) > 0 {
			first = i
			break
		}
	}
	if first < 0 {
		return nil
	}
	from := 0
	if limit > 0 && first > 40 {
		from = first - 40
		for i := from; i < first; i++ { // start at a word
			if r[i] == ' ' {
				from = i + 1
				break
			}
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
	for i := from; i < len(r); {
		n := match(low[i:], terms)
		piece := escape(string(r[i : i+max(n, 1)]))
		if n > 0 {
			piece = "<mark>" + piece + "</mark>"
		}
		if !add(piece) {
			break
		}
		i += max(n, 1)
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
	var subject, body [][]rune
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
				out.Subject = highlight(parseText(raw), subject, 0)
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
