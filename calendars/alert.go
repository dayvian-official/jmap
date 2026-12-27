package calendars

import (
	"cmp"
	"slices"
	"time"

	"github.com/dayvian-official/jmap"
)

// DueAlert is when an alert of an event goes off.
type DueAlert struct {
	ID           jmap.ID
	At           time.Time
	Action       string    // "display" or "email"
	RecurrenceID LocalTime // the date of a series, or empty
}

// DueAlerts returns the alerts of an event that go off from one moment until
// just before another, in order. Call it with the event and the calendars as one
// user has them, because everyone has their own alerts. It returns nothing for a
// draft, for calendars that the user does not subscribe to, and for alerts that
// they dismissed.
//
// zone is for an event without a time zone in a calendar without one. The error
// is [ErrCannotExpand] if the dates of a series are too much work.
func (e *Event) DueAlerts(calendars []Calendar, zone *time.Location, from, until time.Time) ([]DueAlert, error) {
	var mine []Calendar
	for _, c := range calendars {
		if e.CalendarIDs[c.ID] && c.IsSubscribed {
			mine = append(mine, c)
		}
	}
	if len(mine) == 0 || e.IsDraft {
		return nil, nil
	}
	slices.SortFunc(mine, func(a, b Calendar) int { return cmp.Compare(a.ID, b.ID) })
	for _, c := range mine {
		if c.TimeZone != nil {
			if own := Zone(*c.TimeZone); own != nil {
				zone = own
				break
			}
		}
	}

	// Look at every date for which an alert can be in this time.
	first, last := from, until
	widen := func(alerts map[jmap.ID]Alert) {
		for _, a := range alerts {
			if a.Trigger.Offset != "" {
				// As far before the alert as the offset is after the event.
				days, exact, _ := a.Trigger.Offset.Parts()
				if at := from.AddDate(0, 0, -days).Add(-exact); at.Before(first) {
					first = at
				}
				if at := until.AddDate(0, 0, -days).Add(-exact); at.After(last) {
					last = at
				}
			}
		}
	}
	widen(e.Alerts)
	for _, c := range mine {
		widen(c.DefaultAlertsWithTime)
		widen(c.DefaultAlertsWithoutTime)
	}
	changed := map[LocalTime]*Event{} // dates that differ
	plain, err := e.plain()
	if err != nil {
		return nil, err
	}
	for date, patch := range e.RecurrenceOverrides {
		if len(patch) == 0 || patch.excluded() {
			continue
		}
		one, err := e.instance(plain, date)
		if err != nil {
			return nil, err
		}
		changed[date] = one
		widen(one.Alerts)
	}
	first, last = first.AddDate(0, 0, -1), last.AddDate(0, 0, 1)

	var out []DueAlert
	add1 := func(id jmap.ID, a Alert, at time.Time, date LocalTime) {
		if at.Before(from) || !at.Before(until) || a.Acknowledged != nil && !at.After(a.Acknowledged.Time) {
			return
		}
		out = append(out, DueAlert{id, at, cmp.Or(a.Action, "display"), date})
	}
	count := 0
	base := e.alerts(mine)
	err = e.each(zone, first, last, nil, func(o Occurrence) error {
		if count++; count > maxFound {
			return ErrCannotExpand
		}
		alerts := base
		if one := changed[o.ID]; one != nil && e.Repeats() {
			alerts = one.alerts(mine)
		}
		for id, a := range alerts {
			switch {
			case a.Trigger.When != nil:
				// A moment in the series itself is only once, and is below.
				if was, ok := base[id]; !ok || was.Trigger.When == nil || !was.Trigger.When.Equal(a.Trigger.When.Time) {
					add1(id, a, a.Trigger.When.Time, o.ID)
				}
			case a.Trigger.Offset != "" && a.Trigger.RelativeTo == "end":
				add1(id, a, add(o.End, a.Trigger.Offset), o.ID)
			case a.Trigger.Offset != "":
				add1(id, a, add(o.Start, a.Trigger.Offset), o.ID)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for id, a := range base {
		if a.Trigger.When != nil && !a.Trigger.When.Before(from) && a.Trigger.When.Before(until) {
			date := e.RecurrenceID
			if e.Repeats() {
				if date, err = e.nearest(zone, a.Trigger.When.Time); err != nil {
					return nil, err
				}
			}
			add1(id, a, a.Trigger.When.Time, date)
		}
	}
	slices.SortFunc(out, func(a, b DueAlert) int {
		return cmp.Or(a.At.Compare(b.At), cmp.Compare(a.RecurrenceID, b.RecurrenceID), cmp.Compare(a.ID, b.ID))
	})
	return out, nil
}

// alerts returns the alerts that count for an event in these calendars.
func (e *Event) alerts(calendars []Calendar) map[jmap.ID]Alert {
	if !e.UseDefaultAlerts {
		return e.Alerts
	}
	out := map[jmap.ID]Alert{}
	for _, c := range calendars {
		defaults := c.DefaultAlertsWithTime
		if e.ShowWithoutTime {
			defaults = c.DefaultAlertsWithoutTime
		}
		for id, a := range defaults {
			a.Acknowledged = e.Alerts[id].Acknowledged
			out[id] = a
		}
	}
	// Someone can snooze a default alert, with an alert of the event.
	for id, a := range e.Alerts {
		for other, r := range a.RelatedTo {
			if _, ok := out[other]; ok && r.Relation["snooze"] && id != other {
				out[id] = a
			}
		}
	}
	return out
}

// nearest returns the date of a series that a moment is about.
func (e *Event) nearest(zone *time.Location, at time.Time) (LocalTime, error) {
	best, distance := e.Start, time.Duration(-1)
	for _, days := range []int{2, 40, 400} {
		count := 0
		err := e.each(zone, at.AddDate(0, 0, -days), at.AddDate(0, 0, days), nil, func(o Occurrence) error {
			if count++; count > maxFound {
				return ErrCannotExpand
			}
			if d := o.Start.Sub(at).Abs(); distance < 0 || d < distance || d == distance && o.ID < best {
				best, distance = o.ID, d
			}
			return nil
		})
		if err != nil || distance >= 0 {
			return best, err
		}
	}
	return best, nil
}

// alertMessage is the CalendarAlert of the draft, section 6.4.
type alertMessage struct {
	Type         string     `json:"@type"`
	Account      jmap.ID    `json:"accountId"`
	Event        jmap.ID    `json:"calendarEventId"`
	UID          string     `json:"uid"`
	RecurrenceID *LocalTime `json:"recurrenceId"`
	Alert        jmap.ID    `json:"alertId"`
}

// Message returns what clients of a user hear when an alert goes off, for
// [jmap.Server.Announce] and [jmap.Server.DeliverMessage]. Do not use it for an
// alert with the Action "email", for which the server sends an email.
func (d DueAlert) Message(account jmap.ID, e *Event) jmap.Message {
	m := alertMessage{"CalendarAlert", account, e.ID, e.UID, nil, d.ID}
	if d.RecurrenceID != "" {
		m.RecurrenceID = &d.RecurrenceID
	}
	return jmap.Message{Account: account, Type: "CalendarAlert", Event: "calendarAlert", Data: m}
}
