package calendars

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/dayvian-official/jmap"
	"github.com/dayvian-official/jmap/internal/work"
)

// PrincipalInfo is what a principal has in its Capabilities for [Capability], in
// package principals.
type PrincipalInfo struct {
	AccountID          *jmap.ID `json:"accountId"` // with their calendars, if the user can open it
	MayGetAvailability bool     `json:"mayGetAvailability"`
	MayShareWith       bool     `json:"mayShareWith"`
	CalendarAddress    *string  `json:"calendarAddress"` // to invite them
}

// Schedule is what is known about the time of a principal.
type Schedule struct {
	Account   jmap.ID  // with their calendars
	Own       bool     // the user is this principal
	Addresses []string // of the principal, such as "mailto:ann@example.com"
	TimeZone  string   // of the principal, or empty for UTC

	// Calendars are as the principal has them, so with their IsSubscribed and
	// IncludeInAvailability. Only MyRights is about the user who asks. It also
	// has calendars for which the user only has MayReadFreeBusy.
	Calendars []Calendar

	// Events has at least the events between the two moments, as [Finder] says.
	// They are whole, with what is personal for the principal.
	Events []Event
}

type busyPeriod struct {
	Start     jmap.UTCDate `json:"utcStart"`
	End       jmap.UTCDate `json:"utcEnd"`
	Status    string       `json:"busyStatus"`
	Event     any          `json:"event"` // null without details
	AccountID *jmap.ID     `json:"accountId"`
}

func (m *server) availability(ctx context.Context, c *jmap.Call) (any, error) {
	var in struct {
		AccountID   *jmap.ID      `json:"accountId"`
		ID          jmap.ID       `json:"id"`
		Start       *jmap.UTCDate `json:"utcStart"`
		End         *jmap.UTCDate `json:"utcEnd"`
		ShowDetails bool          `json:"showDetails"`
		Properties  []string      `json:"eventProperties"`
	}
	if err := c.Decode(&in); err != nil {
		return nil, err
	}
	account, err := c.Account(in.AccountID)
	if err != nil {
		return nil, err
	}
	if in.Start == nil || in.End == nil || !in.Start.Before(in.End.Time) {
		return nil, badArguments("utcStart and utcEnd are required, in that order")
	}
	if in.End.After(in.Start.AddDate(0, 0, m.Limits.AvailabilityDays)) {
		return nil, jmap.ErrTooLarge
	}
	if !in.ID.Valid() {
		return nil, jmap.ErrNotFound
	}
	s, err := m.Availability(ctx, account.ID, in.ID, in.Start.Time, in.End.Time)
	if err != nil {
		return nil, err
	}
	list, err := m.busy(ctx, s, in.Start.Time, in.End.Time, in.ShowDetails, in.Properties)
	if err != nil {
		return nil, err
	}
	return struct {
		List []busyPeriod `json:"list"`
	}{list}, nil
}

func (m *server) busy(ctx context.Context, s *Schedule, after, before time.Time, details bool, properties []string) ([]busyPeriod, error) {
	a := &access{m: m, ctx: ctx, account: s.Account, own: s.Own, calendars: map[jmap.ID]*Calendar{}, me: map[string]bool{}, work: work.Left(ctx)}
	for i := range s.Calendars {
		a.calendars[s.Calendars[i].ID] = &s.Calendars[i]
	}
	// Someone without access to the account has no identities in it.
	if slices.ContainsFunc(jmap.UserFrom(ctx).Accounts, func(one jmap.Account) bool { return one.ID == s.Account }) {
		all, _, err := m.Identities.Get(ctx, s.Account, nil, nil)
		if err != nil {
			return nil, err
		}
		for _, one := range all {
			a.me[normal(one.CalendarAddress)] = true
		}
	}
	them := map[string]bool{}
	for _, address := range s.Addresses {
		them[normal(address)] = true
	}

	var closed, open []busyPeriod // without and with the event
	count := 0
	for i := range s.Events {
		e := &s.Events[i]
		if err := ctx.Err(); err != nil {
			return nil, err // the client is gone
		}
		if e.Repeats() && *a.work <= 0 {
			return nil, jmap.ErrTooLarge
		}
		if e.Privacy == "secret" && !s.Own {
			continue
		}
		var shown *Event // nil if the user only hears that it is there
		if details && isPublic(e) {
			var err error
			if shown, err = a.show(e); err != nil {
				return nil, err
			}
			if shown != nil {
				if !s.Own {
					if _, err := shown.takePersonal(a.work); err != nil {
						return nil, jmap.ErrTooLarge
					}
				}
				shown.CalendarIDs = maps.Clone(shown.CalendarIDs)
				maps.DeleteFunc(shown.CalendarIDs, func(id jmap.ID, _ bool) bool { return a.calendars[id] == nil || !a.calendars[id].MyRights.MayReadItems })
			}
		}
		plain, err := e.plain()
		if err != nil {
			return nil, err
		}
		var shownPlain []byte
		if shown != nil {
			if shownPlain, err = shown.plain(); err != nil {
				return nil, err
			}
		}
		err = e.each(a.zone(e, s.TimeZone), after, before, a.work, func(o Occurrence) error {
			if count++; count > maxFound {
				return ErrCannotExpand
			}
			one := e
			if e.Repeats() && len(e.RecurrenceOverrides[o.ID]) > 0 {
				if one, err = e.instance(plain, o.ID); err != nil {
					return err
				}
			}
			status := a.status(one, e.CalendarIDs, them)
			if status == "" {
				return nil
			}
			p := busyPeriod{Start: jmap.UTCDate{Time: o.Start.UTC()}, End: jmap.UTCDate{Time: o.End.UTC()}, Status: status}
			if shown == nil {
				closed = append(closed, p)
				return nil
			}
			at := *shown
			if e.Repeats() {
				made, err := shown.instance(shownPlain, o.ID) // the series has the date, or it was not found
				if err != nil {
					return err
				}
				made.setBase(shown.ID, o.ID)
				at = *made
			}
			at.UTCStart, at.UTCEnd = &p.Start, &p.End
			made, err := toMap(&at)
			if err != nil {
				return err
			}
			maps.DeleteFunc(made, func(name string, _ any) bool {
				if properties == nil {
					return name == "utcStart" || name == "utcEnd" || name == "iCalendar"
				}
				return !slices.Contains(properties, name)
			})
			p.Event, p.AccountID = made, &s.Account
			open = append(open, p)
			return nil
		})
		if errors.Is(err, ErrCannotExpand) {
			return nil, jmap.ErrTooLarge
		}
		if _, ok := errors.AsType[*jmap.Error](err); err != nil && !ok {
			return nil, err
		}
	}
	out := append(merge(closed), open...)
	slices.SortStableFunc(out, func(a, b busyPeriod) int { return a.Start.Compare(b.Start.Time) })
	if out == nil {
		out = []busyPeriod{}
	}
	return out, nil
}

// zone returns where an event without a time zone happens.
func (a *access) zone(e *Event, standard string) *time.Location {
	for _, id := range sorted(e.CalendarIDs) {
		if c := a.calendars[id]; c != nil && c.TimeZone != nil {
			if zone := Zone(*c.TimeZone); zone != nil {
				return zone
			}
		}
	}
	return cmp.Or(Zone(standard), time.UTC)
}

// status returns how busy someone with these addresses is with an event, or an
// empty text if it does not count.
func (a *access) status(e *Event, calendars jmap.Set[jmap.ID], them map[string]bool) string {
	if e.FreeBusyStatus != "" && e.FreeBusyStatus != "busy" || e.Status == "cancelled" {
		return ""
	}
	in, owner, answer := false, false, ""
	for _, id := range sorted(e.Participants) {
		if p := e.Participants[id]; p.CalendarAddress != "" && them[normal(p.CalendarAddress)] {
			in, owner = true, owner || p.IsOwner
			answer = cmp.Or(answer, p.ParticipationStatus)
		}
	}
	if answer == "declined" || answer == "delegated" {
		return ""
	}
	counts := false
	for id := range calendars {
		c := a.calendars[id]
		if c == nil || !c.IsSubscribed || !c.MyRights.MayReadFreeBusy {
			continue
		}
		counts = counts || c.IncludeInAvailability == "all" || c.IncludeInAvailability == "attending" && in && (answer == "accepted" || answer == "tentative")
	}
	switch {
	case !counts:
		return ""
	case e.Status == "tentative" || answer == "tentative":
		return "tentative"
	case (e.Status == "" || e.Status == "confirmed") && (!in || answer == "accepted" || owner && (answer == "" || answer == "needs-action")):
		return "confirmed"
	}
	return "unavailable"
}

// levels are the kinds of busy, the strongest first.
var levels = []string{"confirmed", "unavailable", "tentative"}

// merge makes periods that do not overlap, and that differ if they touch.
func merge(in []busyPeriod) (out []busyPeriod) {
	type edge struct {
		at    time.Time
		level int
		step  int
	}
	var edges []edge
	for _, p := range in {
		if p.Start.Before(p.End.Time) {
			level := slices.Index(levels, p.Status)
			edges = append(edges, edge{p.Start.Time, level, 1}, edge{p.End.Time, level, -1})
		}
	}
	slices.SortFunc(edges, func(a, b edge) int { return a.at.Compare(b.at) })
	busy := make([]int, len(levels))
	for i, e := range edges {
		busy[e.level] += e.step
		if i+1 == len(edges) || edges[i+1].at.Equal(e.at) {
			continue
		}
		level := slices.IndexFunc(busy, func(n int) bool { return n > 0 })
		if level < 0 {
			continue
		}
		end := jmap.UTCDate{Time: edges[i+1].at}
		if n := len(out); n > 0 && out[n-1].Status == levels[level] && out[n-1].End.Equal(e.at) {
			out[n-1].End = end
			continue
		}
		out = append(out, busyPeriod{Start: jmap.UTCDate{Time: e.at}, End: end, Status: levels[level]})
	}
	return out
}

// ErrNotParsable means that a file does not have events.
var ErrNotParsable = errors.New("calendars: the file has no events")

func (m *server) parse(ctx context.Context, c *jmap.Call) (any, error) {
	var in struct {
		AccountID  *jmap.ID  `json:"accountId"`
		IDs        []jmap.ID `json:"blobIds"`
		Properties []string  `json:"properties"`
	}
	if err := c.Decode(&in); err != nil {
		return nil, err
	}
	account, err := c.Account(in.AccountID)
	if err != nil {
		return nil, err
	}
	if in.IDs == nil {
		return nil, badArguments("blobIds is required")
	}
	if len(in.IDs) > c.Limits().ObjectsInGet {
		return nil, jmap.ErrRequestTooLarge
	}
	parsed := map[jmap.ID]any{}
	var missing, bad []jmap.ID
	size := 0
	for i, id := range in.IDs {
		in.IDs[i] = c.Resolve(id)
	}
	for _, id := range slices.Compact(slices.Sorted(slices.Values(in.IDs))) {
		events, err := m.parseFile(ctx, account.ID, id)
		if errors.Is(err, jmap.ErrNotFound) {
			missing = append(missing, id)
			continue
		} else if errors.Is(err, ErrNotParsable) {
			bad = append(bad, id)
			continue
		} else if err != nil {
			return nil, err
		}
		list := []map[string]any{}
		for i := range events {
			o, err := toMap(&events[i])
			if err != nil {
				return nil, err
			}
			// These are about an event that is stored.
			for _, name := range []string{"id", "baseEventId", "calendarIds", "isDraft", "isOrigin", "useDefaultAlerts"} {
				if delete(o, name); slices.Contains(in.Properties, name) {
					o[name] = nil
				}
			}
			if in.Properties != nil {
				maps.DeleteFunc(o, func(name string, _ any) bool { return !slices.Contains(in.Properties, name) })
			}
			list = append(list, o)
		}
		parsed[id] = list
		b, err := json.Marshal(list)
		if err != nil {
			return nil, err
		}
		if size += len(b); size > c.Left() {
			return nil, jmap.ErrRequestTooLarge
		}
	}
	// A list without anything is null here, unlike in other methods.
	out := map[string]any{"accountId": account.ID, "parsed": nil, "notFound": nil, "notParsable": nil}
	if len(parsed) > 0 {
		out["parsed"] = parsed
	}
	if len(missing) > 0 {
		out["notFound"] = missing
	}
	if len(bad) > 0 {
		out["notParsable"] = bad
	}
	return out, nil
}

func (m *server) parseFile(ctx context.Context, account, id jmap.ID) ([]Event, error) {
	if m.jmap.Blobs == nil || !id.Valid() {
		return nil, jmap.ErrNotFound
	}
	f, err := m.jmap.Blobs.Download(ctx, account, id)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return m.Parse(ctx, f)
}
