package mail

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/dayvian-official/jmap"
)

func asJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v, json.Deterministic(true), json.FormatNilSliceAsNull(true))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestHeaderForms(t *testing.T) {
	for _, c := range []struct{ form, raw, want string }{
		// The examples of RFC 8621, sections 4.1.2.3 and 4.1.2.4.
		{formAddresses, " \"  James Smythe\" <james@example.com>, Friends:\r\n  jane@example.com, =?UTF-8?Q?John_Sm=C3=AEth?=\r\n  <john@example.com>;",
			`[{"name":"James Smythe","email":"james@example.com"},{"name":null,"email":"jane@example.com"},{"name":"John Smîth","email":"john@example.com"}]`},
		{formGroups, " \"  James Smythe\" <james@example.com>, Friends:\r\n  jane@example.com, =?UTF-8?Q?John_Sm=C3=AEth?=\r\n  <john@example.com>;",
			`[{"name":null,"addresses":[{"name":"James Smythe","email":"james@example.com"}]},{"name":"Friends","addresses":[{"name":null,"email":"jane@example.com"},{"name":"John Smîth","email":"john@example.com"}]}]`},
		{formAddresses, " undisclosed-recipients:;", `[]`},
		{formGroups, " undisclosed-recipients:;", `[{"name":"undisclosed-recipients","addresses":[]}]`},
		{formAddresses, "", `[]`},
		{formAddresses, " a@x (Ann (work)), b@y", `[{"name":"Ann (work)","email":"a@x"},{"name":null,"email":"b@y"}]`},
		{formAddresses, ` "Doe, \"J\"" <j@x>,,`, `[{"name":"Doe, \"J\"","email":"j@x"}]`},
		{formAddresses, ` "real@bank" <evil@x>`, `[{"name":"real@bank","email":"evil@x"}]`},
		{formAddresses, ` "a b"@x`, `[{"name":null,"email":"\"a b\"@x"}]`},
		{formAddresses, ` <@relay:c@x>`, `[{"name":null,"email":"c@x"}]`},
		{formAddresses, ` J. Doe <j@[192.0.2.1]>`, `[{"name":"J. Doe","email":"j@[192.0.2.1]"}]`},
		{formAddresses, ` unfinished`, `[{"name":null,"email":"unfinished"}]`},
		{formAddresses, ` Ann <a@x`, `[{"name":"Ann","email":"a@x"}]`},
		{formText, " =?UTF-8?Q?a?= =?UTF-8?Q?b?=\r\n =?UTF-8?Q?c?= d", `"abc d"`},
		{formText, " =?utf-8?B?4oI=?= =?utf-8?B?rA==?=", `"€"`}, // one character in two words
		{formText, " x=?UTF-8?Q?a?=", `"x=?UTF-8?Q?a?="`},       // not at a word
		{formText, " =?iso-8859-1?q?caf=E9?=", `"café"`},
		{formText, " =?nonsense?q?a?=", `"a"`},
		{formText, " =?UTF-8*en?Q?a=0D=0ABcc:_x?=", `"aBcc: x"`},
		{formText, " Cafe\u0301", `"Café"`},
		{formMessageIDs, " <a@x> (note) <b@y>", `["a@x","b@y"]`},
		{formMessageIDs, " no brackets", `null`},
		{formURLs, " (Use this) <https://x/?a=b>, <mailto:l@x>", `["https://x/?a=b","mailto:l@x"]`},
		{formURLs, " NO", `null`},
		{formDate, " Wed, 23 Dec 2026 09:30:00 +0100 (CET)", `"2026-12-23T09:30:00+01:00"`},
		{formDate, " Wed, 23 Dec 2026 09:30:00 GMT", `"2026-12-23T09:30:00Z"`},
		{formDate, " yesterday", `null`},
	} {
		if got := asJSON(t, parseForm(c.raw, c.form)); got != c.want {
			t.Errorf("%s of %q\n got %s\nwant %s", c.form, c.raw, got, c.want)
		}
	}
}

func TestHeaderProperties(t *testing.T) {
	for name, want := range map[string]bool{
		"header:Subject": true, "header:subject:asText": true, "header:To:asAddresses:all": true, "header:To:asGroupedAddresses": true,
		"header:X-Own:asDate": true, "header:X:asRaw": true, "header:X:all": true, "header:List-Id:asText": true,
		"header:From:asDate": false, "header:Subject:asAddresses": false, "header:X:all:asText": false, "header:X:astext": false,
		"header:": false, "header:a b": false, "header:X:": false, "header:Received:asText": false, "subject": false,
	} {
		if _, ok := parseField(name); ok != want {
			t.Errorf("%s: got %v", name, ok)
		}
	}
	headers := []Header{{"X-A", " 1"}, {"x-a", " 2"}}
	for name, want := range map[string]string{"header:X-A": `" 2"`, "header:X-A:all": `[" 1"," 2"]`, "header:X-B": `null`, "header:X-B:asText:all": `[]`} {
		f, _ := parseField(name)
		if got := asJSON(t, f.value(headers, anything)); got != want {
			t.Errorf("%s: got %s, want %s", name, got, want)
		}
	}
}

func ids(parts []*Part) string {
	var out []string
	for _, p := range parts {
		out = append(out, string(p.Content()))
	}
	return strings.Join(out, " ")
}

// The example of RFC 8621, section 4.1.4.
func TestBodyParts(t *testing.T) {
	leaf := func(kind, disposition, content string) string {
		s := "Content-Type: " + kind + "\n"
		if disposition != "" {
			s += "Content-Disposition: " + disposition + "\n"
		}
		return s + "\n" + content
	}
	multi := func(kind, boundary string, parts ...string) string {
		s := "Content-Type: multipart/" + kind + "; boundary=\"" + boundary + "\"\n\npreamble"
		for _, p := range parts {
			s += "\n--" + boundary + "\n" + p
		}
		return s + "\n--" + boundary + "--\nepilogue"
	}
	raw := "Subject: x\n" + multi("mixed", "1",
		leaf("text/plain", "inline", "A"),
		multi("mixed", "2",
			multi("alternative", "3",
				multi("mixed", "4", leaf("text/plain", "inline", "B"), leaf("image/jpeg", "inline", "C"), leaf("text/plain", "inline", "D")),
				multi("related", "5", leaf("text/html", "", "E"), leaf("image/jpeg", "", "F"))),
			leaf("image/jpeg", "attachment", "G"), leaf("application/x-excel", "", "H"), leaf("message/rfc822", "", "J")),
		leaf("text/plain", "inline", "K"))
	for _, ending := range []string{"\n", "\r\n"} {
		m, err := Parse([]byte(strings.ReplaceAll(raw, "\n", ending)))
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range []struct{ got, want string }{
			{ids(m.TextBody), "A B C D K"}, {ids(m.HTMLBody), "A E K"}, {ids(m.Attachments), "C F G H J"}, {ids(m.All()), "A B C D E F G H J K"},
		} {
			if c.got != c.want {
				t.Errorf("got %q, want %q", c.got, c.want)
			}
		}
	}
}

func TestParseOddMessages(t *testing.T) {
	parse := func(s string) *Message {
		t.Helper()
		m, err := Parse([]byte(s))
		if err != nil {
			t.Fatalf("%q: %v", s, err)
		}
		return m
	}
	for _, s := range []string{"", "\r\n\r\nbody", "just text", "\xff\xfe\x00"} {
		if _, err := Parse([]byte(s)); err != ErrNotMessage {
			t.Errorf("%q is a message", s)
		}
	}
	if m := parse("From x Mon\nSubject: a\n\tb\n\nhi"); len(m.Headers) != 1 || m.Headers[0].Value != " a\n\tb" || m.Text() != "hi" {
		t.Errorf("mbox: %+v %q", m.Headers, m.Text())
	}
	if m := parse("Content-Type: image/png\n\nx"); len(m.TextBody) != 1 || len(m.HTMLBody) != 1 || m.Attachments != nil {
		t.Error("a picture without a text is the text, and not an attachment")
	}
	if m := parse("Content-Type: multipart/mixed\n\nhi"); m.Body.Type != "text/plain" || m.Text() != "hi" {
		t.Error("a multipart without a boundary")
	}
	if m := parse("Content-Type: multipart/mixed; boundary=b\n\n--b\n\nhi"); m.Text() != "hi" {
		t.Error("a multipart that was cut off")
	}
	if m := parse("Content-Type: multipart/digest; boundary=b\n\n--b\n\nSubject: x\n\nhi\n--b--"); m.Body.SubParts[0].Type != "message/rfc822" {
		t.Error("the default type in a digest")
	}
	m := parse("Content-Type: text/plain; charset=euc-kr\nContent-Transfer-Encoding: base64\n\nvsiz58fPvLy/5A==\n")
	if got, ok := m.TextBody[0].Text(); got != "안녕하세요" || !ok {
		t.Errorf("euc-kr: %q %v", got, ok)
	}
	for body, want := range map[string]string{"caf\xe9": "café", "caf\xc3\xa9": "café"} {
		if got, _ := parse("Subject: x\n\n" + body).TextBody[0].Text(); got != want {
			t.Errorf("without a charset: %q", got)
		}
	}
	if _, ok := parse("Content-Type: text/plain; charset=utf-8\n\ncaf\xe9").TextBody[0].Text(); ok {
		t.Error("wrong UTF-8 is not reported")
	}
	if _, ok := parse("Content-Transfer-Encoding: x-uuencode\n\nabc").TextBody[0].Text(); ok {
		t.Error("an unknown encoding is not reported")
	}
	for _, name := range []string{
		`filename="a;b.txt"`, `filename*=utf-8''a%3Bb.txt`, `filename*0="a;"; filename*1=b.txt`, `filename*0*=utf-8''a%3B; filename*1=b.txt`, `filename="=?utf-8?q?a=3Bb.txt?="`,
	} {
		if m := parse("Content-Disposition: attachment; " + name + "\n\nx"); m.Body.Name != "a;b.txt" || m.Body.Disposition != "attachment" {
			t.Errorf("%s: got %q", name, m.Body.Name)
		}
	}
	if got := parse("Content-Transfer-Encoding: quoted-printable\n\na=00b").Text(); got != "ab" {
		t.Errorf("U+0000 is still there: %q", got)
	}
	if got := parse("Content-Transfer-Encoding: quoted-printable\n\na=20b=\nc=3D=zz=\r\n").Text(); got != "a bc==zz" {
		t.Errorf("quoted-printable: %q", got)
	}
	// Deep and wide messages must not cost much.
	deep := "Subject: x\n"
	for range 5000 {
		deep += "Content-Type: multipart/mixed; boundary=b\n\n--b\n"
	}
	parse(deep)
	parse("Content-Type: multipart/mixed; boundary=b\n\n" + strings.Repeat("--b\n\n", 1<<18))
	parse("Content-Type: multipart/mixed; boundary=b\n\n" + strings.Repeat("--b", 1<<20))
}

func TestHTMLText(t *testing.T) {
	for in, want := range map[string]string{
		`<html><head><title>T</title><style>p{}</style></head><body><p>a &amp; b</p><img alt="cat">c</body>`: "a & b cat c",
		`<script>if (a<b) {}</script>x<!-- <b>y -->z`:                                                        "xz",
		`1 < 2 <a title='x>y'>z</a>`:                                                                         "1 < 2 x>y z",
		`<script>never closed`:                                                                               "",
		`&lt;b&gt;`:                                                                                          "<b>",
	} {
		if got := collapse(htmlText(in)); got != want {
			t.Errorf("%s\n got %q\nwant %q", in, got, want)
		}
	}
	htmlText(strings.Repeat("<!--", 1<<18))
	htmlText(strings.Repeat("<a =\"", 1<<18))
	htmlText("<title>" + strings.Repeat("</", 1<<18))
}

func TestTruncate(t *testing.T) {
	for _, c := range []struct {
		s    string
		n    int
		html bool
		want string
	}{{"abc", 0, false, "abc"}, {"abc", 3, false, "abc"}, {"aéb", 2, false, "a"}, {`a<a href="x">b`, 8, true, "a"}, {`a<b>c`, 4, true, "a<b>"}, {"é", 1, false, ""}} {
		if got, short := truncate(c.s, c.n, c.html); got != c.want || short != (got != c.s) {
			t.Errorf("%q to %d: %q %v", c.s, c.n, got, short)
		}
	}
}

func TestPreview(t *testing.T) {
	m, _ := Parse([]byte("Subject: x\n\n> quoted\nHello   there\n\n" + strings.Repeat("é", 400)))
	p := m.Summary().Preview
	if !strings.HasPrefix(p, "Hello there é") || utf8.RuneCountInString(p) != 256 {
		t.Errorf("%d: %q", utf8.RuneCountInString(p), p)
	}
}

func TestBaseSubject(t *testing.T) {
	for in, want := range map[string]string{
		"Re: Fwd: RE[2]: [list] Re: Plan  B (fwd)": "Plan B", "[only]": "[only]", "Regards": "Regards", "": "", "Re:": "", "re : x": "x",
	} {
		if got := BaseSubject(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}

func TestWordsAndHighlight(t *testing.T) {
	if got := Words(`one "two three" 'four' don't "a\"b" "open`); !reflect.DeepEqual(got, []string{"one", "two three", "four", "don't", `a"b`, `"open`}) {
		t.Errorf("%q", got)
	}
	find := []string{"foo", "&"}
	if got := highlight("The <Foo>sball & more", find, 0); got != "The &lt;<mark>Foo</mark>&gt;sball <mark>&amp;</mark> more" {
		t.Errorf("%v", got)
	}
	if got := highlight("nothing", find, 0); got != nil {
		t.Errorf("%v", got)
	}
	long, _ := highlight(strings.Repeat("<é ", 500)+"foo"+strings.Repeat(" <é", 500), find, maxSnippet).(string)
	if len(long) > 255 || !strings.Contains(long, "<mark>foo</mark>") || !utf8.ValidString(long) {
		t.Errorf("%d bytes: %s", len(long), long)
	}
}

func build(sent string, files map[jmap.ID]string) (*Message, []byte, error) {
	var o object
	if err := json.Unmarshal([]byte(sent), &o); err != nil {
		panic(err)
	}
	b := builder{maxSize: 1 << 20, open: func(id jmap.ID) ([]byte, error) {
		if s, ok := files[id]; ok {
			return []byte(s), nil
		}
		return nil, jmap.ErrNotFound
	}}
	raw, err := b.build(o)
	if err != nil {
		return nil, nil, err
	}
	m, err := Parse(raw)
	return m, raw, err
}

func TestBuild(t *testing.T) {
	name := strings.Repeat("Zoë ", 40) + "x"
	sent := `{
		"from": [{"name": "Zoë \"Z\" Q", "email": "z@example.com"}], "to": [{"name": "Doe, J.", "email": "j@example.com"}, {"name": null, "email": "half"}],
		"cc": [{"name": "=?utf-8?q?x?=", "email": "\"a, b\"@example.com"}],
		"subject": ` + asJSON(t, name) + `, "sentAt": "2026-12-23T09:30:00+01:00", "references": ["a@x", "b@y"],
		"header:X-Raw": " one\r\n two", "header:X-Many:asText:all": ["1", "2"], "header:X-Group:asGroupedAddresses": [{"name": "Us", "addresses": [{"name": null, "email": "a@x"}]}],
		"textBody": [{"partId": "t", "type": "text/plain"}], "htmlBody": [{"partId": "h", "type": "text/html"}],
		"attachments": [{"blobId": "img", "type": "image/png", "cid": "c1", "disposition": "inline"}, {"blobId": "doc", "type": "application/pdf", "name": "résumé.pdf", "disposition": "attachment"}, {"blobId": "msg", "type": "message/rfc822"}],
		"bodyValues": {"t": {"value": "Hé\nthere\r\n.\n"}, "h": {"value": "<img src=\"cid:c1\">"}}}`
	m, raw, err := build(sent, map[jmap.ID]string{"img": "\x89PNG\x00", "doc": strings.Repeat("\xff", 500), "msg": "Subject: in\r\n\r\nside"})
	if err != nil {
		t.Fatal(err)
	}
	s := m.Summary()
	for _, c := range []struct{ got, want string }{
		{*s.Subject, name}, {*s.From[0].Name, `Zoë "Z" Q`}, {*s.To[0].Name, "Doe, J."}, {s.To[1].Email, "half"}, {*s.Cc[0].Name, "=?utf-8?q?x?="}, {s.Cc[0].Email, `"a, b"@example.com`},
		{asJSON(t, s.SentAt), `"2026-12-23T09:30:00+01:00"`}, {strings.Join(s.References, " "), "a@x b@y"},
		{asJSON(t, field{"X-Raw", formRaw, false}.value(m.Headers, anything)), `" one\r\n two"`}, {asJSON(t, field{"X-Many", formText, true}.value(m.Headers, anything)), `["1","2"]`},
		{asJSON(t, field{"X-Group", formGroups, false}.value(m.Headers, anything)), `[{"name":"Us","addresses":[{"name":null,"email":"a@x"}]}]`},
		{m.Text(), "Hé\nthere\n.\n"}, {string(m.HTMLBody[0].Content()), `<img src="cid:c1">`},
		{m.Attachments[1].Name, "résumé.pdf"}, {string(m.Attachments[2].Content()), "Subject: in\r\n\r\nside"}, {string(m.Attachments[0].Content()), "\x89PNG\x00"},
		{m.Body.Type + " " + m.Body.SubParts[0].Type + " " + m.Body.SubParts[0].SubParts[1].Type, "multipart/mixed multipart/alternative multipart/related"},
	} {
		if c.got != c.want {
			t.Errorf("got  %q\nwant %q", c.got, c.want)
		}
	}
	if len(s.MessageID) != 1 || !strings.HasSuffix(s.MessageID[0], "@example.com") {
		t.Errorf("Message-ID %q", s.MessageID)
	}
	for l := range bytes.SplitSeq(raw, []byte("\r\n")) {
		if len(l) > 78 || bytes.ContainsAny(l, "\r\n") {
			t.Errorf("the line %q is %d long", l, len(l))
		}
	}
	for _, c := range []byte(raw) {
		if c >= 0x80 {
			t.Fatal("the message is not ASCII")
		}
	}
}

func TestBuildRefuses(t *testing.T) {
	body := `"bodyValues": {"1": {"value": "x"}}`
	for sent, want := range map[string]string{
		// Nobody may add a header field or recipient through a value.
		`{"subject": "a\r\nBcc: x@y"}`:                                   "subject",
		`{"header:X": "a\r\nBcc: x@y"}`:                                  "header:X",
		`{"header:X": "a\nBcc: x@y"}`:                                    "header:X",
		`{"header:X": "a\r\n\r\nbody"}`:                                  "header:X",
		`{"header:X": "a\r\n \r\n b"}`:                                   "header:X",
		`{"to": [{"name": null, "email": "a@x, b@y"}]}`:                  "to",
		`{"to": [{"name": null, "email": "a@x>\r\nBcc: <b@y"}]}`:         "to",
		`{"to": [{"name": "a\r\nBcc: x@y", "email": "a@x"}]}`:            "to",
		`{"to": [{"name": null, "email": "\"a\" b@y"}]}`:                 "to",
		`{"to": [{"name": null, "email": "a@x\r\nX"}]}`:                  "to",
		`{"to": [{"name": null, "email": "\t"}]}`:                        "to",
		`{"messageId": ["a> <b"]}`:                                       "messageId",
		`{"header:X:asURLs": ["a>, <b"]}`:                                "header:X:asURLs",
		`{"attachments": [{"blobId": "b", "cid": "a>\r\nX: y"}]}`:        "attachments",
		`{"attachments": [{"blobId": "b", "name": "a\r\nX: y"}]}`:        "attachments",
		`{"attachments": [{"blobId": "b", "type": "a/b\r\nX: y"}]}`:      "attachments",
		`{"attachments": [{"blobId": "b", "location": "a\r\nX: y"}]}`:    "attachments",
		`{"attachments": [{"blobId": "b", "header:X": "a\r\nX: y"}]}`:    "attachments",
		`{"attachments": [{"blobId": "b", "disposition": "a\r\nX: y"}]}`: "attachments",
		`{"attachments": [{"blobId": "b", "language": ["a\r\nX: y"]}]}`:  "attachments",
		`{"header:Subject:asText": "a", "subject": "b"}`:                 "subject",
		`{"header:Content-Type": "text/html"}`:                           "header:Content-Type",
		`{"header:From:asDate": "2026-01-01T00:00:00Z"}`:                 "header:From:asDate",
		`{"nonsense": 1}`: "nonsense",
		`{"textBody": [{"partId": "2", "type": "text/plain"}], ` + body + `}`:                                             "textBody",
		`{"textBody": [{"partId": "1", "type": "text/html"}], ` + body + `}`:                                              "textBody",
		`{"textBody": [], ` + body + `}`:                                                                                  "textBody",
		`{"textBody": [{"partId": "1", "blobId": "b", "type": "text/plain"}], ` + body + `}`:                              "textBody",
		`{"textBody": [{"partId": "1", "type": "text/plain", "charset": "utf-8"}], ` + body + `}`:                         "textBody",
		`{"textBody": [{"partId": "1", "type": "text/plain", "size": 1}], ` + body + `}`:                                  "textBody",
		`{"textBody": [{"partId": "1", "type": "text/plain", "header:Content-Transfer-Encoding": "8bit"}], ` + body + `}`: "textBody",
		`{"bodyStructure": {"partId": "1", "type": "text/plain", "headers": []}, ` + body + `}`:                           "bodyStructure",
		`{"subject": "a", "bodyStructure": {"partId": "1", "header:Subject": "b"}, ` + body + `}`:                         "bodyStructure",
		`{"bodyStructure": {"partId": "1"}, "attachments": [{"blobId": "b"}], ` + body + `}`:                              "attachments",
		`{"bodyStructure": {"type": "multipart/mixed", "partId": "1"}, ` + body + `}`:                                     "bodyStructure",
		`{"bodyValues": {"1": {"value": "x", "isTruncated": true}}}`:                                                      "bodyValues",
	} {
		_, raw, err := build(sent, map[jmap.ID]string{"b": "x"})
		e, ok := err.(*jmap.Error)
		if !ok || e.Type != "invalidProperties" || !slices.Equal(e.Properties, []string{want}) {
			t.Errorf("%s\ngot %v %q", sent, err, raw)
		}
	}
	_, _, err := build(`{"attachments": [{"blobId": "x"}, {"blobId": "y"}, {"blobId": "x"}]}`, nil)
	if got := asJSON(t, err); got != `{"type":"blobNotFound","notFound":["x","y"]}` {
		t.Error(got)
	}
	if _, _, err := build(`{"attachments": [{"blobId": "x"}]}`, map[jmap.ID]string{"x": strings.Repeat("x", 1<<20+1)}); asJSON(t, err)[:18] != `{"type":"tooLarge"` {
		t.Error(err)
	}
}

func TestEnvelope(t *testing.T) {
	m := &server{Config: Config{Limits: Limits{Recipients: 3, SubmissionExtensions: map[string][]string{"DSN": nil}}}}
	me := Identity{Email: "me@example.com"}
	const from = "From: Me <ME@example.com>\nDate: x\n"
	for _, c := range []struct {
		header, envelope string
		who              Identity
		want             string
	}{
		{from + "To: a@x.org, A@X.org\nCc: b@x.org\nBcc: c@x.org\n", "", me, `{"mailFrom":{"email":"ME@example.com","parameters":{}},"rcptTo":[{"email":"a@x.org","parameters":{}},{"email":"b@x.org","parameters":{}},{"email":"c@x.org","parameters":{}}]}`},
		{from, "", me, "noRecipients"},
		{from + "To: a@x, b@x, c@x, d@x\n", "", me, "tooManyRecipients"},
		{from + "To: a@x, half\n", "", me, "invalidRecipients"},
		{from + "To: a@x\n", "", Identity{Email: "other@example.com"}, "forbiddenFrom"},
		{from + "To: a@x\n", "", Identity{Email: "*@example.com"}, ""},
		{from + "To: a@x\n", "", Identity{Email: "*@ample.com"}, "forbiddenFrom"},
		{from + "Sender: boss@example.com\nTo: a@x\n", "", me, "forbiddenFrom"},
		{"From: me@example.com, boss@example.com\nSender: me@example.com\nDate: x\nTo: a@x\n", "", me, "forbiddenFrom"},
		{from + "From: boss@example.com\nTo: a@x\n", "", me, "invalidEmail"},
		{"Date: x\nTo: a@x\n", "", me, "invalidEmail"},
		{from, `{"mailFrom":{"email":"boss@example.com"},"rcptTo":[{"email":"a@x"}]}`, me, "forbiddenMailFrom"},
		{from, `{"mailFrom":{"email":""},"rcptTo":[{"email":"a@x"}]}`, me, "forbiddenMailFrom"},
		{from, `{"mailFrom":{"email":"me@example.com"},"rcptTo":[{"email":"a@x>\r\nRCPT TO:<b@x"}]}`, me, "invalidRecipients"},
		{from, `{"mailFrom":{"email":"me@example.com"},"rcptTo":[{"email":"é@x"}]}`, me, "invalidRecipients"},
		{from, `{"mailFrom":{"email":"me@example.com","parameters":{"ENVID":"x"}},"rcptTo":[{"email":"a@x"}]}`, me, ""},
		{from, `{"mailFrom":{"email":"me@example.com","parameters":{"ENVID":"x\r\nDATA"}},"rcptTo":[{"email":"a@x"}]}`, me, "invalidProperties"},
		{from, `{"mailFrom":{"email":"me@example.com","parameters":{"SIZE":"1"}},"rcptTo":[{"email":"a@x"}]}`, me, "invalidProperties"},
		{from, `{"mailFrom":{"email":"me@example.com","parameters":{"X\r\nDATA":null}},"rcptTo":[{"email":"a@x"}]}`, me, "invalidProperties"},
	} {
		msg, err := Parse([]byte(c.header + "\nhi"))
		if err != nil {
			t.Fatal(err)
		}
		var given *Envelope
		if c.envelope != "" {
			if err := json.Unmarshal([]byte(c.envelope), &given); err != nil {
				t.Fatal(err)
			}
		}
		got := ""
		e, _, err := m.envelope(msg, c.who, given)
		if refused, ok := err.(*jmap.Error); ok {
			got = refused.Type
		} else if c.want != "" {
			got = asJSON(t, e)
		}
		if got != c.want {
			t.Errorf("%q %s\n got %s\nwant %s", c.header, c.envelope, got, c.want)
		}
	}
	raw := "From: a\r\nBCC : x@y,\r\n z@y\r\nTo: b\r\nResent-Bcc: q\r\n\r\nBcc: stays\r\n"
	if got := string(withoutFields([]byte(raw), "bcc", "resent-bcc")); got != "From: a\r\nTo: b\r\n\r\nBcc: stays\r\n" {
		t.Errorf("%q", got)
	}
}

func FuzzParse(f *testing.F) {
	f.Add([]byte("From: \"A\" <a@x>, g: b@y;\r\nSubject: =?utf-8?q?=C3=A9?=\r\nContent-Type: multipart/alternative; boundary=b\r\n\r\n--b\r\n\r\nhi\r\n--b\r\nContent-Type: text/html\r\n\r\n<b>x</b>\r\n--b--"))
	f.Add([]byte("Content-Type: text/plain; charset=euc-kr; name*0*=a'b'%41; name*1=x\nContent-Transfer-Encoding: base64\n\nvsiz5w=="))
	f.Add([]byte("Content-Type: multipart/report; boundary=b\n\n--b\n\nhi\n--b\nContent-Type: message/disposition-notification\n\nDisposition: manual-action/mdn-sent-manually; displayed\n--b--"))
	f.Fuzz(func(t *testing.T, raw []byte) {
		m, err := Parse(raw)
		if err != nil {
			return
		}
		s := m.Summary()
		if utf8.RuneCountInString(s.Preview) > 256 {
			t.Fatal("the preview is too long")
		}
		v := view{FetchAll: true, MaxValue: 10, Properties: slices.Concat(summaryProperties, bodyProperties, []string{"headers", "bodyStructure", "header:From:asGroupedAddresses:all", "header:X:asURLs"}),
			BodyProperties: append([]string{"headers", "subParts"}, partProperties...)}
		if err := v.check(nil, 1<<40); err != nil {
			t.Fatal(err)
		}
		out, err := v.show("b", m, s)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := json.Marshal(out); err != nil {
			t.Fatal(err)
		}
		highlight(m.Text(), []string{"a"}, maxSnippet)
		withoutFields(raw, "bcc")
		m.receipt()
	})
}

// FuzzBuild checks that a value never adds a header field.
func FuzzBuild(f *testing.F) {
	f.Add("Subject é", "a@x", "Name, Ann")
	f.Add("a\r\nBcc: b@y", "\"a\"@x", "=?utf-8?q?x?=")
	f.Fuzz(func(t *testing.T, subject, email, name string) {
		if !utf8.ValidString(subject + email + name) {
			return
		}
		quote := func(s string) string {
			b, err := jsontext.AppendQuote(nil, s)
			if err != nil {
				t.Skip()
			}
			return string(b)
		}
		m, _, err := build(`{"subject": `+quote(subject)+`, "header:X": `+quote(subject)+`, "to": [{"name": `+quote(name)+`, "email": `+quote(email)+`}]}`, nil)
		if err != nil {
			return
		}
		if len(m.Headers) != 8 {
			t.Fatalf("%d header fields: %q", len(m.Headers), m.Headers)
		}
		s := m.Summary()
		if len(s.To) != 1 || clean(email) == email && s.To[0].Email != email {
			t.Fatalf("%q became %+v", email, s.To)
		}
		if got := *s.Subject; got != strings.TrimLeft(clean(subject), " ") {
			t.Fatalf("%q became %q", subject, got)
		}
	})
}

// An address with a quote that never ends would take the next address with it.
func TestOpenQuote(t *testing.T) {
	for email, ok := range map[string]bool{
		`"\"`:      false,
		`"a\"`:     false,
		`"a`:       false,
		`"`:        false,
		`"a\\"@x`:  true,
		`"a\"b"@x`: true,
		`"a, b"@x`: true,
		`"a"@x`:    true,
	} {
		text, err := formatAddresses([]Address{{Email: email}, {Email: "bob@example.com"}})
		if (err == nil) != ok {
			t.Errorf("%s: %q %v", email, text, err)
		}
		if err == nil {
			if got := parseAddresses(text); len(got) != 2 || got[0].Email != email || got[1].Email != "bob@example.com" {
				t.Errorf("%s became %+v", email, got)
			}
		}
	}
}

func anything(int) bool { return true }

// TestCostOfHostileMail has input that was once slow or large. The time limits
// are far above what is normal.
func TestCostOfHostileMail(t *testing.T) {
	quick := func(what string, fn func()) {
		t.Helper()
		start := time.Now()
		if fn(); time.Since(start) > 5*time.Second {
			t.Errorf("%s took %v", what, time.Since(start))
		}
	}
	for _, s := range []string{"re:", "[a]", "re[", "re:[", "(fwd)", "fwd: [x] "} {
		quick("the subject "+s, func() { BaseSubject(strings.Repeat(s, 2_000_000/len(s)) + "x") })
	}
	var words []string
	for i := range maxTerms {
		words = append(words, strings.Repeat("a", 4000+i)+"b")
	}
	quick("long words", func() { highlight(strings.Repeat("a", maxSearched), words, maxSnippet) })
	quick("many matches", func() { highlight(strings.Repeat("a", maxSearched), append(words, "a"), 0) })

	m, err := Parse([]byte("Subject: x\r\nTo: " + strings.Repeat("a,", 900_000) + "\r\nReferences: " + strings.Repeat("<a>", 60_000) + "\r\n\r\nhi"))
	if err != nil {
		t.Fatal(err)
	}
	if s := m.Summary(); len(s.To) != maxList || len(s.References) != maxList {
		t.Errorf("%d addresses and %d references", len(s.To), len(s.References))
	}
	if g := parseGroups(strings.Repeat("a:;", 50_000)); len(g) != maxList {
		t.Errorf("%d groups", len(g))
	}
	m, err = Parse([]byte("Subject: x\n" + strings.Repeat("ab:\n", 1<<20) + "\nthe text"))
	if err != nil || len(m.Headers) > 50_000 || !m.irregular || m.Text() != "the text" {
		t.Errorf("%d fields, %v", len(m.Headers), err)
	}
}

// Without this, all of the answer would be in memory before it is refused.
func TestStopsEarly(t *testing.T) {
	m, err := Parse([]byte("Content-Type: multipart/mixed; boundary=b\r\n\r\n" + strings.Repeat("--b\r\n\r\n\r\n", 1900) + "--b--\r\n"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for i := range maxProperties {
		names = append(names, fmt.Sprintf("header:x%d", i))
	}
	if n := testing.AllocsPerRun(1, func() {
		v := view{Properties: []string{"bodyStructure", "attachments", "textBody"}, BodyProperties: names}
		if err := v.check(nil, 10_000); err != nil {
			t.Fatal(err)
		}
		if _, err := v.show("b", m, nil); err != jmap.ErrRequestTooLarge {
			t.Error(err)
		}
	}); n > 5_000 {
		t.Errorf("%v allocations", n)
	}
}

// Other software may read a second From where we no longer see fields.
func TestIrregularHeaders(t *testing.T) {
	for raw, want := range map[string]bool{
		"From: a@x\r\n\r\nhi": false,
		"From: a@x\r\n":       false,
		"From: a@x\r\nnot a field\r\nFrom: b@y\r\n\r\nhi":                                true,
		"From a@x\nFrom: a@x\n\nhi":                                                      true,
		"From: a@x\r\nX: " + strings.Repeat("y", maxHeaders) + "\r\nFrom: b@y\r\n\r\nhi": true,
	} {
		m, err := Parse([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		if m.irregular != want {
			t.Errorf("%.60q: %v", raw, m.irregular)
		}
	}
}
