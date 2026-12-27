package mail

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/dayvian-official/jmap"
)

// blobs adds the parts of messages to the files in storage. The ID of a part is
// "p-", its number, "-" and the ID of the message. Whoever may read a message
// may read its parts, because the message is loaded first.
type blobs struct {
	jmap.Blobs
	limit int64
}

const maxNested = 8 // messages inside messages

func partBlob(message jmap.ID, part string) jmap.ID {
	return "p-" + jmap.ID(part) + "-" + message
}

func splitBlob(id jmap.ID) (message jmap.ID, part string, ok bool) {
	rest, ok := strings.CutPrefix(string(id), "p-")
	if !ok {
		return id, "", false
	}
	part, whole, ok := strings.Cut(rest, "-")
	if !ok || part == "" || strings.Trim(part, "0123456789") != "" {
		return id, "", false
	}
	return jmap.ID(whole), part, true
}

func (b blobs) Upload(ctx context.Context, account jmap.ID, contentType string, content io.Reader) (jmap.ID, error) {
	id, err := b.Blobs.Upload(ctx, account, contentType, content)
	if _, _, part := splitBlob(id); err == nil && part {
		return "", fmt.Errorf("mail: storage uses the blob ID %q, which looks like a part of a message", id)
	}
	return id, err
}

func (b blobs) Download(ctx context.Context, account, id jmap.ID) (io.ReadCloser, error) {
	if _, _, part := splitBlob(id); !part {
		return b.Blobs.Download(ctx, account, id)
	}
	content, err := b.read(ctx, account, id, 0)
	if err != nil {
		return nil, err
	}
	return file{bytes.NewReader(content)}, nil
}

type file struct{ *bytes.Reader }

func (file) Close() error { return nil }

func (b blobs) read(ctx context.Context, account, id jmap.ID, depth int) ([]byte, error) {
	if message, part, ok := splitBlob(id); ok {
		if depth >= maxNested {
			return nil, jmap.ErrNotFound
		}
		m, err := b.parse(ctx, account, message, depth+1)
		if err != nil {
			return nil, err
		}
		for _, p := range m.All() {
			if p.ID == part {
				return p.Content(), nil
			}
		}
		return nil, jmap.ErrNotFound
	}
	r, err := b.Blobs.Download(ctx, account, id)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	content, err := io.ReadAll(io.LimitReader(r, b.limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(content)) > b.limit {
		return nil, jmap.ErrTooLarge
	}
	return content, nil
}

// opened remembers the latest message of which a call read a part, because a
// call can ask for many parts of it. It also limits how much is read for parts.
type opened struct {
	account, id jmap.ID
	message     *Message
	left        int64
}

type openedKey struct{}

// reading is for calls that can read many parts.
func (b blobs) reading(next jmap.Handler) jmap.Handler {
	return func(ctx context.Context, c *jmap.Call) (any, error) {
		return next(b.ForCall(ctx), c)
	}
}

// ForCall is what methods of package jmap itself use for the same.
func (b blobs) ForCall(ctx context.Context) context.Context {
	return context.WithValue(ctx, openedKey{}, &opened{left: 2 * b.limit})
}

func (b blobs) parse(ctx context.Context, account, id jmap.ID, depth int) (*Message, error) {
	o, _ := ctx.Value(openedKey{}).(*opened)
	if o != nil && o.message != nil && o.account == account && o.id == id {
		return o.message, nil
	}
	if o != nil && o.left < 0 {
		return nil, jmap.ErrTooLarge
	}
	raw, err := b.read(ctx, account, id, depth)
	if err != nil {
		return nil, err
	}
	m, err := Parse(raw)
	if err != nil {
		return nil, jmap.ErrNotFound
	}
	if o != nil {
		o.account, o.id, o.message, o.left = account, id, m, o.left-int64(len(raw))
	}
	return m, nil
}

// load returns a whole file. The error is jmap.ErrNotFound for an ID that
// cannot exist as well.
func (m *server) load(ctx context.Context, account, id jmap.ID) ([]byte, error) {
	if !id.Valid() {
		return nil, jmap.ErrNotFound
	}
	content, err := m.blobs.(blobs).read(ctx, account, id, 0)
	if errors.Is(err, jmap.ErrForbidden) {
		return nil, jmap.ErrNotFound
	}
	return content, err
}
