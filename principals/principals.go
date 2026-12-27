// Package principals adds the people, groups and rooms that data can be shared
// with (RFC 9670) to a server of package jmap.
//
// Types that can be shared, such as an address book, have a property "shareWith"
// of type [jmap.Shares]. [CheckShares] checks a change of it, and [Compare] tells
// for whom to make a [Notification].
//
// Most servers keep principals in one account that everyone can open. In
// Authenticate, put the principal of the user in [jmap.User.Principals], and the
// principal that an account belongs to in [jmap.Account.Owner]. Use
// [jmap.Account.Capabilities] to say which account has the principals.
package principals

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/mail"
	"slices"
	"strings"
	"unicode"

	"github.com/dayvian-official/jmap"
	"github.com/dayvian-official/jmap/internal/jsobject"
	"github.com/dayvian-official/jmap/internal/storage"
)

const (
	// Capability is the capability of RFC 9670.
	Capability = "urn:ietf:params:jmap:principals"
	// OwnerCapability is only used for accounts, to say who owns them.
	OwnerCapability = "urn:ietf:params:jmap:principals:owner"
)

// Config connects the server to your storage. Storage checks permissions itself,
// with [jmap.UserFrom].
type Config struct {
	// Principals stores the principals. See [Principal] for the rules. If it
	// also implements [jmap.Writer] or [jmap.Separate], clients can change
	// them, and storage returns [jmap.ErrForbidden] for what this user may not
	// change. People should be able to change their own name, description and
	// time zone, unless they could pretend to be someone else with it.
	//
	// If it does not implement [jmap.Querier] for [Filter], the package loads
	// all principals for each search.
	Principals jmap.Reader[Principal]

	// Notifications stores what each user has to hear about sharing. It
	// returns only those of the user who asks, also in its state. If it
	// implements [jmap.Writer] or [jmap.Separate], clients can dismiss them,
	// for which only Destroy is called.
	Notifications jmap.Reader[Notification]
}

// Principal is someone or something that data can be shared with.
type Principal struct {
	ID          jmap.ID `json:"id"`
	Type        string  `json:"type"` // "individual", "group", "resource", "location" or "other"
	Name        string  `json:"name"`
	Description *string `json:"description"`
	Email       *string `json:"email"`
	TimeZone    *string `json:"timeZone"` // such as "Europe/Amsterdam"

	// Capabilities has more about the principal for each capability. Each
	// value must become a JSON object.
	Capabilities map[string]any `json:"capabilities" jmap:"server"`

	// Open lists the accounts with data of this principal that the user may
	// open, also those that are [jmap.Account.Unlisted]. The package makes Accounts of it.
	Open     []jmap.Account `json:"-"`
	Accounts Accounts       `json:"accounts" jmap:"server"`
}

// Accounts are accounts by their ID. JMAP writes it as null if it is empty.
type Accounts map[jmap.ID]jmap.AccountInfo

// MarshalJSON implements [json.Marshaler].
func (a Accounts) MarshalJSON() ([]byte, error) {
	if len(a) == 0 {
		return []byte("null"), nil
	}
	return json.Marshal(map[jmap.ID]jmap.AccountInfo(a), json.Deterministic(true))
}

// Types are the types that a principal can have.
var Types = []string{"individual", "group", "resource", "location", "other"}

// Notification tells a user that their rights to an object changed. Only the
// server makes them.
//
// Combine changes of one object that come shortly after each other, because
// someone could otherwise create very many.
type Notification struct {
	ID              jmap.ID      `json:"id"`
	Created         jmap.UTCDate `json:"created" jmap:"server"`
	ChangedBy       Entity       `json:"changedBy" jmap:"server"`
	ObjectType      string       `json:"objectType" jmap:"server"` // such as "AddressBook"
	ObjectAccountID jmap.ID      `json:"objectAccountId" jmap:"server"`
	ObjectID        jmap.ID      `json:"objectId" jmap:"server"`
	OldRights       Rights       `json:"oldRights" jmap:"server"` // see [RightsOf]
	NewRights       Rights       `json:"newRights" jmap:"server"`
	Name            string       `json:"name" jmap:"server"` // of the object at the time
}

// Entity is who changed the rights.
type Entity struct {
	Name        string   `json:"name"`
	Email       *string  `json:"email"`
	PrincipalID *jmap.ID `json:"principalId"`
}

// Register adds principals and notifications to the server.
func Register(s *jmap.Server, c Config) {
	if c.Principals == nil || c.Notifications == nil {
		panic("principals: Principals and Notifications are required")
	}
	store := jmap.Checked(withAccounts(s, c.Principals), check)
	jmap.Register(s, Capability, "Principal", store)
	jmap.RegisterQuery(s, "Principal", storage.Querier(c.Principals, newSearch))

	jmap.Register(s, Capability, "ShareNotification", c.Notifications)
	if storage.CanWrite(c.Notifications) {
		s.Wrap("ShareNotification/set", jmap.WithOnlyDestroy)
	}
	jmap.RegisterQuery(s, "ShareNotification", storage.Querier(c.Notifications, newNotificationSearch))

	s.DescribeUser(Capability, func(u jmap.User, a jmap.Account) any {
		var me *jmap.ID
		if id := u.Principals[a.ID]; id != "" {
			me = &id
		}
		return map[string]any{"currentUserPrincipalId": me}
	})
	s.DescribeUser(OwnerCapability, func(_ jmap.User, a jmap.Account) any {
		if a.Owner.ID == "" {
			return nil
		}
		return map[string]any{"accountIdForPrincipal": a.Owner.Account, "principalId": a.Owner.ID}
	})
}

func check(_ context.Context, _ jmap.ID, before, after *Principal) error {
	var bad []string
	refuse := func(property string, wrong bool) {
		if wrong {
			bad = append(bad, property)
		}
	}
	// What was there before does not stop someone from changing the rest.
	changed := func(was, now *string) bool { return now != nil && (was == nil || *was != *now) }
	var was Principal
	if before != nil {
		was = *before
	}
	refuse("type", after.Type != was.Type && !slices.Contains(Types, after.Type) || after.Type == "")
	refuse("name", after.Name == "" || after.Name != was.Name && !line(after.Name, 255))
	refuse("description", changed(was.Description, after.Description) && len(*after.Description) > 10_000)
	refuse("email", changed(was.Email, after.Email) && !isAddress(*after.Email))
	refuse("timeZone", changed(was.TimeZone, after.TimeZone) && !jsobject.IsTimeZone(*after.TimeZone))
	if bad != nil {
		return jmap.Invalid("", bad...)
	}
	return nil
}

// line reports whether a text is one line of at most this many bytes.
func line(s string, most int) bool {
	return len(s) <= most && !strings.ContainsFunc(s, unicode.IsControl)
}

// isAddress accepts the addr-spec of RFC 5322, without comments.
func isAddress(s string) bool {
	a, err := mail.ParseAddress("<" + s + ">")
	return err == nil && line(s, 900) && a.String() == "<"+s+">"
}

// Filter has the conditions of RFC 9670, section 2.4.1. The package ignores
// capitals and accents in Email, Name and Text.
type Filter struct {
	AccountIDs []jmap.ID `json:"accountIds"`
	Email      *string   `json:"email"`
	Name       *string   `json:"name"`
	Text       *string   `json:"text"` // in the name, email or description
	Type       *string   `json:"type"`
	TimeZone   *string   `json:"timeZone"`

	// CalendarAddress is from JMAP for calendars. It is the one in the
	// Capabilities of a principal, for calendars.
	CalendarAddress *string `json:"calendarAddress"`
}

type search struct {
	filter *jmap.Filter[Filter]
	sort   []jmap.Sort
	found  []Principal
}

func newSearch(filter *jmap.Filter[Filter], sort []jmap.Sort) (storage.Search[Principal], error) {
	for _, by := range sort {
		if by.Property != "name" && by.Property != "email" && by.Property != "type" {
			return nil, jmap.ErrUnsupportedSort
		}
	}
	return &search{filter: filter, sort: sort}, nil
}

func (s *search) Add(p *Principal) {
	if s.filter.Match(func(f Filter) bool { return f.match(p) }) {
		s.found = append(s.found, *p)
	}
}

func (f Filter) match(p *Principal) bool {
	text := func(s *string) string {
		if s == nil {
			return ""
		}
		return *s
	}
	has := func(part *string, in ...string) bool {
		return part == nil || slices.ContainsFunc(in, func(s string) bool {
			return strings.Contains(storage.Fold(s), storage.Fold(*part))
		})
	}
	return has(f.Email, text(p.Email)) && has(f.Name, p.Name) && has(f.Text, p.Name, text(p.Email), text(p.Description)) &&
		(f.Type == nil || *f.Type == p.Type) &&
		(f.CalendarAddress == nil || *f.CalendarAddress != "" && strings.EqualFold(*f.CalendarAddress, calendarAddress(p))) &&
		(f.TimeZone == nil || p.TimeZone != nil && *f.TimeZone == *p.TimeZone) &&
		(f.AccountIDs == nil || slices.ContainsFunc(p.Open, func(a jmap.Account) bool { return slices.Contains(f.AccountIDs, a.ID) }))
}

func calendarAddress(p *Principal) string {
	var info struct {
		Address *string                   `json:"calendarAddress"`
		Other   map[string]jsontext.Value `json:",embed"`
	}
	raw, err := json.Marshal(p.Capabilities["urn:ietf:params:jmap:calendars"])
	if err != nil || json.Unmarshal(raw, &info) != nil || info.Address == nil {
		return ""
	}
	return *info.Address
}

func (s *search) IDs() []jmap.ID {
	key := func(p Principal, property string) string {
		switch {
		case property == "name":
			return storage.Fold(p.Name)
		case property == "type":
			return p.Type
		case p.Email != nil:
			return storage.Fold(*p.Email)
		}
		return ""
	}
	slices.SortFunc(s.found, func(a, b Principal) int {
		for _, by := range s.sort {
			c := cmp.Compare(key(a, by.Property), key(b, by.Property))
			if by.Descending {
				c = -c
			}
			if c != 0 {
				return c
			}
		}
		return cmp.Compare(a.ID, b.ID)
	})
	ids := make([]jmap.ID, len(s.found))
	for i, p := range s.found {
		ids[i] = p.ID
	}
	return ids
}

// NotificationFilter has the conditions of RFC 9670, section 3.4.1.
type NotificationFilter struct {
	After           *jmap.UTCDate `json:"after"`  // or the moment itself
	Before          *jmap.UTCDate `json:"before"` // not the moment itself
	ObjectType      *string       `json:"objectType"`
	ObjectAccountID *jmap.ID      `json:"objectAccountId"`
}

type notificationSearch struct {
	filter *jmap.Filter[NotificationFilter]
	sort   []jmap.Sort
	found  []Notification
}

func newNotificationSearch(filter *jmap.Filter[NotificationFilter], sort []jmap.Sort) (storage.Search[Notification], error) {
	for _, by := range sort {
		if by.Property != "created" {
			return nil, jmap.ErrUnsupportedSort
		}
	}
	return &notificationSearch{filter: filter, sort: sort}, nil
}

func (s *notificationSearch) Add(n *Notification) {
	if s.filter.Match(func(f NotificationFilter) bool {
		return (f.After == nil || !n.Created.Before(f.After.Time)) && (f.Before == nil || n.Created.Before(f.Before.Time)) &&
			(f.ObjectType == nil || *f.ObjectType == n.ObjectType) && (f.ObjectAccountID == nil || *f.ObjectAccountID == n.ObjectAccountID)
	}) {
		s.found = append(s.found, *n)
	}
}

func (s *notificationSearch) IDs() []jmap.ID {
	slices.SortFunc(s.found, func(a, b Notification) int {
		if len(s.sort) > 0 {
			c := a.Created.Compare(b.Created.Time)
			if s.sort[0].Descending {
				c = -c
			}
			if c != 0 {
				return c
			}
		}
		return cmp.Compare(a.ID, b.ID)
	})
	ids := make([]jmap.ID, len(s.found))
	for i, n := range s.found {
		ids[i] = n.ID
	}
	return ids
}
