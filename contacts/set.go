package contacts

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"
	"uuid"

	"github.com/dayvian-official/jmap"
)

func (m *server) checkBook(_ context.Context, _ jmap.ID, before, after *AddressBook) error {
	var bad []string
	if after.Name == "" || len(after.Name) > 255 || hasControl(after.Name) {
		bad = append(bad, "name")
	}
	if after.SortOrder < 0 || after.SortOrder >= 1<<31 {
		bad = append(bad, "sortOrder")
	}
	if bad != nil {
		return jmap.Invalid("", bad...)
	}
	if before == nil {
		if m.Limits.FixedAddressBooks {
			return jmap.ErrForbidden
		}
		return nil
	}
	return checkSharing(before.MyRights, before.ShareWith, after.ShareWith)
}

// checkSharing refuses a change by someone who may not share, and giving a
// right that this person does not have.
func checkSharing(mine Rights, before, after jmap.Shares[Rights]) error {
	for id, now := range after {
		was, ok := before[id]
		if ok && was == now {
			continue
		}
		if !mine.MayShare {
			return jmap.ErrForbidden
		}
		if now.beyond(was, mine) {
			return &jmap.Error{Type: "forbidden", Description: "You cannot give a right that you do not have."}
		}
	}
	for id := range before {
		if _, ok := after[id]; !ok && !mine.MayShare {
			return jmap.ErrForbidden
		}
	}
	return nil
}

func (m *server) checkCard(ctx context.Context, _ jmap.ID, before, after *Card) error {
	if len(after.AddressBookIDs) == 0 {
		return jmap.Invalid("a card is in at least one address book", "addressBookIds")
	}
	if most := m.Limits.AddressBooksPerCard; most > 0 && len(after.AddressBookIDs) > most {
		return jmap.Invalid("the card is in too many address books", "addressBookIds")
	}
	now := jmap.UTCDate{Time: time.Now().UTC().Truncate(time.Second)}
	if before == nil {
		if after.UID == "" {
			after.UID = "urn:uuid:" + uuid.NewV4().String()
		}
		if after.Created == nil {
			after.Created = &now
		}
		if after.Updated == nil {
			after.Updated = &now
		}
	}
	if !jmap.IsCopy(ctx) { // prepareCopy did this
		if err := useFiles(ctx, before, after); err != nil {
			return err
		}
	}
	raw, err := json.Marshal(after, json.Deterministic(true))
	if err != nil {
		return err
	}
	if len(raw) > m.Limits.CardSize {
		return jmap.ErrTooLarge
	}
	found := problems(after)
	if before != nil {
		// A card from elsewhere can have mistakes. They must not stop someone
		// from changing the rest.
		if len(found) > 0 {
			old := problems(before)
			for i := len(found) - 1; i >= 0; i-- {
				if slices.Contains(old, found[i]) {
					found = slices.Delete(found, i, i+1)
				}
			}
		}
		was, err := json.Marshal(before, json.Deterministic(true))
		if err != nil {
			return err
		}
		if string(was) != string(raw) && sameTime(before.Updated, after.Updated) {
			after.Updated = &now
		}
	}
	return refuse(found)
}

func sameTime(a, b *jmap.UTCDate) bool {
	return a == b || a != nil && b != nil && a.Equal(b.Time)
}

// maxFiles is how many files one call can use.
const maxFiles = 1000

type filesKey struct{}

// withFiles looks at the files that a client wants to use, before the store
// starts a transaction.
func (m *server) withFiles(next jmap.Handler) jmap.Handler {
	return func(ctx context.Context, c *jmap.Call) (any, error) {
		ids := map[jmap.ID]bool{}
		for _, name := range []string{"create", "update"} {
			var v any
			if raw := c.Args[name]; raw == nil {
				continue
			} else if err := json.Unmarshal(raw, &v); err != nil {
				return nil, err
			}
			collect(v, ids)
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
			kind, err := m.typeOf(ctx, account.ID, id)
			if _, ok := errors.AsType[*jmap.Error](err); ok {
				continue // useFiles refuses what is missing
			} else if err != nil {
				return nil, err
			}
			types[id] = kind
		}
		return next(context.WithValue(ctx, filesKey{}, types), c)
	}
}

// collect finds the files in the cards and patches that a client sent.
func collect(v any, ids map[jmap.ID]bool) {
	switch v := v.(type) {
	case map[string]any:
		for name, one := range v {
			if id, ok := one.(string); ok && (name == "blobId" || strings.HasSuffix(name, "/blobId")) {
				ids[jmap.ID(id)] = true
			}
			collect(one, ids)
		}
	case []any:
		for _, one := range v {
			collect(one, ids)
		}
	}
}

// typeOf looks at the beginning of a file to see what it is.
func (m *server) typeOf(ctx context.Context, account, id jmap.ID) (string, error) {
	if m.jmap.Blobs == nil || !id.Valid() {
		return "", jmap.ErrNotFound
	}
	f, err := m.jmap.Blobs.Download(ctx, account, id)
	if err != nil {
		return "", err
	}
	defer f.Close()
	start, err := io.ReadAll(io.LimitReader(f, 512))
	return http.DetectContentType(start), err
}

// useFiles checks the files that are new in a card.
func useFiles(ctx context.Context, before, after *Card) error {
	types, _ := ctx.Value(filesKey{}).(map[jmap.ID]string)
	known := map[jmap.ID]Media{}
	if before != nil {
		for _, one := range before.Media {
			known[one.BlobID] = one
		}
	}
	media := maps.Clone(after.Media) // before can have the same map
	for key, one := range media {
		if one.BlobID == "" {
			continue
		}
		was, old := known[one.BlobID]
		if old && one.Kind == was.Kind {
			if one.Kind == "photo" || one.Kind == "logo" {
				one.MediaType = was.MediaType
				media[key] = one
			}
			continue
		}
		kind, ok := types[one.BlobID]
		if old {
			kind, ok = was.MediaType, true
		}
		if !ok {
			return jmap.Invalid("the file in media does not exist", "media")
		}
		if err := one.use(kind); err != nil {
			return err
		}
		media[key] = one
	}
	after.Media = media
	return nil
}

// use sets the type of the file, given what is in it.
func (m *Media) use(kind string) error {
	if m.Kind != "photo" && m.Kind != "logo" {
		if m.MediaType == "" {
			m.MediaType = kind
		}
		return nil
	}
	if !strings.HasPrefix(kind, "image/") {
		return jmap.Invalid("a photo or logo must be an image", "media")
	}
	m.MediaType = kind
	return nil
}

// prepareCopy gives the other account its own files.
func (m *server) prepareCopy(ctx context.Context, c jmap.Copy[Card]) error {
	original := map[jmap.ID]bool{}
	for _, one := range c.Original.Media {
		original[one.BlobID] = true
	}
	copied := map[jmap.ID]jmap.ID{} // a card can use a file more than once
	for key, one := range c.New.Media {
		if one.BlobID == "" {
			continue
		}
		var err error
		if id := one.BlobID; original[id] {
			if copied[id] == "" {
				copied[id], err = m.jmap.CopyBlob(ctx, c.From, c.To, id)
			}
			one.BlobID = copied[id]
		} else {
			var kind string
			if kind, err = m.typeOf(ctx, c.To, one.BlobID); err == nil {
				err = one.use(kind)
			}
		}
		if errors.Is(err, jmap.ErrNotFound) {
			return jmap.Invalid("the file in media does not exist", "media")
		} else if err != nil {
			return err
		}
		c.New.Media[key] = one
	}
	return nil
}
