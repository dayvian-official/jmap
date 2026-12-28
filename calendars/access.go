package calendars

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"maps"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/dayvian-official/jmap"
	"github.com/dayvian-official/jmap/internal/jsobject"
	"github.com/dayvian-official/jmap/internal/work"
)

// access is what the user may do in one account.
type access struct {
	m          *server
	ctx        context.Context
	account    jmap.ID
	own        bool // they may see private events
	calendars  map[jmap.ID]*Calendar
	identities []ParticipantIdentity
	me         map[string]bool // their addresses
	work       *int            // what is left for this request
}

type accessKey struct{}

// withAccess loads the calendars and identities before the store starts a
// transaction.
func (m *server) withAccess(next jmap.Handler) jmap.Handler {
	return func(ctx context.Context, c *jmap.Call) (any, error) {
		var id *jmap.ID
		if raw := c.Args["accountId"]; raw != nil && json.Unmarshal(raw, &id) != nil {
			return next(ctx, c) // which refuses it
		}
		account, err := c.Account(id)
		if err != nil {
			return nil, err
		}
		a, err := m.access(ctx, account.ID)
		if err != nil {
			return nil, err
		}
		return next(context.WithValue(ctx, accessKey{}, a), c)
	}
}

func (m *server) access(ctx context.Context, account jmap.ID) (*access, error) {
	if a, ok := ctx.Value(accessKey{}).(*access); ok && a.account == account {
		return a, nil
	}
	a := &access{m: m, ctx: ctx, account: account, own: m.own(ctx, account), calendars: map[jmap.ID]*Calendar{}, me: map[string]bool{}, work: work.Left(ctx)}
	all, _, err := m.Calendars.Get(ctx, account, nil, nil)
	if err != nil {
		return nil, err
	}
	for i := range all {
		a.calendars[all[i].ID] = &all[i]
	}
	if a.identities, _, err = m.Identities.Get(ctx, account, nil, nil); err != nil {
		return nil, err
	}
	for _, one := range a.identities {
		a.me[normal(one.CalendarAddress)] = true
	}
	return a, nil
}

// normal makes calendar addresses that are the same also look the same.
func normal(address string) string {
	u, err := url.Parse(address)
	if err != nil {
		return address
	}
	u.Host = strings.ToLower(u.Host)
	if u.Scheme == "mailto" { // which Parse gives in small letters
		if plain, err := url.PathUnescape(u.Opaque); err == nil {
			u.Opaque = strings.ToLower(plain)
		}
	}
	return u.String()
}

func (a *access) isMe(p Participant) bool {
	return p.CalendarAddress != "" && a.me[normal(p.CalendarAddress)]
}

// local reports whether this account decides about the event.
func (a *access) local(e *Event) (bool, error) {
	if e.OrganizerCalendarAddress == "" {
		return true, nil
	}
	return a.m.IsLocal(a.ctx, a.account, e)
}

// in reports whether the user has a right in every calendar of the event.
func (a *access) in(e *Event, right func(Rights) bool) bool {
	for id := range e.CalendarIDs {
		if c := a.calendars[id]; c == nil || !right(c.MyRights) {
			return false
		}
	}
	return true
}

// mayWrite reports whether the user may change everything in the event, if the
// calendar is one that says so.
func (a *access) mayWrite(e *Event) func(Rights) bool {
	owned, mine := false, false
	for _, p := range e.Participants {
		owned = owned || p.IsOwner
		mine = mine || p.IsOwner && a.isMe(p)
	}
	return func(r Rights) bool { return r.MayWriteAll || r.MayWriteOwn && (mine || !owned) }
}

func isPublic(e *Event) bool { return e.Privacy == "" || e.Privacy == "public" }

// open are the properties of a private event that others may see.
var open = append([]string{
	"@type", "created", "privacy", "recurrenceId", "recurrenceIdTimeZone", "recurrenceOverrides", "recurrenceRule", "sequence", "showWithoutTime",
	"start", "timeZone", "uid", "updated", "version", "duration", "endTimeZone",
	"id", "baseEventId", "calendarIds", "isDraft", "isOrigin", "excluded",
}, personal...)

// show returns the event as the user may see it, or nil. It does not change e.
func (a *access) show(e *Event) (*Event, error) {
	readable := false
	for id := range e.CalendarIDs {
		c := a.calendars[id]
		readable = readable || c != nil && c.MyRights.MayReadItems
	}
	if !readable || !a.own && e.Privacy == "secret" {
		return nil, nil
	}
	out := *e
	var err error
	if out.IsOrigin, err = a.local(e); err != nil {
		return nil, err
	}
	if !a.own && !isPublic(e) {
		o, err := toMap(&out)
		if err != nil {
			return nil, err
		}
		maps.DeleteFunc(o, func(name string, _ any) bool { return !slices.Contains(open, name) })
		p, err := fromMap[Event](o)
		if err != nil {
			return nil, err
		}
		for date, patch := range p.RecurrenceOverrides {
			maps.DeleteFunc(patch, func(path string, _ jsontext.Value) bool {
				name, _, _ := strings.Cut(path, "/")
				return !slices.Contains(open, name)
			})
			p.RecurrenceOverrides[date] = patch
		}
		return p, nil
	}
	if e.HideAttendees && !a.in(e, a.mayWrite(e)) {
		return &out, a.reduce(&out)
	}
	return &out, nil
}

// reduce leaves only the owners and the user in the participants.
func (a *access) reduce(e *Event) error {
	keep := func(all map[jmap.ID]Participant) map[jmap.ID]Participant {
		var out map[jmap.ID]Participant
		for id, p := range all {
			if p.IsOwner || a.isMe(p) {
				if out == nil {
					out = map[jmap.ID]Participant{}
				}
				out[id] = p
			}
		}
		return out
	}
	all, less := e.Participants, keep(e.Participants)
	dates := maps.Clone(e.RecurrenceOverrides)
	for date, patch := range dates {
		there, err := patchPeople(all, patch)
		if err != nil {
			return err
		}
		if dates[date], err = patch.withPeople(less, keep(there)); err != nil {
			return err
		}
	}
	e.Participants, e.RecurrenceOverrides = less, dates
	return nil
}

func isPeople(path string) bool {
	return path == "participants" || strings.HasPrefix(path, "participants/")
}

// patchPeople returns the participants on a date of a series.
func patchPeople(base map[jmap.ID]Participant, patch Patch) (map[jmap.ID]Participant, error) {
	mine := Patch{}
	for path, value := range patch {
		if isPeople(path) {
			mine[path] = value
		}
	}
	if len(mine) == 0 {
		return base, nil
	}
	o, err := toMap(Event{Participants: base})
	if err != nil {
		return nil, err
	}
	if err := jsobject.Patch(o, mine); err != nil {
		return nil, err
	}
	e, err := fromMap[Event](o)
	if err != nil {
		return nil, err
	}
	return e.Participants, nil
}

// withPeople returns the patch with other changes of the participants: those
// that turn base into there.
func (p Patch) withPeople(base, there map[jmap.ID]Participant) (Patch, error) {
	out, err := Diff(&Event{Participants: base}, &Event{Participants: there})
	if err != nil {
		return nil, err
	}
	for path, value := range p {
		if !isPeople(path) {
			out[path] = value
		}
	}
	return out, nil
}

// getOptions are the arguments that CalendarEvent/get has more than others.
type getOptions struct {
	before, after *jmap.UTCDate
	reduce        bool
	zone          *time.Location
}

type getOptionsKey struct{}

func takeZone(c *jmap.Call) (*time.Location, error) {
	name := "Etc/UTC"
	if err := c.Take("timeZone", &name); err != nil {
		return nil, err
	}
	zone := Zone(name)
	if zone == nil {
		return nil, &jmap.Error{Type: "invalidArguments", Description: "this server does not know the time zone"}
	}
	return zone, nil
}

func withGetOptions(next jmap.Handler) jmap.Handler {
	return func(ctx context.Context, c *jmap.Call) (any, error) {
		var o getOptions
		var err error
		if o.zone, err = takeZone(c); err != nil {
			return nil, err
		}
		if err := errors.Join(c.Take("recurrenceOverridesBefore", &o.before), c.Take("recurrenceOverridesAfter", &o.after), c.Take("reduceParticipants", &o.reduce)); err != nil {
			one, _ := errors.AsType[*jmap.Error](err)
			return nil, one
		}
		var props []string
		if raw := c.Args["properties"]; raw != nil && json.Unmarshal(raw, &props) == nil &&
			slices.Contains(props, "recurrenceOverrides") && (slices.Contains(props, "utcStart") || slices.Contains(props, "utcEnd")) {
			return nil, &jmap.Error{Type: "invalidArguments", Description: "recurrenceOverrides cannot be read together with utcStart or utcEnd"}
		}
		return next(context.WithValue(ctx, getOptionsKey{}, o), c)
	}
}

// view shows the events of the store as the user may see them.
type view struct {
	m     *server
	store jmap.Reader[Event]
}

func (v view) Get(ctx context.Context, account jmap.ID, ids []jmap.ID, properties []string) ([]Event, jmap.State, error) {
	if ids != nil && len(ids) == 0 {
		return v.store.Get(ctx, account, ids, properties) // only the state
	}
	a, err := v.m.access(ctx, account)
	if err != nil {
		return nil, "", err
	}
	dates := map[jmap.ID][]LocalTime{} // an empty one is the event itself
	var ask []jmap.ID
	for _, id := range ids {
		base, date := splitID(id)
		if dates[base] == nil {
			ask = append(ask, base)
		}
		dates[base] = append(dates[base], date)
	}
	found, state, err := v.store.Get(ctx, account, ask, nil)
	if err != nil {
		return nil, "", err
	}
	out := make([]Event, 0, len(found))
	for i := range found {
		if err := ctx.Err(); err != nil {
			return nil, "", err // the client is gone
		}
		e, err := a.show(&found[i])
		if err != nil {
			return nil, "", err
		}
		if e == nil {
			continue
		}
		want := dates[e.ID]
		if ids == nil {
			want = []LocalTime{""}
		}
		look := slices.DeleteFunc(slices.Clone(want), func(date LocalTime) bool { return date == "" || e.RecurrenceOverrides[date] != nil })
		inRule := e.inRule(look, a.work)
		if len(look) > 0 && *a.work <= 0 {
			// Not a part, or a date that is there looks as if it is gone.
			return nil, "", &jmap.Error{Type: jmap.ErrRequestTooLarge.Type, Description: errTooMuch.Description}
		}
		plain, err := e.plain()
		if err != nil {
			return nil, "", err
		}
		for _, date := range want {
			one := *e
			if date != "" {
				patch, ok := e.RecurrenceOverrides[date]
				if !e.Repeats() || patch.excluded() || !ok && !inRule[date] {
					continue
				}
				at, err := e.instance(plain, date)
				if err != nil {
					return nil, "", err
				}
				one = *at
				one.ID, one.BaseEventID = dateID(e.ID, date), &e.ID
			}
			if err := a.fit(ctx, &one, properties); err != nil {
				return nil, "", err
			}
			out = append(out, one)
		}
	}
	return out, state, nil
}

// dateEvent returns one date of a series with the ID that clients know it by.
func (e *Event) dateEvent(date LocalTime, work *int) (*Event, error) {
	one, err := e.find(date, work)
	if err != nil {
		return nil, err
	}
	one.setBase(e.ID, date)
	return one, nil
}

func (e *Event) setBase(base jmap.ID, date LocalTime) {
	e.ID, e.BaseEventID = dateID(base, date), &base
}

// fit applies the arguments of CalendarEvent/get.
func (a *access) fit(ctx context.Context, e *Event, properties []string) error {
	o, _ := ctx.Value(getOptionsKey{}).(getOptions)
	if o.zone == nil {
		o.zone = time.UTC
	}
	if !slices.Contains(properties, "iCalendar") && e.Other["iCalendar"] != nil {
		e.Other = maps.Clone(e.Other)
		delete(e.Other, "iCalendar")
	}
	if slices.Contains(properties, "utcStart") || slices.Contains(properties, "utcEnd") {
		// An event in a time zone that does not exist has no such times.
		if start, end, err := e.Times(o.zone); err == nil {
			e.UTCStart, e.UTCEnd = &jmap.UTCDate{Time: start.UTC()}, &jmap.UTCDate{Time: end.UTC()}
		}
	}
	if o.before != nil || o.after != nil {
		zone := o.zone
		if own := Zone(e.TimeZone); own != nil {
			zone = own
		}
		dates := map[LocalTime]Patch{}
		for date, patch := range e.RecurrenceOverrides {
			at := date.In(zone)
			if (o.before == nil || at.Before(o.before.Time)) && (o.after == nil || !at.Before(o.after.Time)) {
				dates[date] = patch
			}
		}
		if e.RecurrenceOverrides = dates; len(dates) == 0 {
			e.RecurrenceOverrides = nil
		}
	}
	if o.reduce {
		return a.reduce(e)
	}
	return nil
}

func (v view) Changes(ctx context.Context, account jmap.ID, since jmap.State, max int) (jmap.Changes, error) {
	out, err := v.store.Changes(ctx, account, since, max)
	if err != nil || v.m.own(ctx, account) || len(out.Created)+len(out.Updated) == 0 {
		return out, err
	}
	// An event that the user may not see is one that does not exist.
	seen, _, err := v.Get(ctx, account, slices.Concat(out.Created, out.Updated), nil)
	if err != nil {
		return out, err
	}
	hidden := func(id jmap.ID) bool { return !slices.ContainsFunc(seen, func(e Event) bool { return e.ID == id }) }
	for _, id := range out.Updated {
		if hidden(id) {
			out.Destroyed = append(slices.Clip(out.Destroyed), id)
		}
	}
	out.Created = slices.DeleteFunc(slices.Clone(out.Created), hidden)
	out.Updated = slices.DeleteFunc(slices.Clone(out.Updated), hidden)
	return out, nil
}
