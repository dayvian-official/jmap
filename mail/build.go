package mail

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"mime"
	"mime/quotedprintable"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dayvian-official/jmap"
)

type object = map[string]jsontext.Value

func isNull(v jsontext.Value) bool { return v == nil || v.Kind() == 'n' }

func decode(raw jsontext.Value, v any) error {
	return json.Unmarshal(raw, v, json.RejectUnknownMembers(true))
}

// builder turns the Email that a client sends into a message (RFC 8621,
// section 4.6).
type builder struct {
	open    func(jmap.ID) ([]byte, error) // returns jmap.ErrNotFound for an unknown blob
	maxSize int64                         // of all files together

	values  map[string]bodyValue
	bad     []string // properties of the Email
	missing []jmap.ID
	size    int64
	err     error // of the server
}

type bodyValue struct {
	Value             string `json:"value"`
	IsEncodingProblem bool   `json:"isEncodingProblem"`
	IsTruncated       bool   `json:"isTruncated"`
}

// sentPart is a part as the client describes it.
type sentPart struct {
	fields      []line
	kind        string
	charset     string
	disposition string
	name        string
	params      map[string]string // others of the Content-Type
	cid         string
	subParts    []*sentPart
	multipart   bool
	content     []byte
	isText      bool // content comes from bodyValues
}

// line is a header field that is ready to be written.
type line struct{ name, value string }

// order of the usual fields. The others follow in alphabetical order.
var usual = []string{"date", "from", "sender", "reply-to", "to", "cc", "bcc", "subject", "message-id", "in-reply-to", "references"}

func (b *builder) build(sent object) ([]byte, error) {
	b.values = map[string]bodyValue{}
	seen := map[string]bool{}
	var lines []line
	for _, name := range sortedKeys(sent) {
		raw := sent[name]
		switch name {
		case "bodyStructure", "textBody", "htmlBody", "attachments":
			continue
		case "bodyValues":
			if isNull(raw) {
				continue
			}
			if decode(raw, &b.values) != nil {
				b.bad = append(b.bad, name)
			}
			for _, v := range b.values {
				if v.IsEncodingProblem || v.IsTruncated {
					b.bad = append(b.bad, name)
					break
				}
			}
			continue
		}
		f, ok := shortFields[name]
		if !ok {
			f, ok = parseField(name)
		}
		key := f.key()
		if !ok || seen[key] || strings.HasPrefix(key, "content-") || key == "mime-version" || key == "received" || key == "return-path" {
			b.bad = append(b.bad, name)
			continue
		}
		seen[key] = true
		values, err := formatField(f, raw)
		if err != nil {
			b.bad = append(b.bad, name)
			continue
		}
		for _, v := range values {
			lines = append(lines, line{f.name, v})
		}
	}
	root := b.structure(sent, seen)
	slices.Sort(b.bad)
	switch b.bad = slices.Compact(b.bad); {
	case b.err != nil:
		return nil, b.err
	case len(b.bad) > 0:
		return nil, jmap.Invalid("", b.bad...)
	case len(b.missing) > 0:
		slices.Sort(b.missing)
		return nil, &jmap.Error{Type: "blobNotFound", Extra: map[string]any{"notFound": slices.Compact(b.missing)}}
	case b.size > b.maxSize:
		return nil, &jmap.Error{Type: "tooLarge", Description: "The attachments are too large together."}
	}
	has := func(name string) bool {
		return slices.ContainsFunc(lines, func(l line) bool { return strings.EqualFold(l.name, name) })
	}
	if !has("Date") {
		lines = append(lines, line{"Date", " " + time.Now().UTC().Format(dateFormat)})
	}
	if !has("Message-ID") {
		lines = append(lines, line{"Message-ID", " <" + strings.ToLower(rand.Text()) + "@" + senderDomain(sent) + ">"})
	}
	rank := func(l line) int {
		if i := slices.Index(usual, strings.ToLower(l.name)); i >= 0 {
			return i
		}
		return len(usual)
	}
	slices.SortStableFunc(lines, func(x, y line) int { return rank(x) - rank(y) })

	var out bytes.Buffer
	for _, l := range lines {
		out.WriteString(l.name + ":" + l.value + "\r\n")
	}
	out.WriteString("MIME-Version: 1.0\r\n")
	if err := root.write(&out); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// senderDomain is only used in a new Message-ID.
func senderDomain(sent object) string {
	var from []Address
	if json.Unmarshal(sent["from"], &from) == nil && len(from) > 0 {
		if _, d, ok := strings.Cut(from[0].Email, "@"); ok && validDomain(d) {
			return strings.ToLower(d)
		}
	}
	return "localhost"
}

// structure reads the parts. If the client did not give a tree, it makes one.
func (b *builder) structure(sent object, seen map[string]bool) *sentPart {
	if raw := sent["bodyStructure"]; !isNull(raw) {
		for _, name := range []string{"textBody", "htmlBody", "attachments"} {
			if !isNull(sent[name]) {
				b.bad = append(b.bad, name)
			}
		}
		return b.part(raw, "bodyStructure", "", seen, 1)
	}
	list := func(name, kind string) []*sentPart {
		raw := sent[name]
		if isNull(raw) {
			return nil
		}
		var items []jsontext.Value
		if json.Unmarshal(raw, &items) != nil || kind != "" && len(items) != 1 || len(items) > maxParts {
			b.bad = append(b.bad, name)
			return nil
		}
		var out []*sentPart
		for _, item := range items {
			p := b.part(item, name, kind, nil, 1)
			if kind != "" && p.kind != kind || p.multipart {
				b.bad = append(b.bad, name)
			}
			out = append(out, p)
		}
		return out
	}
	text, htm, files := list("textBody", "text/plain"), list("htmlBody", "text/html"), list("attachments", "")
	var inline, other []*sentPart
	for _, f := range files {
		if f.cid != "" && f.disposition != "attachment" && htm != nil {
			inline = append(inline, f)
		} else {
			other = append(other, f)
		}
	}
	group := func(kind string, parts []*sentPart) []*sentPart {
		if len(parts) < 2 {
			return parts
		}
		return []*sentPart{{kind: "multipart/" + kind, multipart: true, subParts: parts}}
	}
	body := group("alternative", append(text, group("related", append(htm, inline...))...))
	if body == nil {
		body = []*sentPart{{kind: "text/plain", isText: true}}
	}
	return group("mixed", append(body, other...))[0]
}

func (b *builder) part(raw jsontext.Value, property, kind string, taken map[string]bool, depth int) *sentPart {
	p := &sentPart{kind: kind}
	refuse := func() *sentPart {
		b.bad = append(b.bad, property)
		return p
	}
	var in struct {
		PartID      *string          `json:"partId"`
		BlobID      *jmap.ID         `json:"blobId"`
		Size        *int64           `json:"size"`
		Name        *string          `json:"name"`
		Type        *string          `json:"type"`
		Charset     *string          `json:"charset"`
		Disposition *string          `json:"disposition"`
		ContentID   *string          `json:"cid"`
		Language    []string         `json:"language"`
		Location    *string          `json:"location"`
		SubParts    []jsontext.Value `json:"subParts"`
		Rest        object           `json:",embed"`
	}
	if raw.Kind() != '{' || json.Unmarshal(raw, &in) != nil || depth > maxPartDepth/2 {
		return refuse()
	}
	seen := map[string]bool{"content-transfer-encoding": true, "mime-version": true}
	for name := range taken {
		seen[name] = true
	}
	for name, set := range map[string]bool{
		"content-type":        in.Type != nil || in.Charset != nil,
		"content-disposition": in.Disposition != nil || in.Name != nil,
		"content-id":          in.ContentID != nil,
		"content-language":    in.Language != nil,
		"content-location":    in.Location != nil,
	} {
		seen[name] = seen[name] || set
	}
	for _, name := range sortedKeys(in.Rest) {
		f, ok := parseField(name)
		if !ok || seen[f.key()] {
			return refuse()
		}
		seen[f.key()] = true
		values, err := formatField(f, in.Rest[name])
		if err != nil {
			return refuse()
		}
		for _, v := range values {
			switch f.key() {
			case "content-type":
				t, params := parameters(v)
				p.kind, p.charset, p.name, p.params = t, params["charset"], params["name"], params
			case "content-disposition":
				d, params := parameters(v)
				p.disposition, p.name = d, params["filename"]
			case "content-id":
				if ids := parseAngles(v); len(ids) == 1 {
					p.cid = ids[0]
				}
			default:
				p.fields = append(p.fields, line{f.name, v})
			}
		}
	}
	set := func(to *string, from *string) {
		if from != nil {
			*to = *from
		}
	}
	set(&p.kind, in.Type)
	set(&p.charset, in.Charset)
	set(&p.disposition, in.Disposition)
	set(&p.name, in.Name)
	set(&p.cid, in.ContentID)
	p.kind, p.disposition = strings.ToLower(p.kind), strings.ToLower(p.disposition)
	if p.kind == "" {
		p.kind = "application/octet-stream"
		if in.PartID != nil {
			p.kind = "text/plain"
		}
		if in.SubParts != nil {
			p.kind = "multipart/mixed"
		}
	}
	if !validType(p.kind) || p.disposition != "" && !token(p.disposition) || p.charset != "" && !token(p.charset) ||
		hasControl(p.name) || utf8.RuneCountInString(p.name) > 255 || p.cid != "" && !validAngle(p.cid) {
		return refuse()
	}
	for _, l := range in.Language {
		if !token(l) {
			return refuse()
		}
	}
	if len(in.Language) > 0 {
		p.fields = append(p.fields, line{"Content-Language", " " + strings.Join(in.Language, ", ")})
	}
	if in.Location != nil {
		if !printable(*in.Location) || strings.Contains(*in.Location, " ") {
			return refuse()
		}
		p.fields = append(p.fields, line{"Content-Location", " " + *in.Location})
	}
	p.multipart = strings.HasPrefix(p.kind, "multipart/")
	if p.multipart {
		if in.PartID != nil || in.BlobID != nil || in.SubParts == nil || len(in.SubParts) == 0 || len(in.SubParts) > maxParts {
			return refuse()
		}
		for _, sub := range in.SubParts {
			p.subParts = append(p.subParts, b.part(sub, property, "", nil, depth+1))
		}
		return p
	}
	if len(in.SubParts) > 0 || (in.PartID != nil) == (in.BlobID != nil) {
		return refuse()
	}
	if in.PartID != nil {
		v, ok := b.values[*in.PartID]
		if !ok || in.Charset != nil || p.charset != "" || in.Size != nil || !strings.HasPrefix(p.kind, "text/") {
			return refuse()
		}
		p.isText, p.content = true, []byte(v.Value)
		return p
	}
	content, err := b.open(*in.BlobID)
	if errors.Is(err, jmap.ErrNotFound) {
		b.missing = append(b.missing, *in.BlobID)
		return p
	}
	if err != nil {
		b.err = err
		return p
	}
	b.size += int64(len(content))
	p.content = content
	return p
}

func (p *sentPart) write(out *bytes.Buffer) error {
	params := map[string]string{}
	for name, value := range p.params {
		if token(name) && name != "boundary" && name != "charset" && name != "name" {
			params[name] = value
		}
	}
	boundary := ""
	if p.multipart {
		boundary = "=_" + rand.Text() // cannot occur in quoted-printable or base64
		params["boundary"] = boundary
	}
	content, encoding := p.content, ""
	switch {
	case p.multipart:
	case p.isText:
		params["charset"] = "utf-8"
		content = crlf(content)
		if plainLines(content) {
			encoding = "7bit"
			break
		}
		encoding = "quoted-printable"
		var b bytes.Buffer
		w := quotedprintable.NewWriter(&b)
		_, _ = w.Write(content) // a Buffer accepts everything
		_ = w.Close()
		content = b.Bytes()
	case strings.HasPrefix(p.kind, "message/"):
		// RFC 2046 does not allow another encoding for a message.
		encoding = "8bit"
		if plainLines(content) {
			encoding = "7bit"
		}
	default:
		encoding = "base64"
		content = wrapBase64(content)
	}
	if p.charset != "" {
		params["charset"] = p.charset
	}
	if p.name != "" && p.disposition == "" {
		params["name"] = p.name
	}
	value := mime.FormatMediaType(p.kind, params)
	if value == "" {
		return jmap.Invalid("the type or name of a part cannot be written")
	}
	out.WriteString("Content-Type: " + foldParams(value) + "\r\n")
	if p.disposition != "" {
		params := map[string]string{}
		if p.name != "" {
			params["filename"] = p.name
		}
		value := mime.FormatMediaType(p.disposition, params)
		if value == "" {
			return jmap.Invalid("the disposition or name of a part cannot be written")
		}
		out.WriteString("Content-Disposition: " + foldParams(value) + "\r\n")
	}
	if p.cid != "" {
		out.WriteString("Content-ID: <" + p.cid + ">\r\n")
	}
	for _, l := range p.fields {
		out.WriteString(l.name + ":" + l.value + "\r\n")
	}
	if encoding != "" {
		out.WriteString("Content-Transfer-Encoding: " + encoding + "\r\n")
	}
	out.WriteString("\r\n")
	if !p.multipart {
		out.Write(content)
		return nil
	}
	for _, sub := range p.subParts {
		out.WriteString("--" + boundary + "\r\n")
		if err := sub.write(out); err != nil {
			return err
		}
		out.WriteString("\r\n")
	}
	out.WriteString("--" + boundary + "--\r\n")
	return nil
}

func foldParams(v string) string { return strings.ReplaceAll(v, "; ", ";\r\n ") }

func crlf(b []byte) []byte {
	b = bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n"))
	b = bytes.ReplaceAll(b, []byte("\r"), []byte("\n"))
	return bytes.ReplaceAll(b, []byte("\n"), []byte("\r\n"))
}

// plainLines reports whether b can be sent without encoding.
func plainLines(b []byte) bool {
	length := 0
	for i, c := range b {
		switch {
		case c == '\n':
			if i == 0 || b[i-1] != '\r' {
				return false
			}
			length = 0
			continue
		case c >= 0x80 || c == 0 || c == '\r' && (i+1 == len(b) || b[i+1] != '\n'):
			return false
		}
		if length++; length > 998 {
			return false
		}
	}
	return true
}

func wrapBase64(b []byte) []byte {
	const width = 57 // becomes 76 characters
	out := make([]byte, 0, len(b)/width*78+80)
	for len(b) > 0 {
		n := min(width, len(b))
		out = base64.StdEncoding.AppendEncode(out, b[:n])
		out = append(out, '\r', '\n')
		b = b[n:]
	}
	return out
}

const dateFormat = "Mon, 02 Jan 2006 15:04:05 -0700"

var errField = errors.New("wrong value for a header field")

// formatField returns the value of each header field that a property stands
// for.
func formatField(f field, raw jsontext.Value) ([]string, error) {
	if isNull(raw) {
		return nil, nil
	}
	values := []jsontext.Value{raw}
	if f.all {
		values = nil
		if err := decode(raw, &values); err != nil {
			return nil, err
		}
	}
	var out []string
	for _, v := range values {
		s, err := formatForm(f.form, v)
		if err != nil {
			return nil, err
		}
		for l := range strings.SplitSeq(s, "\r\n") {
			if len(l)+len(f.name)+1 > 998 {
				return nil, errField
			}
		}
		out = append(out, s)
	}
	return out, nil
}

func formatForm(form string, raw jsontext.Value) (string, error) {
	if isNull(raw) {
		return "", errField
	}
	switch form {
	case formRaw:
		var s string
		if err := decode(raw, &s); err != nil {
			return "", err
		}
		// A line break is only allowed before white space and text, or else
		// the client could add a field or end the header.
		lines := strings.Split(s, "\r\n")
		for i, l := range lines {
			if hasControl(l) || i > 0 && (l == "" || l[0] != ' ' && l[0] != '\t' || strings.TrimSpace(l) == "") {
				return "", errField
			}
		}
		return s, nil
	case formText:
		var s string
		if err := decode(raw, &s); err != nil || hasControl(s) {
			return "", errField
		}
		return fold(" " + encodeText(s)), nil
	case formAddresses:
		var list []Address
		if err := decode(raw, &list); err != nil {
			return "", err
		}
		return formatAddresses(list)
	case formGroups:
		var groups []AddressGroup
		if err := decode(raw, &groups); err != nil {
			return "", err
		}
		var out []string
		for _, g := range groups {
			s, err := formatAddresses(g.Addresses)
			if err != nil {
				return "", err
			}
			if g.Name != nil {
				name, ok := phrase(*g.Name)
				if !ok || name == "" {
					return "", errField
				}
				s = " " + name + ":" + s + ";"
			}
			if s != "" {
				out = append(out, s)
			}
		}
		return strings.Join(out, ",\r\n"), nil
	case formMessageIDs, formURLs:
		var list []string
		if err := decode(raw, &list); err != nil {
			return "", err
		}
		for i, s := range list {
			if !validAngle(s) {
				return "", errField
			}
			list[i] = " <" + s + ">"
		}
		if form == formURLs {
			return strings.Join(list, ",\r\n"), nil
		}
		return strings.Join(list, "\r\n"), nil
	case formDate:
		var d jmap.Date
		if err := decode(raw, &d); err != nil {
			return "", err
		}
		return " " + d.Format(dateFormat), nil
	}
	return "", errField
}

func formatAddresses(list []Address) (string, error) {
	var out []string
	for _, a := range list {
		if !safeAddress(a.Email) {
			return "", errField
		}
		if a.Name == nil || *a.Name == "" {
			out = append(out, " "+a.Email)
			continue
		}
		name, ok := phrase(*a.Name)
		if !ok {
			return "", errField
		}
		out = append(out, " "+name+" <"+a.Email+">")
	}
	return strings.Join(out, ",\r\n"), nil
}

// safeAddress accepts half-finished addresses, but nothing that could turn into
// a second address or header field.
func safeAddress(s string) bool {
	if s == "" || hasControl(s) || len(s) > 900 {
		return false
	}
	if s[0] == '"' {
		end := 1
		for end < len(s) && s[end] != '"' {
			if s[end] == '\\' {
				end++ // the next character is escaped, also if it is a quote
			}
			end++
		}
		if end >= len(s) {
			return false // the quote never ends
		}
		s = s[end+1:]
	}
	if i := strings.LastIndex(s, "@["); i >= 0 && strings.HasSuffix(s, "]") && !strings.ContainsAny(s[i+2:len(s)-1], `[]\`) {
		s = s[:i]
	}
	return !strings.ContainsAny(s, " \t\"(),:;<>[\\]")
}

// phrase writes a name.
func phrase(s string) (string, bool) {
	if hasControl(s) || len(s) > 1000 {
		return "", false
	}
	ascii := printable(s) && !strings.Contains(s, "=?")
	if !ascii {
		return strings.ReplaceAll(encodeWords(s), " ", "\r\n "), true
	}
	simple := true
	for _, c := range []byte(s) {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == ' ' || c == '-' || c == '_') {
			simple = false
		}
	}
	if simple && strings.TrimSpace(s) == s && !strings.Contains(s, "  ") {
		return s, true
	}
	if len(s) > 400 {
		return "", false
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`, true
}

func encodeText(s string) string {
	simple := printable(s) && !strings.Contains(s, "=?") && strings.TrimSpace(s) == s
	for w := range strings.FieldsSeq(s) {
		simple = simple && len(w) < 900
	}
	if simple {
		return s
	}
	return encodeWords(s)
}

// encodeWords writes text as encoded words (RFC 2047), with a space between
// them.
func encodeWords(s string) string {
	other := 0
	for _, r := range s {
		if r >= 0x80 {
			other++
		}
	}
	quoted, limit := true, 20
	if other*3 > utf8.RuneCountInString(s) {
		quoted, limit = false, 42
	}
	// Each word is at most 75 characters long and ends between characters.
	var out []string
	for len(s) > 0 {
		n := 0
		for n < len(s) {
			_, size := utf8.DecodeRuneInString(s[n:])
			if n+size > limit {
				break
			}
			n += size
		}
		piece := s[:n]
		s = s[n:]
		if quoted {
			out = append(out, "=?utf-8?q?"+quoteHeader(piece)+"?=")
		} else {
			out = append(out, "=?utf-8?b?"+base64.StdEncoding.EncodeToString([]byte(piece))+"?=")
		}
	}
	return strings.Join(out, " ")
}

func quoteHeader(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for _, c := range []byte(s) {
		switch {
		case c == ' ':
			b.WriteByte('_')
		case c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9':
			b.WriteByte(c)
		default:
			b.WriteString("=" + string(hex[c>>4]) + string(hex[c&15]))
		}
	}
	return b.String()
}

// fold breaks a long line at single spaces, so unfolding gives the same text.
// The text starts with a space.
func fold(s string) string {
	var out strings.Builder
	column := 12 // about the length of the name
	for i, w := range strings.Split(s[1:], " ") {
		switch {
		case i > 0 && w != "" && column+len(w) > 76:
			out.WriteString("\r\n ")
			column = 1
		default:
			out.WriteByte(' ')
			column++
		}
		out.WriteString(w)
		column += len(w)
	}
	return out.String()
}

func hasControl(s string) bool {
	return !utf8.ValidString(s) || strings.ContainsFunc(s, func(r rune) bool { return r < ' ' && r != '\t' || r >= 0x7f && r < 0xa0 })
}

func printable(s string) bool {
	for _, c := range []byte(s) {
		if c < ' ' || c > '~' {
			return false
		}
	}
	return true
}

func validAngle(s string) bool {
	return s != "" && len(s) < 900 && !hasControl(s) && !strings.ContainsAny(s, "<> \t(\"")
}

func sortedKeys[K ~string, V any](m map[K]V) []K {
	keys := make([]K, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
