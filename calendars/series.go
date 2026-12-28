package calendars

import (
	"cmp"
	"encoding/json/v2"
	"maps"
	"slices"
	"time"

	"github.com/dayvian-official/jmap"
	"github.com/dayvian-official/jmap/internal/jsobject"
)

func sorted[K cmp.Ordered, V any](m map[K]V) []K { return slices.Sorted(maps.Keys(m)) }

// Repeats reports whether the event is a series.
func (e *Event) Repeats() bool { return e.RecurrenceRule != nil || len(e.RecurrenceOverrides) > 0 }

// Times returns when the event starts and ends, or the first one of a series.
// zone is for an event without a time zone. The error is about a time zone that
// does not exist, or a wrong date.
func (e *Event) Times(zone *time.Location) (start, end time.Time, err error) {
	if e.TimeZone != "" {
		if zone = Zone(e.TimeZone); zone == nil {
			return start, end, jmap.Invalid("this server does not know the time zone", "timeZone")
		}
	}
	if start = e.Start.In(zone); start.IsZero() {
		return start, end, jmap.Invalid("the start is not a date", "start")
	}
	return start, add(start, e.Duration), nil
}

// Occurrence is one event, or one date of a series.
type Occurrence struct {
	ID         LocalTime // the "recurrenceId", or empty if the event does not repeat
	Start, End time.Time
}

// Occurrences returns the dates of an event that end after one moment and start
// before another, in the order in which they start. So an event without a
// duration exactly at the first moment is not one of them. If the event does not
// repeat, there is at most one.
//
// zone is for an event without a time zone. The error is [ErrCannotExpand] if
// there are more than max dates, or if they cannot be calculated.
func (e *Event) Occurrences(zone *time.Location, after, before time.Time, max int) ([]Occurrence, error) {
	var out []Occurrence
	err := e.each(zone, after, before, nil, func(o Occurrence) error {
		if out = append(out, o); len(out) > max {
			return ErrCannotExpand
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(out, func(a, b Occurrence) int {
		return cmp.Or(a.Start.Compare(b.Start), cmp.Compare(a.ID, b.ID))
	})
	return out, nil
}

// each calls found for the dates that Occurrences returns, in no order, until it
// returns an error. work is nil, or how much several events may take together.
func (e *Event) each(zone *time.Location, after, before time.Time, work *int, found func(Occurrence) error) error {
	start, end, err := e.Times(zone)
	if err != nil {
		return err
	}
	add1 := func(o Occurrence) error {
		if !o.Start.Before(before) || !o.End.After(after) {
			return nil
		}
		return found(o)
	}
	if !e.Repeats() {
		return add1(Occurrence{e.RecurrenceID, start, end})
	}

	if work != nil {
		*work -= len(e.RecurrenceOverrides)
	}
	for id := range e.RecurrenceOverrides {
		patch := e.RecurrenceOverrides[id]
		if patch.excluded() {
			continue
		}
		one, err := e.timesOf(id, patch)
		if err != nil {
			return err
		}
		start, end, err := one.Times(zone)
		if err != nil {
			return err
		}
		if err := add1(Occurrence{id, start, end}); err != nil {
			return err
		}
	}

	// A day more on both sides covers the change of a clock.
	days, exact, _ := e.Duration.Parts()
	from := LocalTimeOf(after.In(start.Location()).Add(-exact).AddDate(0, 0, -days-1))
	to := LocalTimeOf(before.In(start.Location()).AddDate(0, 0, 1))
	if after.Year() < 1 || len(from) != len(localLayout) {
		from = ""
	}
	if len(to) != len(localLayout) {
		to = "9999-12-31T23:59:59"
	}
	for id, err := range e.dates(from, work) {
		if err != nil {
			return err
		}
		if id > to {
			break
		}
		if _, ok := e.RecurrenceOverrides[id]; ok {
			continue // done above
		}
		one := Event{Start: id, TimeZone: e.TimeZone, Duration: e.Duration}
		start, end, err := one.Times(zone)
		if err != nil {
			return err
		}
		if err := add1(Occurrence{id, start, end}); err != nil {
			return err
		}
	}
	return nil
}

// dates returns the dates of the rule, or only the start if there is no rule.
func (e *Event) dates(from LocalTime, work *int) func(func(LocalTime, error) bool) {
	if e.RecurrenceRule == nil {
		return func(yield func(LocalTime, error) bool) { yield(e.Start, nil) }
	}
	return e.RecurrenceRule.walk(e.Start, from, work)
}

// timesOf returns an event with only what is needed to know when a date of the
// series is. Applying the whole patch takes much longer.
func (e *Event) timesOf(id LocalTime, patch Patch) (*Event, error) {
	one := &Event{Start: id, TimeZone: e.TimeZone, Duration: e.Duration}
	for path, value := range patch {
		var err error
		switch path {
		case "start":
			err = json.Unmarshal(value, &one.Start)
		case "timeZone":
			one.TimeZone = ""
			err = json.Unmarshal(value, &one.TimeZone)
		case "duration":
			one.Duration = ""
			err = json.Unmarshal(value, &one.Duration)
		}
		if err != nil {
			return nil, err
		}
	}
	return one, nil
}

// Instance returns one date of a series as an event of its own, with what is
// different on that date. It returns [jmap.ErrNotFound] if the series does not
// have the date. For the work that this takes, see [Event.TakePersonal].
func (e *Event) Instance(id LocalTime) (*Event, error) { return e.find(id, nil) }

// find is Instance, and takes from the work that is left.
func (e *Event) find(id LocalTime, work *int) (*Event, error) {
	patch, ok := e.RecurrenceOverrides[id]
	if patch.excluded() || !e.Repeats() || !id.Valid() {
		return nil, jmap.ErrNotFound
	}
	if !ok {
		if has, err := e.has(id, work); err != nil {
			return nil, err
		} else if !has {
			return nil, jmap.ErrNotFound
		}
	}
	base, err := e.plain()
	if err != nil {
		return nil, err
	}
	return e.instance(base, id)
}

// has reports whether the rule gives this date.
func (e *Event) has(id LocalTime, work *int) (bool, error) {
	for date, err := range e.dates(id, work) {
		if err != nil || date >= id {
			return date == id && err == nil, err
		}
	}
	return false, nil
}

// instance does not look whether the date exists.
func (e *Event) instance(plain []byte, id LocalTime) (*Event, error) {
	var o map[string]any
	if err := json.Unmarshal(plain, &o); err != nil {
		return nil, err
	}
	o["start"], o["recurrenceId"] = string(id), string(id)
	if e.TimeZone != "" {
		o["recurrenceIdTimeZone"] = e.TimeZone
	}
	if err := jsobject.Patch(o, e.RecurrenceOverrides[id]); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(o)
	if err != nil {
		return nil, err
	}
	out := &Event{}
	return out, json.Unmarshal(raw, out)
}
