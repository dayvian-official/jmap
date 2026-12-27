package storage

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/dayvian-official/jmap"
)

// maxFiles is how many files one call can use.
const maxFiles = 1000

type filesKey struct{}

// WithFiles looks at the files that a client wants to use in a /set method,
// before the store starts a transaction. Use it with [jmap.Server.Wrap].
func WithFiles(s *jmap.Server) func(jmap.Handler) jmap.Handler {
	return func(next jmap.Handler) jmap.Handler {
		return func(ctx context.Context, c *jmap.Call) (any, error) {
			ids := map[jmap.ID]bool{}
			for _, name := range []string{"create", "update"} {
				var v any
				if raw := c.Args[name]; raw == nil {
					continue
				} else if err := json.Unmarshal(raw, &v); err != nil {
					return nil, err
				}
				EachFile(v, func(id jmap.ID) jmap.ID { ids[id] = true; return id })
			}
			if len(ids) == 0 {
				return next(ctx, c)
			}
			if len(ids) > maxFiles {
				return nil, jmap.ErrRequestTooLarge
			}
			var id *jmap.ID
			if raw := c.Args["accountId"]; raw != nil && json.Unmarshal(raw, &id) != nil {
				return next(ctx, c) // which refuses it
			}
			account, err := c.Account(id)
			if err != nil {
				return nil, err
			}
			types := map[jmap.ID]string{}
			for id := range ids {
				kind, err := TypeOf(ctx, s, account.ID, id)
				if _, ok := errors.AsType[*jmap.Error](err); ok {
					continue // the check of the object refuses what is missing
				} else if err != nil {
					return nil, err
				}
				types[id] = kind
			}
			return next(context.WithValue(ctx, filesKey{}, types), c)
		}
	}
}

// File returns the type of a file that [WithFiles] found.
func File(ctx context.Context, id jmap.ID) (kind string, ok bool) {
	types, _ := ctx.Value(filesKey{}).(map[jmap.ID]string)
	kind, ok = types[id]
	return kind, ok
}

// EachFile calls fn for every "blobId" in decoded JSON, also in a patch, and
// puts what it returns in its place.
func EachFile(v any, fn func(jmap.ID) jmap.ID) {
	switch v := v.(type) {
	case map[string]any:
		for name, one := range v {
			if id, ok := one.(string); ok && (name == "blobId" || strings.HasSuffix(name, "/blobId")) {
				v[name] = string(fn(jmap.ID(id)))
			}
			EachFile(one, fn)
		}
	case []any:
		for _, one := range v {
			EachFile(one, fn)
		}
	}
}

// TypeOf looks at the beginning of a file to see what it is.
func TypeOf(ctx context.Context, s *jmap.Server, account, id jmap.ID) (string, error) {
	if s.Blobs == nil || !id.Valid() {
		return "", jmap.ErrNotFound
	}
	f, err := s.Blobs.Download(ctx, account, id)
	if err != nil {
		return "", err
	}
	defer f.Close()
	start, err := io.ReadAll(io.LimitReader(f, 512))
	return http.DetectContentType(start), err
}
