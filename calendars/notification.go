package calendars

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"maps"
	"slices"
	"strings"

	"github.com/dayvian-official/jmap"
	"github.com/dayvian-official/jmap/internal/storage"
)

// EventNotification tells a user that someone else changed an event. Only the
// server makes them. Storage must keep to these rules:
//
//   - Make one for every change by someone else, also by a message from an
//     organizer, in a calendar that the user subscribes to.
//   - Keep only the fields from ID to After. The package fills in the others, and
//     leaves out what the user may not see. So one notification can be for
//     everyone, if storage remembers who dismissed it.
//   - Remove old ones, because someone can make very many changes.
type EventNotification struct {
	ID        jmap.ID      `json:"id"`
	Created   jmap.UTCDate `json:"created" jmap:"server"`
	ChangedBy Person       `json:"changedBy" jmap:"server"`
	Comment   *string      `json:"comment" jmap:"server"`

	// Before and After are the event as it was and as it is. Before is nil for a
	// new event, and After for one that is gone.
	Before *Event `json:"-"`
	After  *Event `json:"-"`

	Type            string  `json:"type" jmap:"server"` // "created", "updated" or "destroyed"
	CalendarEventID jmap.ID `json:"calendarEventId" jmap:"server"`
	IsDraft         *bool   `json:"isDraft,omitzero" jmap:"server"`
	Event           Patch   `json:"event" jmap:"server"` // before the change, or the new event
	EventPatch      Patch   `json:"eventPatch,omitzero" jmap:"server"`
}

// Person is who changed an event.
type Person struct {
	Name            string   `json:"name"`
	Email           *string  `json:"email"`
	PrincipalID     *jmap.ID `json:"principalId"`     // of package principals
	CalendarAddress *string  `json:"calendarAddress"` // for a change by a message
}

// data returns the event without what is personal or only about this account.
func (e *Event) data(work *int) (map[string]any, error) {
	c := *e
	if _, err := c.takePersonal(work); err != nil {
		return nil, err
	}
	o, err := toMap(&c)
	for _, name := range []string{"id", "baseEventId", "calendarIds", "isOrigin", "isDraft", "useDefaultAlerts"} {
		delete(o, name)
	}
	return o, err
}

// fill makes the notification as the user may see it. It returns false if there
// is nothing that they may see.
func (a *access) fill(n *EventNotification) (bool, error) {
	show := func(e *Event) (map[string]any, error) {
		if !a.own && !isPublic(e) {
			return nil, nil
		}
		shown, err := a.show(e)
		if err != nil || shown == nil {
			return nil, err
		}
		return shown.data(a.work)
	}
	first, last := cmp.Or(n.Before, n.After), cmp.Or(n.After, n.Before)
	if first == nil {
		return false, nil
	}
	before, err := show(first)
	if err != nil || before == nil {
		return false, err
	}
	after, err := show(last)
	if err != nil || after == nil {
		return false, err
	}
	n.CalendarEventID, n.Type = last.ID, "updated"
	n.Event = Patch{}
	if err := diff("", nil, before, n.Event); err != nil {
		return false, err
	}
	switch {
	case n.Before == nil:
		n.Type = "created"
	case n.After == nil:
		n.Type = "destroyed"
		return true, nil
	default:
		n.EventPatch = Patch{}
		if err := diff("", before, after, n.EventPatch); err != nil {
			return false, err
		}
		// These change with everything, also with what the user may not see.
		real := maps.Clone(n.EventPatch)
		maps.DeleteFunc(real, func(path string, _ jsontext.Value) bool { return path == "updated" || path == "sequence" })
		if len(real) == 0 {
			return false, nil
		}
	}
	draft := n.After.IsDraft
	n.IsDraft = &draft
	return true, nil
}

// notifications returns the store as clients may use it.
func (m *server) notifications() jmap.Reader[EventNotification] {
	if m.Notifications == nil {
		return none{}
	}
	n := notes{m, m.Notifications}
	if w, ok := m.Notifications.(jmap.Writer[EventNotification]); ok {
		return struct {
			notes
			jmap.Writer[EventNotification]
		}{n, w}
	}
	if s, ok := m.Notifications.(jmap.Separate[EventNotification]); ok {
		return struct {
			notes
			jmap.Separate[EventNotification]
		}{n, s}
	}
	return n
}

type none struct{}

func (none) Get(context.Context, jmap.ID, []jmap.ID, []string) ([]EventNotification, jmap.State, error) {
	return nil, "0", nil
}

func (none) Changes(_ context.Context, _ jmap.ID, since jmap.State, _ int) (jmap.Changes, error) {
	if since != "0" {
		return jmap.Changes{}, jmap.ErrCannotCalculateChanges
	}
	return jmap.Changes{New: "0"}, nil
}

type notes struct {
	m     *server
	store jmap.Reader[EventNotification]
}

func (n notes) Get(ctx context.Context, account jmap.ID, ids []jmap.ID, properties []string) ([]EventNotification, jmap.State, error) {
	found, state, err := n.store.Get(ctx, account, ids, properties)
	if err != nil || len(found) == 0 {
		return nil, state, err
	}
	a, err := n.m.access(ctx, account)
	if err != nil {
		return nil, "", err
	}
	var out []EventNotification
	for _, one := range found {
		if err := ctx.Err(); err != nil {
			return nil, "", err // the client is gone
		}
		if ok, err := a.fill(&one); err != nil {
			return nil, "", err
		} else if ok {
			out = append(out, one)
		}
	}
	return out, state, nil
}

func (n notes) Changes(ctx context.Context, account jmap.ID, since jmap.State, max int) (jmap.Changes, error) {
	out, err := n.store.Changes(ctx, account, since, max)
	if err != nil || len(out.Created)+len(out.Updated) == 0 {
		return out, err
	}
	seen, _, err := n.Get(ctx, account, slices.Concat(out.Created, out.Updated), nil)
	if err != nil {
		return out, err
	}
	hidden := func(id jmap.ID) bool {
		return !slices.ContainsFunc(seen, func(one EventNotification) bool { return one.ID == id })
	}
	out.Created = slices.DeleteFunc(slices.Clone(out.Created), hidden)
	out.Updated = slices.DeleteFunc(slices.Clone(out.Updated), hidden)
	return out, nil
}

// NotificationFilter has the conditions of the draft, section 7.4.1.
type NotificationFilter struct {
	After            *jmap.UTCDate `json:"after"`  // or the moment itself
	Before           *jmap.UTCDate `json:"before"` // not the moment itself
	Type             *string       `json:"type"`
	CalendarEventIDs []jmap.ID     `json:"calendarEventIds"`
}

type notificationSearch struct {
	filter *jmap.Filter[NotificationFilter]
	sort   []jmap.Sort
	found  []EventNotification
}

func newNotificationSearch(filter *jmap.Filter[NotificationFilter], sort []jmap.Sort) (storage.Search[EventNotification], error) {
	for _, by := range sort {
		if by.Property != "created" {
			return nil, jmap.ErrUnsupportedSort
		}
	}
	return &notificationSearch{filter: filter, sort: sort}, nil
}

func (s *notificationSearch) Add(n *EventNotification) {
	if s.filter.Match(func(f NotificationFilter) bool {
		return (f.After == nil || !n.Created.Before(f.After.Time)) && (f.Before == nil || n.Created.Before(f.Before.Time)) &&
			(f.Type == nil || *f.Type == n.Type) && (f.CalendarEventIDs == nil || slices.Contains(f.CalendarEventIDs, n.CalendarEventID))
	}) {
		s.found = append(s.found, *n)
	}
}

func (s *notificationSearch) IDs() []jmap.ID {
	slices.SortFunc(s.found, func(a, b EventNotification) int {
		if len(s.sort) > 0 {
			c := a.Created.Compare(b.Created.Time)
			if s.sort[0].Descending {
				c = -c
			}
			if c != 0 {
				return c
			}
		}
		return strings.Compare(string(a.ID), string(b.ID))
	})
	ids := make([]jmap.ID, len(s.found))
	for i, n := range s.found {
		ids[i] = n.ID
	}
	return ids
}
