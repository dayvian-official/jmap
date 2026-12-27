package contacts

import (
	"context"
	"encoding/json/v2"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"
	"uuid"

	"github.com/dayvian-official/jmap"
	"github.com/dayvian-official/jmap/internal/storage"
	"github.com/dayvian-official/jmap/principals"
)

func (m *server) checkBook(ctx context.Context, account jmap.ID, before, after *AddressBook) error {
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
	return principals.CheckShares(ctx, account, before.MyRights.MayShare, before.MyRights, before.ShareWith, after.ShareWith)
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

// useFiles checks the files that are new in a card.
func useFiles(ctx context.Context, before, after *Card) error {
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
		kind, ok := storage.File(ctx, one.BlobID)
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
			if kind, err = storage.TypeOf(ctx, m.jmap, c.To, one.BlobID); err == nil {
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
