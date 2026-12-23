package mail

import (
	"bytes"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/encoding/htmlindex"
	"golang.org/x/text/unicode/norm"
)

// decodeCharset converts text to UTF-8 and reports whether all of it was right.
// If the charset is missing, unknown or wrong, it guesses.
func decodeCharset(b []byte, charset string) (string, bool) {
	charset = strings.ToLower(strings.TrimSpace(charset))
	switch charset {
	case "utf-8", "utf8":
		return strings.ToValidUTF8(string(b), "\uFFFD"), utf8.Valid(b)
	case "", "us-ascii", "ascii":
		if utf8.Valid(b) {
			return string(b), true
		}
	default:
		e, err := htmlindex.Get(charset)
		if err != nil {
			break
		}
		if name, _ := htmlindex.Name(e); name == "replacement" {
			break // a charset that browsers refuse to read
		}
		out, err := e.NewDecoder().Bytes(b)
		if err != nil {
			break
		}
		return string(out), !bytes.ContainsRune(out, utf8.RuneError)
	}
	if utf8.Valid(b) {
		return string(b), false
	}
	e, _ := htmlindex.Get("windows-1252")
	out, _ := e.NewDecoder().Bytes(b)
	return string(out), false
}

// clean removes control characters and gives equal characters equal bytes.
func clean(s string) string {
	return norm.NFC.String(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\t' {
			return -1
		}
		return r
	}, s))
}

// decodeBase64 skips everything that does not belong there.
func decodeBase64(b []byte) []byte {
	out := make([]byte, 0, len(b)/4*3)
	var bits uint32
	n := 0
	for _, c := range b {
		var v byte
		switch {
		case c >= 'A' && c <= 'Z':
			v = c - 'A'
		case c >= 'a' && c <= 'z':
			v = c - 'a' + 26
		case c >= '0' && c <= '9':
			v = c - '0' + 52
		case c == '+':
			v = 62
		case c == '/':
			v = 63
		case c == '=':
			// The end, or the start of a second text behind the first.
			out = flush(out, bits, n)
			bits, n = 0, 0
			continue
		default:
			continue
		}
		bits = bits<<6 | uint32(v)
		if n++; n == 4 {
			out = append(out, byte(bits>>16), byte(bits>>8), byte(bits))
			bits, n = 0, 0
		}
	}
	return flush(out, bits, n)
}

func flush(out []byte, bits uint32, n int) []byte {
	switch n {
	case 2:
		return append(out, byte(bits>>4))
	case 3:
		return append(out, byte(bits>>10), byte(bits>>2))
	}
	return out
}

func unhex(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	}
	return 0, false
}

// decodeQuoted reads quoted-printable text. It keeps what is not valid. In a
// header, "_" means a space.
func decodeQuoted(b []byte, header bool) []byte {
	out := make([]byte, 0, len(b))
	for i := 0; i < len(b); i++ {
		c := b[i]
		if header && c == '_' {
			out = append(out, ' ')
			continue
		}
		if c != '=' {
			out = append(out, c)
			continue
		}
		if i+2 < len(b) {
			hi, ok1 := unhex(b[i+1])
			lo, ok2 := unhex(b[i+2])
			if ok1 && ok2 {
				out = append(out, hi<<4|lo)
				i += 2
				continue
			}
		}
		// "=" at the end of a line joins it with the next one.
		j := i + 1
		for j < len(b) && (b[j] == ' ' || b[j] == '\t' || b[j] == '\r') {
			j++
		}
		if j == len(b) || b[j] == '\n' {
			i = j
			continue
		}
		out = append(out, c)
	}
	return out
}
