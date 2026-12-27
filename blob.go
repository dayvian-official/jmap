package jmap

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Blobs stores files. Their content never changes.
//
// A file that no object refers to must stay for at least an hour, and only the
// person who uploaded it may read it, also in a shared account. [UserFrom]
// tells who is asking. When someone uploads too much, delete their oldest
// unused files first (RFC 8620, section 6).
type Blobs interface {
	// Upload stores the content and returns its ID. Read to the end, and
	// store nothing if reading fails.
	Upload(ctx context.Context, account ID, contentType string, content io.Reader) (ID, error)

	// Download returns the content. If that is also an [io.Seeker], clients
	// can fetch a part of it. Return [ErrNotFound] if the file does not exist
	// or this person may not read it.
	Download(ctx context.Context, account ID, blob ID) (io.ReadCloser, error)
}

// trackedReader remembers how much was read and why it stopped.
type trackedReader struct {
	r   io.Reader
	n   int64
	err error
}

func (t *trackedReader) Read(p []byte) (int, error) {
	n, err := t.r.Read(p)
	t.n += int64(n)
	if err != nil && t.err == nil {
		t.err = err
	}
	return n, err
}

// store uploads content and checks that the store read all of it.
func (s *Server) store(ctx context.Context, account ID, contentType string, content io.Reader) (ID, int64, error) {
	t := &trackedReader{r: content}
	id, err := s.Blobs.Upload(ctx, account, contentType, t)
	if t.err != nil && t.err != io.EOF {
		return "", 0, &readError{t.err}
	}
	if err != nil {
		return "", 0, err
	}
	if t.err == nil {
		if n, _ := t.Read(make([]byte, 1)); n > 0 {
			return "", 0, errors.New("the store did not read the whole upload")
		}
		if t.err != nil && t.err != io.EOF {
			return "", 0, &readError{t.err}
		}
	}
	if !id.Valid() {
		return "", 0, fmt.Errorf("the store returned the invalid blob ID %q", id)
	}
	return id, t.n, nil
}

type readError struct{ err error }

func (e *readError) Error() string { return "reading the upload: " + e.err.Error() }
func (e *readError) Unwrap() error { return e.err }

func (s *Server) serveUpload(w http.ResponseWriter, r *http.Request, u User) {
	account, ok := httpAccount(u, r.PathValue("account"))
	if !ok {
		problem(w, http.StatusNotFound, "about:blank", "", "There is no such account.")
		return
	}
	if account.ReadOnly {
		problem(w, http.StatusForbidden, "about:blank", "", "The account is read-only.")
		return
	}
	leave := s.enter("upload", u.Name, s.limits.ConcurrentUploads)
	if leave == nil {
		problem(w, http.StatusTooManyRequests, requestError+"limit", "maxConcurrentUpload", "Too many uploads at the same time.")
		return
	}
	defer leave()

	contentType := r.Header.Get("Content-Type")
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	body := http.MaxBytesReader(w, r.Body, int64(s.limits.SizeUpload))
	id, size, err := s.store(WithUser(r.Context(), u), account.ID, contentType, body)
	if err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			problem(w, http.StatusRequestEntityTooLarge, requestError+"limit", "maxSizeUpload", "The file is too large.")
		} else if _, ok := errors.AsType[*readError](err); ok {
			problem(w, http.StatusBadRequest, "about:blank", "", "The upload was cut off.")
		} else {
			s.httpError(w, r, "upload", err)
		}
		return
	}
	// The standard does not say which code, and some clients only accept 200.
	respond(w, http.StatusOK, "application/json", struct {
		AccountID ID     `json:"accountId"`
		BlobID    ID     `json:"blobId"`
		Type      string `json:"type"`
		Size      int64  `json:"size"`
	}{account.ID, id, contentType, size})
}

func (s *Server) serveDownload(w http.ResponseWriter, r *http.Request, u User) {
	account, ok := httpAccount(u, r.PathValue("account"))
	blob := ID(r.PathValue("blob"))
	if !ok || !blob.Valid() {
		problem(w, http.StatusNotFound, "about:blank", "", "There is no such file.")
		return
	}
	leave := s.enter("download", u.Name, s.limits.ConcurrentDownloads)
	if leave == nil {
		problem(w, http.StatusTooManyRequests, "about:blank", "", "Too many downloads at the same time.")
		return
	}
	defer leave()
	content, err := s.Blobs.Download(WithUser(r.Context(), u), account.ID, blob)
	if err != nil {
		s.httpError(w, r, "download", err)
		return
	}
	defer content.Close()

	h := w.Header()
	h.Set("Content-Type", safeType(r.URL.Query().Get("type")))
	h.Set("Content-Disposition", attachment(r.PathValue("name")))
	h.Set("Cache-Control", "private, immutable, max-age=31536000")
	// The file comes from anyone, so a browser must never run it.
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "sandbox; default-src 'none'")
	if seeker, ok := content.(io.ReadSeeker); ok {
		h.Set("ETag", `"`+string(blob)+`"`)
		http.ServeContent(w, r, "", time.Time{}, seeker)
		return
	}
	if _, err := io.Copy(w, content); err != nil {
		if r.Context().Err() == nil {
			s.report(r, "download", err)
		}
		panic(http.ErrAbortHandler) // so the client does not take half a file for a whole one
	}
}

func safeType(t string) string {
	mediaType, params, err := mime.ParseMediaType(t)
	if err != nil || !strings.Contains(mediaType, "/") {
		return "application/octet-stream"
	}
	if t = mime.FormatMediaType(mediaType, params); t == "" {
		return "application/octet-stream"
	}
	return t
}

func attachment(name string) string {
	name = strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return -1
		}
		return r
	}, name)
	if v := mime.FormatMediaType("attachment", map[string]string{"filename": name}); v != "" {
		return v
	}
	return "attachment; filename*=UTF-8''" + url.PathEscape(name)
}

func httpAccount(u User, id string) (Account, bool) {
	for _, a := range u.Accounts {
		if string(a.ID) == id {
			return a, true
		}
	}
	return Account{}, false
}

// httpError answers a failed upload or download.
func (s *Server) httpError(w http.ResponseWriter, r *http.Request, method string, err error) {
	e, ok := errors.AsType[*Error](err)
	if !ok {
		s.report(r, method, err)
		problem(w, http.StatusInternalServerError, "about:blank", "", "The server could not process this.")
		return
	}
	status := http.StatusBadRequest
	switch e.Type {
	case "notFound":
		status = http.StatusNotFound
	case "forbidden", "overQuota":
		status = http.StatusForbidden
	case "tooLarge":
		status = http.StatusRequestEntityTooLarge
	case "serverUnavailable":
		status = http.StatusServiceUnavailable
	}
	problem(w, status, "about:blank", "", e.Error())
}

func copyBlobs(ctx context.Context, c *Call) (any, error) {
	var in struct {
		From *ID  `json:"fromAccountId"`
		To   *ID  `json:"accountId"`
		IDs  []ID `json:"blobIds"`
	}
	if err := c.decode(&in); err != nil {
		return nil, err
	}
	if in.IDs == nil || in.From == nil {
		return nil, badArguments("fromAccountId and blobIds are required")
	}
	to, err := c.account(in.To, "")
	if err != nil {
		return nil, err
	}
	from, err := c.account(in.From, "")
	if err != nil {
		return nil, &Error{Type: "fromAccountNotFound"}
	}
	if from.ID == to.ID {
		return nil, badArguments("the accounts must be different")
	}
	if to.ReadOnly {
		return nil, &Error{Type: "accountReadOnly"}
	}
	if len(in.IDs) > c.server.limits.ObjectsInSet {
		return nil, ErrRequestTooLarge
	}
	var copied map[ID]*ID
	var failed map[ID]*Error
	for _, id := range in.IDs {
		if copied[id] != nil || failed[id] != nil {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, err // the client is gone
		}
		made, err := copyBlob(ctx, c.server, from.ID, to.ID, id)
		if err == nil {
			put(&copied, id, &made)
			continue
		}
		e, ok := errors.AsType[*Error](err)
		if !ok {
			c.report(err)
			e = &Error{Type: "serverFail"}
		}
		put(&failed, id, e)
	}
	return withNulls(struct {
		From      ID            `json:"fromAccountId"`
		To        ID            `json:"accountId"`
		Copied    map[ID]*ID    `json:"copied"`
		NotCopied map[ID]*Error `json:"notCopied"`
	}{from.ID, to.ID, copied, failed})
}

// CopyBlob copies a file to another account and returns its new ID. Use it in
// methods of your own, inside a call.
func (s *Server) CopyBlob(ctx context.Context, from, to, id ID) (ID, error) {
	if s.Blobs == nil {
		return "", ErrNotFound
	}
	return copyBlob(ctx, s, from, to, id)
}

func copyBlob(ctx context.Context, s *Server, from, to, id ID) (ID, error) {
	if !id.Valid() {
		return "", ErrNotFound
	}
	content, err := s.Blobs.Download(ctx, from, id)
	if err != nil {
		return "", err
	}
	defer content.Close()
	made, _, err := s.store(ctx, to, "application/octet-stream", content)
	return made, err
}
