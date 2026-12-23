package mail

import (
	"bytes"
	"errors"
	"html"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/dayvian-official/jmap"
)

// Message is a parsed message (RFC 5322). Use it in one goroutine at a time,
// because parts are decoded when they are first read.
type Message struct {
	Headers []Header
	Body    *Part // the whole tree

	// These lists follow RFC 8621, section 4.1.4. A part can be in several.
	TextBody    []*Part // what to show to someone who prefers plain text
	HTMLBody    []*Part // what to show to someone who prefers HTML
	Attachments []*Part

	// irregular says that other software may read other fields than Headers.
	irregular bool
}

// Part is one part of a message.
type Part struct {
	ID          string // empty for a multipart
	Headers     []Header
	Type        string // such as "text/plain", in lower case
	Charset     string // only for text
	Disposition string // "attachment", "inline" or empty
	Name        string // of the file
	ContentID   string
	SubParts    []*Part // nil unless this is a multipart

	encoding string
	raw      []byte
	content  []byte
	decoded  bool
}

// Summary has what a list of messages shows. Store it with every message, for
// example as JSON, so a list does not have to read the messages themselves.
type Summary struct {
	MessageID     []string   `json:"messageId"`
	InReplyTo     []string   `json:"inReplyTo"`
	References    []string   `json:"references"`
	Sender        []Address  `json:"sender"`
	From          []Address  `json:"from"`
	To            []Address  `json:"to"`
	Cc            []Address  `json:"cc"`
	Bcc           []Address  `json:"bcc"`
	ReplyTo       []Address  `json:"replyTo"`
	Subject       *string    `json:"subject"`
	SentAt        *jmap.Date `json:"sentAt"`
	HasAttachment bool       `json:"hasAttachment"`
	Preview       string     `json:"preview"`
}

// ErrNotMessage means that a file is not a message.
var ErrNotMessage = errors.New("mail: not a message")

const (
	maxPartDepth = 30
	maxParts     = 2000
	maxHeaders   = 2 << 20 // bytes in the fields of all parts together
)

// Parse reads a message. It accepts messages that break the rules, and returns
// [ErrNotMessage] only if there is no header at all. The result refers to raw,
// so do not change that. A message has at most 2 MB of header fields, and what
// comes after that is left out. It has at most 10,000 addresses in one field.
func Parse(raw []byte) (*Message, error) {
	p := parser{left: maxHeaders}
	headers, body := p.fields(raw)
	if len(headers) == 0 {
		return nil, ErrNotMessage
	}
	m := &Message{Headers: headers, irregular: p.irregular}
	m.Body = p.part(headers, body, "text/plain", 1)
	text, htm := []*Part{}, []*Part{}
	flatten([]*Part{m.Body}, "mixed", false, &htm, &text, &m.Attachments)
	m.TextBody, m.HTMLBody = text, htm
	return m, nil
}

// fields returns the header fields at the start of b and what follows them.
func (p *parser) fields(b []byte) ([]Header, []byte) {
	var headers []Header
	start, colon := -1, 0 // of the current field in b
	pos := 0
	finish := func() {
		if start < 0 {
			return
		}
		if p.left -= pos - start + overhead; p.left < 0 {
			p.irregular = true
		} else {
			value := bytes.TrimSuffix(bytes.TrimSuffix(b[colon+1:pos], []byte("\n")), []byte("\r"))
			headers = append(headers, Header{string(bytes.TrimRight(b[start:colon], " \t")), validUTF8(value)})
		}
		start = -1
	}
	for pos < len(b) {
		next := len(b)
		if n := bytes.IndexByte(b[pos:], '\n'); n >= 0 {
			next = pos + n + 1
		}
		line := bytes.TrimRight(b[pos:next], "\r\n")
		switch {
		case len(line) == 0:
			finish()
			return headers, b[next:]
		case (line[0] == ' ' || line[0] == '\t') && start >= 0:
			// belongs to the field above
		default:
			finish()
			n := bytes.IndexByte(line, ':')
			if n > 0 && validFieldName(string(bytes.TrimRight(line[:n], " \t"))) {
				start, colon = pos, pos+n
				break
			}
			p.irregular = true
			if pos == 0 && bytes.HasPrefix(line, []byte("From ")) {
				break // the first line of a message in an mbox file
			}
			return headers, b[pos:]
		}
		pos = next
	}
	finish()
	return headers, nil
}

type parser struct {
	leaves, total int
	left          int // of maxHeaders
	irregular     bool
}

func (p *parser) part(headers []Header, body []byte, fallback string, depth int) *Part {
	p.total++
	part := &Part{Headers: headers, Type: fallback}
	var params map[string]string
	raw, has := last(headers, "Content-Type")
	if has {
		var t string
		if t, params = parameters(raw); validType(t) {
			part.Type = t
		}
	}
	if strings.HasPrefix(part.Type, "text/") {
		if part.Charset = params["charset"]; part.Charset == "" {
			part.Charset = "us-ascii"
		}
	}
	if raw, ok := last(headers, "Content-Disposition"); ok {
		var more map[string]string
		part.Disposition, more = parameters(raw)
		part.Name = clean(decodeWords(more["filename"]))
	}
	if part.Name == "" {
		part.Name = clean(decodeWords(params["name"]))
	}
	if raw, ok := last(headers, "Content-ID"); ok {
		if ids := parseAngles(raw); ids != nil {
			part.ContentID = ids[0]
		} else {
			part.ContentID = clean(strings.TrimSpace(unfold(raw)))
		}
	}
	if raw, ok := last(headers, "Content-Transfer-Encoding"); ok {
		part.encoding, _ = parameters(raw)
	}
	if kind, ok := strings.CutPrefix(part.Type, "multipart/"); ok {
		if pieces := split(body, params["boundary"], maxParts-p.total); len(pieces) > 0 && depth < maxPartDepth {
			fallback := "text/plain"
			if kind == "digest" {
				fallback = "message/rfc822"
			}
			for _, piece := range pieces {
				h, b := p.fields(piece)
				part.SubParts = append(part.SubParts, p.part(h, b, fallback, depth+1))
			}
			return part
		}
		// Without parts it is not a multipart.
		part.Type, part.Charset = "text/plain", "us-ascii"
	}
	p.leaves++
	part.ID = strconv.Itoa(p.leaves)
	part.raw = body
	return part
}

func validType(t string) bool {
	a, b, ok := strings.Cut(t, "/")
	return ok && token(a) && token(b)
}

func token(s string) bool {
	for _, c := range []byte(s) {
		if c <= ' ' || c >= 0x7f || strings.IndexByte(`()<>@,;:\"/[]?=`, c) >= 0 {
			return false
		}
	}
	return s != ""
}

// split returns what is between the boundary lines of a multipart, or nil if
// there are none or more than max.
func split(body []byte, boundary string, limit int) (pieces [][]byte) {
	if boundary == "" {
		return nil
	}
	mark := []byte("--" + boundary)
	start := -1
	for pos := 0; pos < len(body); {
		n := bytes.Index(body[pos:], mark)
		if n < 0 {
			break
		}
		at := pos + n
		if at > 0 && body[at-1] != '\n' {
			pos = at + len(mark)
			continue
		}
		end := len(body)
		if n := bytes.IndexByte(body[at:], '\n'); n >= 0 {
			end = at + n + 1
		}
		pos = at + len(mark)
		rest := bytes.TrimRight(body[pos:max(pos, end)], " \t\r\n")
		closing := string(rest) == "--"
		if len(rest) > 0 && !closing {
			continue
		}
		if start >= 0 {
			piece := body[start:at]
			piece = bytes.TrimSuffix(bytes.TrimSuffix(piece, []byte("\n")), []byte("\r"))
			pieces = append(pieces, piece)
		}
		if closing {
			return pieces
		}
		if len(pieces) >= limit {
			return nil
		}
		start, pos = end, end
	}
	if start >= 0 && start < len(body) {
		pieces = append(pieces, body[start:]) // cut off
	}
	return pieces
}

func isMedia(t string) bool {
	return strings.HasPrefix(t, "image/") || strings.HasPrefix(t, "audio/") || strings.HasPrefix(t, "video/")
}

// flatten is the algorithm that RFC 8621 suggests in section 4.1.4. A nil list
// means that the parts do not belong in it.
func flatten(parts []*Part, kind string, alternative bool, htm, text, attachments *[]*Part) {
	length := func(l *[]*Part) int {
		if l == nil {
			return -1
		}
		return len(*l)
	}
	textBefore, htmlBefore := length(text), length(htm)
	for i, p := range parts {
		if p.SubParts != nil {
			sub := strings.TrimPrefix(p.Type, "multipart/")
			flatten(p.SubParts, sub, alternative || sub == "alternative", htm, text, attachments)
			continue
		}
		inline := p.Disposition != "attachment" &&
			(p.Type == "text/plain" || p.Type == "text/html" || isMedia(p.Type)) &&
			(i == 0 || kind != "related" && (isMedia(p.Type) || p.Name == ""))
		if !inline {
			*attachments = append(*attachments, p)
			continue
		}
		if kind == "alternative" {
			switch {
			case p.Type == "text/plain" && text != nil:
				*text = append(*text, p)
			case p.Type == "text/html" && htm != nil:
				*htm = append(*htm, p)
			default:
				*attachments = append(*attachments, p)
			}
			continue
		}
		if alternative && p.Type == "text/plain" {
			htm = nil
		}
		if alternative && p.Type == "text/html" {
			text = nil
		}
		if text != nil {
			*text = append(*text, p)
		}
		if htm != nil {
			*htm = append(*htm, p)
		}
		if (text == nil || htm == nil) && isMedia(p.Type) {
			*attachments = append(*attachments, p)
		}
	}
	if kind == "alternative" && text != nil && htm != nil {
		if len(*text) == textBefore && len(*htm) != htmlBefore {
			*text = append(*text, (*htm)[htmlBefore:]...)
		} else if len(*htm) == htmlBefore && len(*text) != textBefore {
			*htm = append(*htm, (*text)[textBefore:]...)
		}
	}
}

// All returns every part that is not a multipart.
func (m *Message) All() []*Part {
	var out []*Part
	var walk func(*Part)
	walk = func(p *Part) {
		if p.SubParts == nil {
			out = append(out, p)
		}
		for _, sub := range p.SubParts {
			walk(sub)
		}
	}
	walk(m.Body)
	return out
}

func (p *Part) knownEncoding() bool {
	return slices.Contains([]string{"", "7bit", "8bit", "binary", "base64", "quoted-printable"}, p.encoding)
}

// Content returns the content as it was before it was encoded for sending.
func (p *Part) Content() []byte {
	if !p.decoded {
		p.decoded = true
		switch p.encoding {
		case "base64":
			p.content = decodeBase64(p.raw)
		case "quoted-printable":
			p.content = decodeQuoted(p.raw, false)
		default:
			p.content = p.raw
		}
	}
	return p.content
}

// Text returns the content of a text part, and whether all of it could be read.
func (p *Part) Text() (text string, ok bool) {
	text, ok = decodeCharset(p.Content(), p.Charset)
	return strings.ReplaceAll(text, "\r\n", "\n"), ok && p.knownEncoding()
}

// plain returns the text without markup.
func (p *Part) plain() string {
	text, _ := p.Text()
	if p.Type == "text/html" {
		return htmlText(text)
	}
	return text
}

// Text returns what someone reads in the message, without markup. Use it to
// fill a search index. It never contains the character U+0000, which
// PostgreSQL cannot store.
func (m *Message) Text() string {
	var out []string
	for _, p := range m.TextBody {
		if strings.HasPrefix(p.Type, "text/") {
			out = append(out, p.plain())
		}
	}
	return strings.ReplaceAll(strings.Join(out, "\n"), "\x00", "")
}

// Summary returns what a list of messages shows.
func (m *Message) Summary() *Summary {
	s := &Summary{Preview: m.preview()}
	ids := func(name string) []string {
		if raw, ok := last(m.Headers, name); ok {
			return parseMessageIDs(raw)
		}
		return nil
	}
	people := func(name string) []Address {
		if raw, ok := last(m.Headers, name); ok {
			return parseAddresses(raw)
		}
		return nil
	}
	s.MessageID, s.InReplyTo, s.References = ids("Message-ID"), ids("In-Reply-To"), ids("References")
	s.Sender, s.From, s.To = people("Sender"), people("From"), people("To")
	s.Cc, s.Bcc, s.ReplyTo = people("Cc"), people("Bcc"), people("Reply-To")
	if raw, ok := last(m.Headers, "Subject"); ok {
		s.Subject = new(parseText(raw))
	}
	if raw, ok := last(m.Headers, "Date"); ok {
		s.SentAt = parseDate(raw)
	}
	s.HasAttachment = slices.ContainsFunc(m.Attachments, func(p *Part) bool {
		return p.Disposition != "inline" && (p.ContentID == "" || p.Disposition != "" || !isMedia(p.Type))
	})
	return s
}

const maxPreview = 256

func (m *Message) preview() string {
	text := m.Text()
	if len(text) > 1<<16 {
		text = strings.ToValidUTF8(text[:1<<16], "")
	}
	var own []string
	for line := range strings.Lines(text) {
		if !strings.HasPrefix(line, ">") {
			own = append(own, line)
		}
	}
	short := collapse(strings.Join(own, ""))
	if short == "" {
		short = collapse(text)
	}
	return cut(short, maxPreview)
}

func collapse(s string) string {
	return strings.Join(strings.Fields(clean(strings.ReplaceAll(s, "\n", " "))), " ")
}

// cut returns at most n characters.
func cut(s string, n int) string {
	for i := range s {
		if n--; n < 0 {
			return s[:i]
		}
	}
	return s
}

// truncate returns at most n bytes. It does not cut through a character, or
// through a tag if this is HTML.
func truncate(s string, n int, isHTML bool) (string, bool) {
	if n <= 0 || len(s) <= n {
		return s, false
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	s = s[:n]
	if isHTML {
		if open := strings.LastIndexByte(s, '<'); open > strings.LastIndexByte(s, '>') {
			s = s[:open]
		}
	}
	return s, true
}

// htmlText returns the text of an HTML document. The result is plain text, and
// not safe to use as HTML.
func htmlText(s string) string {
	var out strings.Builder
	for {
		i := strings.IndexByte(s, '<')
		if i < 0 {
			out.WriteString(s)
			break
		}
		out.WriteString(s[:i])
		s = s[i:]
		if strings.HasPrefix(s, "<!--") {
			_, rest, ok := strings.Cut(s[4:], "-->")
			if !ok {
				break
			}
			s = rest
			continue
		}
		name := tagName(s)
		if name == "" {
			out.WriteByte('<')
			s = s[1:]
			continue
		}
		end := tagEnd(s)
		for _, attribute := range []string{"alt", "title"} {
			if v := attributeValue(s[:end], attribute); v != "" {
				out.WriteString(" " + v + " ")
			}
		}
		s = s[end:]
		switch name {
		case "head", "style", "script", "title", "template":
			s = skipTo(s, name)
		case "br", "p", "div", "li", "tr", "h1", "h2", "h3", "h4", "h5", "h6", "blockquote", "pre", "table", "ul", "ol", "hr",
			"/p", "/div", "/li", "/tr", "/h1", "/h2", "/h3", "/h4", "/h5", "/h6", "/blockquote", "/pre", "/table", "/ul", "/ol":
			out.WriteByte('\n')
		case "td", "th", "/td", "/th":
			out.WriteByte(' ')
		}
	}
	return html.UnescapeString(out.String())
}

func tagName(s string) string {
	i := 1
	if i < len(s) && (s[i] == '/' || s[i] == '!' || s[i] == '?') {
		i++
	}
	from := i
	for i < len(s) && (s[i] >= 'a' && s[i] <= 'z' || s[i] >= 'A' && s[i] <= 'Z' || i > from && s[i] >= '0' && s[i] <= '9') {
		i++
	}
	if i == from {
		return ""
	}
	return strings.ToLower(s[1:i])
}

// tagEnd returns the place behind ">", which may also occur inside quotes.
func tagEnd(s string) int {
	var quote byte
	for i := range len(s) {
		switch c := s[i]; {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case (c == '"' || c == '\'') && s[i-1] == '=':
			quote = c
		case c == '>':
			return i + 1
		}
	}
	return len(s)
}

func attributeValue(tag, name string) string {
	// ToLower could change the length of other characters.
	lower := strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}, tag)
	i := strings.Index(lower, " "+name+"=")
	if i < 0 || len(lower) != len(tag) {
		return ""
	}
	v := tag[i+len(name)+2:]
	if v == "" || v[0] != '"' && v[0] != '\'' {
		return ""
	}
	v, _, _ = strings.Cut(v[1:], v[:1])
	return v
}

// skipTo returns what follows the end tag of an element.
func skipTo(s, name string) string {
	for from := 0; ; {
		i := strings.Index(s[from:], "</")
		if i < 0 {
			return ""
		}
		from += i
		if len(s) >= from+2+len(name) && strings.EqualFold(s[from+2:from+2+len(name)], name) {
			return s[from+tagEnd(s[from:]):]
		}
		from += 2
	}
}
