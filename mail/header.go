package mail

import (
	netmail "net/mail"
	"strings"
	"unicode/utf8"

	"github.com/dayvian-official/jmap"
)

// Header is one header field.
type Header struct {
	Name string `json:"name"`
	// Value is everything behind the colon, including line breaks inside it.
	Value string `json:"value"`
}

// Address is a person or place that mail comes from or goes to.
type Address struct {
	Name  *string `json:"name"`
	Email string  `json:"email"`
}

// AddressGroup is a list of addresses with a name, or without one for addresses
// that are in no group.
type AddressGroup struct {
	Name      *string   `json:"name"`
	Addresses []Address `json:"addresses"`
}

// The parsed forms of a header field (RFC 8621, section 4.1.2).
const (
	formRaw        = "Raw"
	formText       = "Text"
	formAddresses  = "Addresses"
	formGroups     = "GroupedAddresses"
	formMessageIDs = "MessageIds"
	formDate       = "Date"
	formURLs       = "URLs"
)

// forms has the only parsed form of every field that RFC 5322 and RFC 2369
// define. Any other field may be read in all forms.
var forms = map[string]string{
	"subject": formText, "comments": formText, "keywords": formText,
	"from": formAddresses, "sender": formAddresses, "reply-to": formAddresses,
	"to": formAddresses, "cc": formAddresses, "bcc": formAddresses,
	"resent-from": formAddresses, "resent-sender": formAddresses, "resent-reply-to": formAddresses,
	"resent-to": formAddresses, "resent-cc": formAddresses, "resent-bcc": formAddresses,
	"message-id": formMessageIDs, "in-reply-to": formMessageIDs, "references": formMessageIDs,
	"resent-message-id": formMessageIDs,
	"date":              formDate, "resent-date": formDate,
	"list-help": formURLs, "list-unsubscribe": formURLs, "list-subscribe": formURLs,
	"list-post": formURLs, "list-owner": formURLs, "list-archive": formURLs,
	"return-path": formRaw, "received": formRaw,
}

// field is a property that stands for a header field.
type field struct {
	name string // as the client wrote it
	form string
	all  bool
}

func (f field) key() string { return strings.ToLower(f.name) }

var shortFields = map[string]field{
	"messageId":  {"Message-ID", formMessageIDs, false},
	"inReplyTo":  {"In-Reply-To", formMessageIDs, false},
	"references": {"References", formMessageIDs, false},
	"sender":     {"Sender", formAddresses, false},
	"from":       {"From", formAddresses, false},
	"to":         {"To", formAddresses, false},
	"cc":         {"Cc", formAddresses, false},
	"bcc":        {"Bcc", formAddresses, false},
	"replyTo":    {"Reply-To", formAddresses, false},
	"subject":    {"Subject", formText, false},
	"sentAt":     {"Date", formDate, false},
}

// parseField reads a property such as "header:To:asAddresses:all".
func parseField(property string) (field, bool) {
	rest, ok := strings.CutPrefix(property, "header:")
	if !ok {
		return field{}, false
	}
	parts := strings.Split(rest, ":")
	f := field{name: parts[0], form: formRaw}
	if !validFieldName(f.name) {
		return f, false
	}
	parts = parts[1:]
	if len(parts) > 0 && strings.HasPrefix(parts[0], "as") {
		f.form, parts = parts[0][2:], parts[1:]
	}
	if len(parts) > 0 && parts[0] == "all" {
		f.all, parts = true, parts[1:]
	}
	if len(parts) > 0 {
		return f, false
	}
	switch f.form {
	case formRaw:
		return f, true
	case formText, formAddresses, formGroups, formMessageIDs, formDate, formURLs:
		only, known := forms[f.key()]
		return f, !known || only == f.form || only == formAddresses && f.form == formGroups
	}
	return f, false
}

func validFieldName(s string) bool {
	for _, c := range []byte(s) {
		if c < 33 || c > 126 || c == ':' {
			return false
		}
	}
	return s != ""
}

// value returns what a client sees for this field.
func (f field) value(headers []Header, spend func(int) bool) any {
	all := []any{}
	for _, h := range headers {
		if strings.EqualFold(h.Name, f.name) {
			if !spend(len(h.Value) + overhead) {
				return nil
			}
			all = append(all, parseForm(h.Value, f.form))
		}
	}
	switch {
	case f.all:
		return all
	case len(all) == 0:
		return nil
	}
	return all[len(all)-1]
}

func last(headers []Header, name string) (string, bool) {
	for i := len(headers) - 1; i >= 0; i-- {
		if strings.EqualFold(headers[i].Name, name) {
			return headers[i].Value, true
		}
	}
	return "", false
}

func parseForm(raw, form string) any {
	switch form {
	case formText:
		return parseText(raw)
	case formAddresses:
		return parseAddresses(raw)
	case formGroups:
		return parseGroups(raw)
	case formMessageIDs:
		return orNull(parseMessageIDs(raw))
	case formURLs:
		return orNull(parseURLs(raw))
	case formDate:
		if d := parseDate(raw); d != nil {
			return d
		}
		return nil
	}
	return raw
}

// orNull keeps a list that is not there from becoming an empty one.
func orNull[T any](list []T) any {
	if list == nil {
		return nil
	}
	return list
}

func unfold(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || r == 0 {
			return -1
		}
		return r
	}, s)
}

func parseText(raw string) string {
	return clean(strings.TrimLeft(decodeWords(unfold(raw)), " "))
}

// encodedWord is a piece of text such as =?UTF-8?Q?caf=C3=A9?= (RFC 2047).
type encodedWord struct {
	charset string
	bytes   []byte
}

func parseWord(token string) (w encodedWord, ok bool) {
	if len(token) < 8 || !strings.HasPrefix(token, "=?") || !strings.HasSuffix(token, "?=") {
		return w, false
	}
	parts := strings.Split(token[2:len(token)-2], "?")
	if len(parts) != 3 || parts[0] == "" {
		return w, false
	}
	w.charset, _, _ = strings.Cut(strings.ToLower(parts[0]), "*") // without the language
	switch parts[1] {
	case "B", "b":
		w.bytes = decodeBase64([]byte(parts[2]))
	case "Q", "q":
		w.bytes = decodeQuoted([]byte(parts[2]), true)
	default:
		return w, false
	}
	return w, true
}

// decodeWords decodes the encoded words in s. White space must be around them,
// and disappears between two of them.
func decodeWords(s string) string {
	if !strings.Contains(s, "=?") {
		return s
	}
	var out strings.Builder
	var pending encodedWord // words in the same charset are decoded together
	open := false
	finish := func() {
		if open {
			text, _ := decodeCharset(pending.bytes, pending.charset)
			out.WriteString(clean(text))
		}
		open = false
	}
	for len(s) > 0 {
		n := len(s) - len(strings.TrimLeft(s, " \t"))
		space := s[:n]
		s = s[n:]
		if n = strings.IndexAny(s, " \t"); n < 0 {
			n = len(s)
		}
		token := s[:n]
		s = s[n:]
		w, ok := parseWord(token)
		if !ok {
			finish()
			out.WriteString(space)
			out.WriteString(token)
			continue
		}
		if open && w.charset == pending.charset {
			pending.bytes = append(pending.bytes, w.bytes...)
			continue
		}
		if !open {
			out.WriteString(space)
		}
		finish()
		pending, open = w, true
	}
	finish()
	return out.String()
}

// scanner reads structured header fields. It accepts nearly everything, because
// mail in the wild often breaks the rules.
type scanner struct {
	s string
	i int
}

// comment reads "(...)", which may contain others.
func (p *scanner) comment() string {
	var b strings.Builder
	depth := 0
	for ; p.i < len(p.s); p.i++ {
		switch c := p.s[p.i]; {
		case c == '\\' && p.i+1 < len(p.s):
			p.i++
			b.WriteByte(p.s[p.i])
		case c == '(':
			if depth++; depth > 1 {
				b.WriteByte(c)
			}
		case c == ')':
			if depth--; depth == 0 {
				p.i++
				return b.String()
			}
			b.WriteByte(c)
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// quoted reads a text in double quotes and returns it without them.
func (p *scanner) quoted() string {
	var b strings.Builder
	for p.i++; p.i < len(p.s); p.i++ {
		switch c := p.s[p.i]; {
		case c == '\\' && p.i+1 < len(p.s):
			p.i++
			b.WriteByte(p.s[p.i])
		case c == '"':
			p.i++
			return b.String()
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// angle reads "<...>" without white space and comments.
func (p *scanner) angle() string {
	var b strings.Builder
	for p.i++; p.i < len(p.s); {
		switch c := p.s[p.i]; c {
		case '>':
			p.i++
			return b.String()
		case ' ', '\t':
			p.i++
		case '(':
			p.comment()
		case '"':
			from := p.i
			p.quoted()
			b.WriteString(p.s[from:p.i])
		default:
			b.WriteByte(c)
			p.i++
		}
	}
	return b.String()
}

// words is a phrase or a bare address, as it was written.
type words struct {
	parts []word
	space bool
}

type word struct {
	text, raw     string
	quoted, space bool // space before it
}

func (w *words) add(text, raw string, quoted bool) {
	w.parts = append(w.parts, word{text, raw, quoted, w.space && len(w.parts) > 0})
	w.space = false
}

// name returns the phrase as text, or nil if it is empty.
func (w words) name() *string {
	var out, run strings.Builder
	flush := func() {
		out.WriteString(decodeWords(run.String()))
		run.Reset()
	}
	for _, p := range w.parts {
		if p.space {
			run.WriteByte(' ')
		}
		if p.quoted {
			flush()
			out.WriteString(strings.TrimSpace(p.text))
			continue
		}
		run.WriteString(p.text)
	}
	flush()
	if s := strings.TrimSpace(clean(out.String())); s != "" {
		return &s
	}
	return nil
}

func (w words) address() string {
	at := false
	for _, p := range w.parts {
		at = at || !p.quoted && strings.Contains(p.raw, "@")
	}
	var b strings.Builder
	for _, p := range w.parts {
		if p.space && !at {
			b.WriteByte(' ')
		}
		b.WriteString(p.raw)
	}
	return clean(b.String())
}

// overhead is what one value takes in memory besides its text, about.
const overhead = 64

// maxList is the most addresses or message IDs that are read from one field.
const maxList = 10_000

func parseGroups(raw string) []AddressGroup {
	p := scanner{s: unfold(raw)}
	groups := []AddressGroup{}
	loose := false // the last group is for addresses without one
	inGroup := false
	count := 0
	add := func(a Address) {
		count++
		if !inGroup && !loose {
			groups = append(groups, AddressGroup{Addresses: []Address{}})
			loose = true
		}
		g := &groups[len(groups)-1]
		g.Addresses = append(g.Addresses, a)
	}
	var w words
	var comment string
	var done bool // an address in <> was read, so skip to the next one
	finish := func() {
		if !done && len(w.parts) > 0 {
			a := Address{Email: w.address()}
			if c := strings.TrimSpace(clean(decodeWords(comment))); c != "" {
				a.Name = &c
			}
			add(a)
		}
		w, comment, done = words{}, "", false
	}
	for p.i < len(p.s) && count < maxList {
		switch c := p.s[p.i]; c {
		case ' ', '\t':
			w.space = true
			p.i++
		case '(':
			comment = p.comment()
			w.space = true
		case '"':
			from := p.i
			text := p.quoted()
			w.add(text, p.s[from:p.i], true)
		case '<':
			email := p.angle()
			if strings.HasPrefix(email, "@") { // an old-style route
				if _, rest, ok := strings.Cut(email, ":"); ok {
					email = rest
				}
			}
			if !done {
				add(Address{w.name(), clean(email)})
			}
			done = true
		case ',':
			finish()
			p.i++
		case ';':
			finish()
			inGroup, loose = false, false
			p.i++
		case ':':
			p.i++
			if inGroup || done || len(w.parts) == 0 {
				w.add(":", ":", false)
				continue
			}
			groups = append(groups, AddressGroup{w.name(), []Address{}})
			count++
			inGroup, loose = true, false
			w, comment = words{}, ""
		case '[':
			from := p.i
			if n := strings.IndexByte(p.s[p.i:], ']'); n >= 0 {
				p.i += n + 1
			} else {
				p.i = len(p.s)
			}
			w.add(p.s[from:p.i], p.s[from:p.i], false)
		default:
			from := p.i
			for p.i++; p.i < len(p.s) && !strings.ContainsRune(" \t(\"<,;:[", rune(p.s[p.i])); p.i++ {
			}
			w.add(p.s[from:p.i], p.s[from:p.i], false)
		}
	}
	if count < maxList {
		finish()
	}
	return groups
}

func parseAddresses(raw string) []Address {
	out := []Address{}
	for _, g := range parseGroups(raw) {
		out = append(out, g.Addresses...)
	}
	return out
}

// parseAngles returns everything between "<" and ">".
func parseAngles(raw string) []string {
	p := scanner{s: unfold(raw)}
	var out []string
	for p.i < len(p.s) && len(out) < maxList {
		switch p.s[p.i] {
		case '(':
			p.comment()
		case '"':
			p.quoted()
		case '<':
			if s := clean(p.angle()); s != "" {
				out = append(out, s)
			}
		default:
			p.i++
		}
	}
	return out
}

func parseMessageIDs(raw string) []string { return parseAngles(raw) }

func parseURLs(raw string) []string { return parseAngles(raw) }

func parseDate(raw string) *jmap.Date {
	t, err := netmail.ParseDate(strings.TrimSpace(unfold(raw)))
	if err != nil || t.Year() < 0 || t.Year() > 9999 {
		return nil
	}
	if _, offset := t.Zone(); offset%60 != 0 || offset <= -24*3600 || offset >= 24*3600 {
		return nil
	}
	return &jmap.Date{Time: t}
}

// parameters reads a field such as Content-Type: a value and its parameters
// (RFC 2045 and RFC 2231).
func parameters(raw string) (value string, params map[string]string) {
	p := scanner{s: unfold(raw)}
	type piece struct {
		text    string
		encoded bool
	}
	pieces := map[string]map[int]piece{}
	read := func(stop string) string {
		var b strings.Builder
		for p.i < len(p.s) && !strings.ContainsRune(stop, rune(p.s[p.i])) {
			switch p.s[p.i] {
			case '(':
				p.comment()
			case '"':
				b.WriteString(p.quoted())
			default:
				b.WriteByte(p.s[p.i])
				p.i++
			}
		}
		return strings.TrimSpace(b.String())
	}
	value = strings.ToLower(read(";"))
	params = map[string]string{}
	for p.i < len(p.s) {
		p.i++ // the semicolon
		name := strings.ToLower(read(";="))
		if p.i >= len(p.s) || p.s[p.i] == ';' {
			continue
		}
		p.i++
		text := read(";")
		base, rest, split := strings.Cut(name, "*")
		if !split {
			if _, ok := params[name]; !ok && name != "" {
				params[name] = text
			}
			continue
		}
		number, encoded := strings.CutSuffix(rest, "*")
		n := 0
		if rest == "" {
			encoded = true
		} else {
			for _, c := range []byte(number) {
				if c < '0' || c > '9' || n > 1000 {
					n = -1
					break
				}
				n = n*10 + int(c-'0')
			}
		}
		if n < 0 {
			continue
		}
		if pieces[base] == nil {
			pieces[base] = map[int]piece{}
		}
		if _, ok := pieces[base][n]; !ok {
			pieces[base][n] = piece{text, encoded}
		}
	}
	for name, list := range pieces {
		first, ok := list[0]
		if !ok {
			continue
		}
		charset := ""
		if first.encoded {
			if parts := strings.SplitN(first.text, "'", 3); len(parts) == 3 {
				charset, first.text = parts[0], parts[2]
			}
			list[0] = first
		}
		var b []byte
		for n := 0; ; n++ {
			next, ok := list[n]
			if !ok {
				break
			}
			if next.encoded {
				b = append(b, unescapePercent(next.text)...)
			} else {
				b = append(b, next.text...)
			}
		}
		text, _ := decodeCharset(b, charset)
		params[name] = clean(text)
	}
	return value, params
}

func unescapePercent(s string) []byte {
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			hi, ok1 := unhex(s[i+1])
			lo, ok2 := unhex(s[i+2])
			if ok1 && ok2 {
				out = append(out, hi<<4|lo)
				i += 2
				continue
			}
		}
		out = append(out, s[i])
	}
	return out
}

func validUTF8(b []byte) string {
	s := strings.ReplaceAll(string(b), "\x00", "")
	if utf8.ValidString(s) {
		return s
	}
	return strings.ToValidUTF8(s, "\uFFFD")
}

// BaseSubject removes what replying, forwarding and mailing lists add to a
// subject, such as "Re:" and "[list]" (RFC 5256, section 2.1). Two messages in
// one conversation have the same base subject.
func BaseSubject(subject string) string {
	s := strings.Join(strings.Fields(subject), " ")
	for {
		before := s
		for len(s) >= 5 && strings.EqualFold(s[len(s)-5:], "(fwd)") {
			s = strings.TrimSpace(s[:len(s)-5])
		}
		rest := s
		for strings.HasPrefix(rest, "[") { // "[list] [other] Re[2]:"
			_, after, ok := strings.Cut(rest, "]")
			if !ok || strings.TrimSpace(after) == "" {
				break
			}
			rest = strings.TrimSpace(after)
		}
		for _, word := range []string{"re", "fwd", "fw"} {
			if len(rest) < len(word) || !strings.EqualFold(rest[:len(word)], word) {
				continue
			}
			after := strings.TrimSpace(rest[len(word):])
			if strings.HasPrefix(after, "[") {
				if _, x, ok := strings.Cut(after, "]"); ok {
					after = strings.TrimSpace(x)
				}
			}
			if after, ok := strings.CutPrefix(after, ":"); ok {
				rest = strings.TrimSpace(after)
				break
			}
		}
		if s = rest; s == before {
			return s
		}
	}
}
