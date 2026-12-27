package jmap

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"hash"
	"io"
	"slices"
	"strings"
	"unicode/utf8"
)

// BlobCapability is the capability of RFC 9404.
const BlobCapability = "urn:ietf:params:jmap:blob"

// BlobMethods sets up [RegisterBlobs].
type BlobMethods struct {
	// MaxSize is how large a file can be that a client makes with Blob/upload.
	// The default is 5,000,000 bytes, and Limits.SizeUpload is the maximum. The
	// whole file is in memory.
	MaxSize int

	// Lookup finds the objects that contain a file. The key is a type, such as
	// "Email". The function gets IDs of files, and returns the objects for each
	// of them that this user may see. Leave out what a client cannot search for.
	Lookup map[string]func(ctx context.Context, account ID, blobs []ID) (map[ID][]ID, error)
}

const (
	maxSources = 100  // that one new file is made of
	maxOpened  = 1000 // files in one call
)

// digests that clients can ask for, the best first.
var digests = []string{"sha-256", "sha-512", "sha"}

func newDigest(name string) hash.Hash {
	switch name {
	case "sha-256":
		return sha256.New()
	case "sha-512":
		return sha512.New()
	}
	return sha1.New() // for older clients, and nothing here trusts it
}

// RegisterBlobs lets clients make and read small files in a normal request, and
// find the objects that a file is in. [Server.Blobs] has to be set.
func RegisterBlobs(s *Server, m BlobMethods) {
	s.Handle(BlobCapability, "Blob/upload", m.upload)
	s.Handle(BlobCapability, "Blob/get", m.get)
	s.Handle(BlobCapability, "Blob/lookup", m.lookup)
	types := []string{}
	for name := range m.Lookup {
		types = append(types, name)
	}
	slices.Sort(types)
	s.Describe(BlobCapability, nil, func(Account) any {
		return map[string]any{
			"maxSizeBlobSet": m.max(s), "maxDataSources": maxSources, "supportedTypeNames": types, "supportedDigestAlgorithms": digests,
		}
	})
}

func (m BlobMethods) max(s *Server) int {
	if m.MaxSize <= 0 {
		return min(5_000_000, s.limits.SizeUpload)
	}
	return min(m.MaxSize, s.limits.SizeUpload)
}

// blobReader reads parts of files, and limits the work of one call.
type blobReader struct {
	s       *Server
	account ID
	left    int64 // bytes
	opened  int
}

func (c *Call) blobReader(ctx context.Context, account ID) (context.Context, *blobReader, error) {
	if c.server.Blobs == nil {
		return nil, nil, &Error{Type: "accountNotSupportedByMethod"}
	}
	// A store can keep something open during the call.
	if b, ok := c.server.Blobs.(interface {
		ForCall(context.Context) context.Context
	}); ok {
		ctx = b.ForCall(ctx)
	}
	return ctx, &blobReader{s: c.server, account: account, left: 4 * int64(c.server.limits.SizeUpload)}, nil
}

// blobPart is a part of a file.
type blobPart struct {
	size      int64 // of the whole file
	truncated bool  // the file ends before the part does
}

var errBadRange = errors.New("the offset or length is negative")

// read copies a part of a file to w. A nil length means up to the end. If w is
// nil, it only looks up the size.
func (b *blobReader) read(ctx context.Context, id ID, offset int64, length *int64, limit int, w io.Writer) (out blobPart, err error) {
	if offset < 0 || length != nil && *length < 0 {
		return out, errBadRange
	}
	if b.opened++; b.opened > maxOpened {
		return out, ErrRequestTooLarge
	}
	if !id.Valid() {
		return out, ErrNotFound
	}
	f, err := b.s.Blobs.Download(ctx, b.account, id)
	if errors.Is(err, ErrForbidden) {
		err = ErrNotFound
	}
	if err != nil {
		return out, err
	}
	defer f.Close()
	content := &spender{f, b}
	seeker, _ := f.(io.Seeker)
	if seeker != nil {
		if out.size, err = seeker.Seek(0, io.SeekEnd); err != nil {
			return out, err
		}
		if _, err = seeker.Seek(min(offset, out.size), io.SeekStart); err != nil {
			return out, err
		}
	} else if out.size, err = io.CopyN(io.Discard, content, offset); err != nil && err != io.EOF {
		return out, err
	}
	n := int64(0)
	if w != nil {
		var part io.Reader = content
		if length != nil {
			part = io.LimitReader(content, *length)
		}
		// One more than the limit, to notice that there is more.
		if n, err = io.Copy(w, io.LimitReader(part, int64(limit)+1)); err != nil {
			return out, err
		}
		if n > int64(limit) {
			return out, ErrTooLarge
		}
	}
	if seeker == nil {
		rest, err := io.Copy(io.Discard, content)
		if err != nil {
			return out, err
		}
		out.size += n + rest
	}
	out.truncated = offset > out.size || length != nil && *length > out.size-offset
	return out, nil
}

type spender struct {
	r io.Reader
	b *blobReader
}

func (s *spender) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if s.b.left -= int64(n); s.b.left < 0 {
		return n, ErrRequestTooLarge
	}
	return n, err
}

type blobSource struct {
	Text   *string `json:"data:asText"`
	Base64 *string `json:"data:asBase64"`
	Blob   *ID     `json:"blobId"`
	Offset *int64  `json:"offset"`
	Length *int64  `json:"length"`
}

func (m BlobMethods) upload(ctx context.Context, c *Call) (any, error) {
	var in struct {
		AccountID *ID `json:"accountId"`
		Create    map[ID]*struct {
			Data []blobSource `json:"data"`
			Type *string      `json:"type"`
		} `json:"create"`
	}
	if err := c.decode(&in); err != nil {
		return nil, err
	}
	a, err := c.Account(in.AccountID)
	if err != nil {
		return nil, err
	}
	if a.ReadOnly {
		return nil, &Error{Type: "accountReadOnly"}
	}
	if in.Create == nil {
		return nil, badArguments("create is required")
	}
	if len(in.Create) > c.server.limits.ObjectsInSet {
		return nil, ErrRequestTooLarge
	}
	ctx, reader, err := c.blobReader(ctx, a.ID)
	if err != nil {
		return nil, err
	}
	type info struct {
		ID   ID     `json:"id"`
		Type string `json:"type"`
		Size int    `json:"size"`
	}
	var created map[ID]info
	var failed map[ID]*Error
	for _, ref := range sortedKeys(in.Create) {
		if err := ctx.Err(); err != nil {
			return nil, err // the client is gone
		}
		one := in.Create[ref]
		kind := "application/octet-stream"
		id, content, err := ID(""), []byte(nil), error(nil)
		switch {
		case !ref.Valid():
			err = Invalid("the creation ID is wrong")
		case one == nil || one.Data == nil:
			err = Invalid("", "data")
		case one.Type != nil && (len(*one.Type) > 255 || strings.ContainsFunc(*one.Type, func(r rune) bool { return r < ' ' || r > '~' })):
			err = Invalid("", "type")
		case len(one.Data) > maxSources:
			err = Invalid("there are too many sources", "data")
		default:
			if one.Type != nil && *one.Type != "" {
				kind = *one.Type
			}
			content, err = reader.join(ctx, c, one.Data, m.max(c.server))
		}
		if err == nil {
			id, _, err = c.server.store(ctx, a.ID, kind, bytes.NewReader(content))
		}
		if err != nil {
			e, ok := errors.AsType[*Error](err)
			if !ok {
				c.report(err)
				e = &Error{Type: "serverFail"}
			}
			put(&failed, ref, e)
			continue
		}
		c.Created(ref, id)
		put(&created, ref, info{id, kind, len(content)})
	}
	return withNulls(struct {
		AccountID  ID            `json:"accountId"`
		Created    map[ID]info   `json:"created"`
		NotCreated map[ID]*Error `json:"notCreated"`
	}{a.ID, created, failed})
}

// join makes one file out of all sources.
func (b *blobReader) join(ctx context.Context, c *Call, sources []blobSource, limit int) ([]byte, error) {
	tooLarge := &Error{Type: "tooLarge", Extra: map[string]any{"maxSize": limit}}
	var out bytes.Buffer
	for _, s := range sources {
		given := 0
		for _, is := range []bool{s.Text != nil, s.Base64 != nil, s.Blob != nil} {
			if is {
				given++
			}
		}
		if given != 1 || s.Blob == nil && (s.Offset != nil || s.Length != nil) {
			return nil, Invalid("each source needs one of data:asText, data:asBase64 and blobId", "data")
		}
		switch {
		case s.Text != nil:
			out.WriteString(*s.Text)
		case s.Base64 != nil:
			// The decoder of Go skips line breaks, which are not allowed here.
			content, err := base64.StdEncoding.Strict().DecodeString(*s.Base64)
			if err != nil || strings.ContainsAny(*s.Base64, "\r\n") {
				return nil, Invalid("the base64 is wrong", "data")
			}
			out.Write(content)
		default:
			offset := int64(0)
			if s.Offset != nil {
				offset = *s.Offset
			}
			part, err := b.read(ctx, c.Resolve(*s.Blob), offset, s.Length, limit-out.Len(), &out)
			switch {
			case errors.Is(err, ErrNotFound):
				return nil, &Error{Type: "blobNotFound", Extra: map[string]any{"notFound": []ID{*s.Blob}}}
			case errors.Is(err, ErrTooLarge):
				return nil, tooLarge
			case errors.Is(err, errBadRange) || err == nil && part.truncated:
				return nil, Invalid("the file does not have this range", "data")
			case err != nil:
				return nil, err
			}
		}
		if out.Len() > limit {
			return nil, tooLarge
		}
	}
	return out.Bytes(), nil
}

func (m BlobMethods) get(ctx context.Context, c *Call) (any, error) {
	var in struct {
		AccountID  *ID      `json:"accountId"`
		IDs        []ID     `json:"ids"`
		Properties []string `json:"properties"`
		Offset     *int64   `json:"offset"`
		Length     *int64   `json:"length"`
	}
	if err := c.decode(&in); err != nil {
		return nil, err
	}
	a, err := c.Account(in.AccountID)
	if err != nil {
		return nil, err
	}
	if in.IDs == nil {
		return nil, badArguments("ids is required, because nobody can list all files")
	}
	if len(in.IDs) > c.server.limits.ObjectsInGet {
		return nil, ErrRequestTooLarge
	}
	if in.Properties == nil {
		in.Properties = []string{"data", "size"}
	}
	want := map[string]bool{}
	var algorithms []string
	for _, name := range in.Properties {
		if want[name] {
			continue
		}
		want[name] = true
		algorithm, isDigest := strings.CutPrefix(name, "digest:")
		switch {
		case isDigest && slices.Contains(digests, algorithm):
			algorithms = append(algorithms, algorithm)
		case !slices.Contains([]string{"id", "size", "data", "data:asText", "data:asBase64"}, name):
			return nil, badArguments("there is no property " + name)
		}
	}
	ctx, reader, err := c.blobReader(ctx, a.ID)
	if err != nil {
		return nil, err
	}
	data := want["data"] || want["data:asText"] || want["data:asBase64"]
	offset := int64(0)
	if in.Offset != nil {
		offset = *in.Offset
	}
	list, missing := []any{}, []ID{}
	seen := map[ID]bool{}
	left := c.left
	for _, asked := range in.IDs {
		if err := ctx.Err(); err != nil {
			return nil, err // the client is gone
		}
		id := c.Resolve(asked)
		if seen[id] {
			continue
		}
		seen[id] = true
		var content bytes.Buffer
		var to []io.Writer
		limit := int(min(reader.left, 1<<40)) // a digest does not keep the content
		if data {
			to, limit = append(to, &content), max(left, 0)
		}
		sums := make([]hash.Hash, len(algorithms))
		for i, name := range algorithms {
			sums[i] = newDigest(name)
			to = append(to, sums[i])
		}
		var w io.Writer
		if to != nil {
			w = io.MultiWriter(to...)
		}
		part, err := reader.read(ctx, id, offset, in.Length, limit, w)
		switch {
		case errors.Is(err, ErrNotFound):
			missing = append(missing, id)
			continue
		case errors.Is(err, ErrTooLarge):
			return nil, ErrRequestTooLarge
		case errors.Is(err, errBadRange):
			return nil, badArguments(err.Error())
		case err != nil:
			return nil, err
		}
		out := map[string]any{"id": id}
		if want["size"] {
			out["size"] = part.size
		}
		if part.truncated && to != nil {
			out["isTruncated"] = true
		}
		text := utf8.Valid(content.Bytes())
		if (want["data"] || want["data:asText"]) && !text {
			out["isEncodingProblem"] = true
		}
		if want["data:asText"] || want["data"] && text {
			out["data:asText"] = nil
			if text {
				out["data:asText"] = content.String()
			}
		}
		if want["data:asBase64"] || want["data"] && !text {
			out["data:asBase64"] = content.Bytes() // JSON writes it as base64
		}
		for i, name := range algorithms {
			out["digest:"+name] = sums[i].Sum(nil)
		}
		b, err := json.Marshal(out)
		if err != nil {
			return nil, err
		}
		if left -= len(b); left < 0 {
			return nil, ErrRequestTooLarge
		}
		list = append(list, out)
	}
	return struct {
		AccountID ID    `json:"accountId"`
		List      []any `json:"list"`
		NotFound  []ID  `json:"notFound"`
	}{a.ID, list, missing}, nil
}

func (m BlobMethods) lookup(ctx context.Context, c *Call) (any, error) {
	var in struct {
		AccountID *ID      `json:"accountId"`
		Types     []string `json:"typeNames"`
		IDs       []ID     `json:"ids"`
	}
	if err := c.decode(&in); err != nil {
		return nil, err
	}
	a, err := c.Account(in.AccountID)
	if err != nil {
		return nil, err
	}
	if in.Types == nil || in.IDs == nil {
		return nil, badArguments("typeNames and ids are required")
	}
	if len(in.IDs) > c.server.limits.ObjectsInGet {
		return nil, ErrRequestTooLarge
	}
	type found struct {
		ID      ID              `json:"id"`
		Matched map[string][]ID `json:"matchedIds"`
	}
	list := []found{}
	var ask []ID
	seen := map[ID]bool{}
	for _, asked := range in.IDs {
		if id := c.Resolve(asked); !seen[id] {
			seen[id] = true
			list = append(list, found{id, map[string][]ID{}})
			if id.Valid() {
				ask = append(ask, id)
			}
		}
	}
	slices.Sort(in.Types)
	for _, name := range slices.Compact(in.Types) {
		look := m.Lookup[name]
		if look == nil || !c.Uses(name) {
			return nil, &Error{Type: "unknownDataType"}
		}
		var matches map[ID][]ID
		if len(ask) > 0 {
			if matches, err = look(ctx, a.ID, ask); err != nil {
				return nil, err
			}
		}
		for _, f := range list {
			// An unknown file looks the same as one that is in nothing.
			f.Matched[name] = append([]ID{}, matches[f.ID]...)
		}
	}
	return struct {
		AccountID ID      `json:"accountId"`
		List      []found `json:"list"`
		NotFound  []ID    `json:"notFound"`
	}{a.ID, list, []ID{}}, nil
}
