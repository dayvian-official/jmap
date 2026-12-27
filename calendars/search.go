package calendars

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/dayvian-official/jmap"
	"github.com/dayvian-official/jmap/internal/storage"
)

// Finder is an optional addition to Events, so that a search in some days does
// not load everything. Every search uses it then.
type Finder interface {
	// Find returns at least the events of the account that start before one
	// moment and end after another. An event that repeats counts from the start
	// of its first date to the end of its last one, also those in
	// RecurrenceOverrides. An event without a time zone counts as if it is in
	// UTC. A moment is zero if there is no limit on that side.
	Find(ctx context.Context, account jmap.ID, after, before time.Time) ([]Event, jmap.State, error)
}

// Filter has the conditions of the draft, section 5.11.1. A text is split with
// [jmap.Words], and an event has to contain every word, on any of its dates. The
// package ignores capitals and accents, and also finds parts of words.
type Filter struct {
	InCalendar  *jmap.ID   `json:"inCalendar"`
	After       *LocalTime `json:"after"`  // the end is after this
	Before      *LocalTime `json:"before"` // the start is before this
	Text        string     `json:"text"`   // anywhere in the event
	Title       string     `json:"title"`
	Description string     `json:"description"`
	Location    string     `json:"location"`
	Owner       string     `json:"owner"`       // name or address
	Participant string     `json:"participant"` // name or address
	UID         *string    `json:"uid"`
}

const (
	maxWords = 100    // in one search
	maxFound = 10_000 // single dates in one search

	// maxSearch is like maxWork, for all events in one search.
	maxSearch = 5 * maxWork
)

type queryOptions struct {
	expand bool // single dates instead of series
	zone   *time.Location
	work   *int // what is left of maxSearch
}

type queryOptionsKey struct{}

func withQueryOptions(next jmap.Handler) jmap.Handler {
	return func(ctx context.Context, c *jmap.Call) (any, error) {
		var o queryOptions
		var err error
		if o.zone, err = takeZone(c); err != nil {
			return nil, err
		}
		if err := c.Take("expandRecurrences", &o.expand); err != nil {
			return nil, err
		}
		return next(context.WithValue(ctx, queryOptionsKey{}, o), c)
	}
}

func badArguments(text string) error { return &jmap.Error{Type: "invalidArguments", Description: text} }

// condition is a [Filter] that is ready to use.
type condition struct {
	Filter
	after, before time.Time
	words         map[string][]string // by part of an event
}

func (o queryOptions) prepare(f *jmap.Filter[Filter], left *int) (*jmap.Filter[condition], error) {
	if f == nil {
		return nil, nil
	}
	c := condition{Filter: f.Condition, words: map[string][]string{}}
	for _, one := range []struct {
		local *LocalTime
		at    *time.Time
	}{{c.After, &c.after}, {c.Before, &c.before}} {
		if one.local != nil {
			if *one.at = one.local.In(o.zone); one.at.IsZero() {
				return nil, badArguments("a date in the filter is wrong")
			}
		}
	}
	for part, text := range map[string]string{"": c.Text, "title": c.Title, "description": c.Description, "location": c.Location, "owner": c.Owner, "participant": c.Participant} {
		for _, word := range jmap.Words(text) {
			if *left--; *left < 0 {
				return nil, jmap.ErrUnsupportedFilter
			}
			c.words[part] = append(c.words[part], storage.Fold(word))
		}
	}
	out := &jmap.Filter[condition]{Operator: f.Operator, Condition: c}
	for i := range f.Conditions {
		one, err := o.prepare(&f.Conditions[i], left)
		if err != nil {
			return nil, err
		}
		out.Conditions = append(out.Conditions, *one)
	}
	return out, nil
}

// span returns between which moments every match is, or zero.
func span(f *jmap.Filter[condition]) (after, before time.Time) {
	if f == nil {
		return after, before
	}
	if f.Operator == "" {
		return f.Condition.after, f.Condition.before
	}
	if f.Operator == "AND" {
		for i := range f.Conditions {
			a, b := span(&f.Conditions[i])
			if after.IsZero() || a.After(after) {
				after = a
			}
			if before.IsZero() || !b.IsZero() && b.Before(before) {
				before = b
			}
		}
	}
	return after, before
}

// match is something that a search found.
type match struct {
	id    jmap.ID
	start time.Time
	event *Event
}

// querier searches the events as the user sees them.
type querier struct{ view }

func (q querier) list(ctx context.Context, account jmap.ID, filter *jmap.Filter[Filter], sort []jmap.Sort) ([]jmap.ID, jmap.State, error) {
	o, _ := ctx.Value(queryOptionsKey{}).(queryOptions)
	o.work = new(maxSearch)
	for _, by := range sort {
		if !slices.Contains([]string{"id", "uid", "start", "created", "updated"}, by.Property) {
			return nil, "", jmap.ErrUnsupportedSort
		}
	}
	words := maxWords
	f, err := o.prepare(filter, &words)
	if err != nil {
		return nil, "", err
	}
	if o.expand {
		if f == nil || f.Operator != "" || f.Condition.After == nil || f.Condition.Before == nil {
			return nil, "", badArguments("expandRecurrences needs a single condition with after and before")
		}
		if f.Condition.before.After(f.Condition.after.AddDate(0, 0, q.m.Limits.ExpandDays)) {
			return nil, "", &jmap.Error{Type: "expandDurationTooLarge"}
		}
	}
	events, state, err := q.load(ctx, account, f)
	if err != nil {
		return nil, "", err
	}
	var found []match
	for i := range events {
		e := &events[i]
		if *o.work <= 0 {
			return nil, "", &jmap.Error{Type: ErrCannotExpand.Type, Description: "the dates of all events together are too much work"}
		}
		if o.expand {
			if found, err = o.dates(e, f.Condition, found); err != nil {
				return nil, "", err
			}
			continue
		}
		texts := newTexts(e)
		var failed error
		if f.Match(func(c condition) bool {
			ok, err := o.match(e, c, texts)
			failed = cmp.Or(failed, err)
			return ok
		}) {
			start, _, _ := e.Times(o.zone)
			found = append(found, match{e.ID, start, e})
		}
		if failed != nil {
			return nil, "", failed
		}
	}
	slices.SortFunc(found, func(a, b match) int {
		for _, by := range sort {
			c := a.compare(b, by.Property)
			if by.Descending {
				c = -c
			}
			if c != 0 {
				return c
			}
		}
		return cmp.Compare(a.id, b.id)
	})
	ids := make([]jmap.ID, len(found))
	for i, m := range found {
		ids[i] = m.id
	}
	return ids, state, nil
}

func (a match) compare(b match, property string) int {
	date := func(x, y *jmap.UTCDate) int {
		if x == nil || y == nil {
			return cmp.Compare(btoi(x != nil), btoi(y != nil))
		}
		return x.Compare(y.Time)
	}
	switch property {
	case "uid":
		return cmp.Compare(a.event.UID, b.event.UID)
	case "start":
		return a.start.Compare(b.start)
	case "created":
		return date(a.event.Created, b.event.Created)
	case "updated":
		return date(a.event.Updated, b.event.Updated)
	}
	return cmp.Compare(a.id, b.id)
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// load returns the events that can match, as the user sees them.
func (q querier) load(ctx context.Context, account jmap.ID, f *jmap.Filter[condition]) ([]Event, jmap.State, error) {
	finder, ok := q.store.(Finder)
	after, before := span(f)
	if !ok {
		return q.Get(ctx, account, nil, nil)
	}
	// A day more on both sides, for events without a time zone.
	if !after.IsZero() {
		after = after.AddDate(0, 0, -1)
	}
	if !before.IsZero() {
		before = before.AddDate(0, 0, 1)
	}
	a, err := q.m.access(ctx, account)
	if err != nil {
		return nil, "", err
	}
	found, state, err := finder.Find(ctx, account, after, before)
	if err != nil {
		return nil, "", err
	}
	var out []Event
	for i := range found {
		if e, err := a.show(&found[i]); err != nil {
			return nil, "", err
		} else if e != nil {
			out = append(out, *e)
		}
	}
	return out, state, nil
}

// dates adds the dates of an event that match.
func (o queryOptions) dates(e *Event, c condition, found []match) ([]match, error) {
	if !c.plain(e) {
		return found, nil
	}
	texts := newTexts(e)
	base, err := texts.of("")
	if err != nil {
		return nil, err
	}
	err = e.each(o.zone, c.after, c.before, o.work, func(at Occurrence) error {
		text, id := base, e.ID
		if e.Repeats() {
			id = dateID(e.ID, at.ID)
			if len(e.RecurrenceOverrides[at.ID]) > 0 {
				if text, err = texts.of(at.ID); err != nil {
					return err
				}
			}
		}
		if !c.has(text) {
			return nil
		}
		if found = append(found, match{id, at.Start, e}); len(found) > maxFound {
			return &jmap.Error{Type: ErrCannotExpand.Type, Description: "there are too many dates"}
		}
		return nil
	})
	if errors.Is(err, ErrCannotExpand) {
		return nil, &jmap.Error{Type: ErrCannotExpand.Type, Description: "the dates of " + string(e.ID) + " are too many or too much work"}
	}
	if _, ok := errors.AsType[*jmap.Error](err); ok {
		return found, nil // it has a time zone that does not exist
	}
	return found, err
}

// plain checks what is the same for all dates.
func (c condition) plain(e *Event) bool {
	return (c.InCalendar == nil || e.CalendarIDs[*c.InCalendar]) && (c.UID == nil || *c.UID == e.UID)
}

func (c condition) has(texts map[string]string) bool {
	for part, words := range c.words {
		for _, word := range words {
			if !strings.Contains(texts[part], word) {
				return false
			}
		}
	}
	return true
}

// errFound stops looking at dates.
var errFound = errors.New("found")

// match checks a whole series. Each condition can match on another date, as the
// draft says.
func (o queryOptions) match(e *Event, c condition, texts *texts) (bool, error) {
	if !c.plain(e) {
		return false, nil
	}
	for _, one := range []struct {
		on            bool
		after, before time.Time
	}{
		{c.After != nil, c.after, time.Date(10_000, 1, 1, 0, 0, 0, 0, time.UTC)},
		{c.Before != nil, time.Time{}, c.before},
	} {
		if !one.on {
			continue
		}
		err := e.each(o.zone, one.after, one.before, o.work, func(Occurrence) error { return errFound })
		// A series that nobody can calculate must not be lost, and must not stop
		// the search either.
		if errors.Is(err, errFound) || errors.Is(err, ErrCannotExpand) {
			continue
		}
		if _, ok := errors.AsType[*jmap.Error](err); err == nil || ok {
			return false, nil
		}
		return false, err
	}
	if len(c.words) == 0 {
		return true, nil
	}
	all, err := texts.all()
	return c.has(all), err
}

// texts are what people look for in an event, by part. The part without a name
// has everything.
type texts struct {
	e      *Event
	base   []byte
	series map[string]string
}

func newTexts(e *Event) *texts { return &texts{e: e} }

// of returns the texts on one date, or without a date those of the series.
func (t *texts) of(date LocalTime) (map[string]string, error) {
	if date == "" {
		return textsOf(t.e), nil
	}
	if t.base == nil {
		var err error
		if t.base, err = t.e.plain(); err != nil {
			return nil, err
		}
	}
	one, err := t.e.instance(t.base, date)
	if err != nil {
		return nil, err
	}
	return textsOf(one), nil
}

// all returns the texts of all dates together.
func (t *texts) all() (map[string]string, error) {
	if t.series != nil {
		return t.series, nil
	}
	all := textsOf(t.e)
	for date, patch := range t.e.RecurrenceOverrides {
		other := false
		for path := range patch {
			name, _, _ := strings.Cut(path, "/")
			other = other || slices.Contains([]string{"title", "description", "locations", "virtualLocations", "participants", "keywords", "links"}, name)
		}
		if !other || patch.excluded() {
			continue
		}
		one, err := t.of(date)
		if err != nil {
			return nil, err
		}
		for part, text := range one {
			if !strings.Contains(all[part], text) {
				all[part] += "\n" + text
			}
		}
	}
	t.series = all
	return all, nil
}

func textsOf(e *Event) map[string]string {
	parts := map[string][]string{"title": {e.Title}, "description": {e.Description}}
	add := func(part string, texts ...string) { parts[part] = append(parts[part], texts...) }
	for _, id := range sorted(e.Locations) {
		add("location", e.Locations[id].Name)
	}
	for _, id := range sorted(e.VirtualLocations) {
		add("more", e.VirtualLocations[id].Name, e.VirtualLocations[id].URI)
	}
	for _, id := range sorted(e.Participants) {
		p := e.Participants[id]
		address, _ := strings.CutPrefix(p.CalendarAddress, "mailto:")
		add("participant", p.Name, p.Email, address)
		if p.IsOwner {
			add("owner", p.Name, p.Email, address)
		}
		add("more", p.Description)
	}
	for _, id := range sorted(e.Links) {
		add("more", e.Links[id].Title, e.Links[id].Href)
	}
	add("more", sorted(e.Keywords)...)
	out := map[string]string{}
	var all []string
	for _, part := range sorted(parts) {
		out[part] = storage.Fold(strings.Join(parts[part], "\n"))
		all = append(all, out[part])
	}
	out[""] = strings.Join(all, "\n")
	return out
}

func (q querier) Query(ctx context.Context, account jmap.ID, in jmap.Query[Filter]) (jmap.Result, error) {
	ids, state, err := q.list(ctx, account, in.Filter, in.Sort)
	if err != nil {
		return jmap.Result{}, err
	}
	r, err := in.Page(ids, state)
	o, _ := ctx.Value(queryOptionsKey{}).(queryOptions)
	r.Changes = !o.expand
	return r, err
}

func (q querier) QueryChanges(ctx context.Context, account jmap.ID, in jmap.Since[Filter]) (jmap.Delta, error) {
	if o, _ := ctx.Value(queryOptionsKey{}).(queryOptions); o.expand {
		return jmap.Delta{}, jmap.ErrCannotCalculateChanges // the store knows nothing about single dates
	}
	ids, state, err := q.list(ctx, account, in.Filter, in.Sort)
	if err != nil {
		return jmap.Delta{}, err
	}
	ch, err := q.Changes(ctx, account, in.State, max(in.Max, 1))
	if err != nil {
		return jmap.Delta{}, err
	}
	if ch.New != state && !ch.More {
		return jmap.Delta{}, jmap.ErrCannotCalculateChanges // something changed in between
	}
	return in.Delta(ids, ch)
}
