package calendars

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dayvian-official/jmap"
)

func moment(t *testing.T, s string) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

func TestDueAlerts(t *testing.T) {
	offset := func(s Duration, end bool) Alert {
		a := Alert{Trigger: Trigger{Offset: s}}
		if end {
			a.Trigger.RelativeTo = "end"
		}
		return a
	}
	amsterdam := "Europe/Amsterdam"
	calendars := []Calendar{
		{ID: "work", IsSubscribed: true, DefaultAlertsWithTime: map[jmap.ID]Alert{"d": offset("-PT10M", false)}, DefaultAlertsWithoutTime: map[jmap.ID]Alert{"w": offset("-P1D", false)}},
		{ID: "local", IsSubscribed: true, TimeZone: &amsterdam},
		{ID: "muted"},
	}
	work := `"id": "e", "calendarIds": {"work": true}, "start": "2026-01-05T09:00:00", "duration": "PT1H", "timeZone": "Etc/UTC", `
	weekly := work + `"recurrenceRule": {"frequency": "weekly"}, `
	for name, x := range map[string]struct{ event, from, until, want string }{
		"offset":           {work + `"alerts": {"a": {"trigger": {"offset": "-PT15M"}}, "b": {"trigger": {"offset": "PT5M", "relativeTo": "end"}, "action": "email"}}`, "2026-01-05T00:00:00Z", "2026-01-06T00:00:00Z", "a 08:45 display ; b 10:05 email "},
		"from counts":      {work + `"alerts": {"a": {"trigger": {"offset": "-PT15M"}}}`, "2026-01-05T08:45:00Z", "2026-01-05T08:46:00Z", "a 08:45 display "},
		"until does not":   {work + `"alerts": {"a": {"trigger": {"offset": "-PT15M"}}}`, "2026-01-05T08:44:00Z", "2026-01-05T08:45:00Z", ""},
		"long before":      {work + `"alerts": {"a": {"trigger": {"offset": "-P30D"}}}`, "2025-12-06T00:00:00Z", "2025-12-07T00:00:00Z", "a 09:00 display "},
		"defaults":         {work + `"useDefaultAlerts": true, "alerts": {"a": {"trigger": {"offset": "-PT15M"}}}`, "2026-01-05T00:00:00Z", "2026-01-06T00:00:00Z", "d 08:50 display "},
		"default all day":  {work + `"useDefaultAlerts": true, "showWithoutTime": true`, "2026-01-04T00:00:00Z", "2026-01-05T00:00:00Z", "w 09:00 display "},
		"default is seen":  {work + `"useDefaultAlerts": true, "alerts": {"d": {"trigger": {"offset": "-PT15M"}, "acknowledged": "2026-01-05T08:50:00Z"}}`, "2026-01-05T00:00:00Z", "2026-01-06T00:00:00Z", ""},
		"default snoozed":  {work + `"useDefaultAlerts": true, "alerts": {"d": {"trigger": {"offset": "-PT15M"}, "acknowledged": "2026-01-05T08:51:00Z"}, "s": {"trigger": {"when": "2026-01-05T08:55:00Z"}, "relatedTo": {"d": {"relation": {"snooze": true}}}}}`, "2026-01-05T00:00:00Z", "2026-01-06T00:00:00Z", "s 08:55 display "},
		"series":           {weekly + `"alerts": {"a": {"trigger": {"offset": "-PT15M"}, "acknowledged": "2026-01-12T08:45:00Z"}}`, "2026-01-05T00:00:00Z", "2026-01-20T00:00:00Z", "a 08:45 display 2026-01-19T09:00:00"},
		"moment in series": {weekly + `"alerts": {"a": {"trigger": {"when": "2026-01-12T08:55:00Z"}}}`, "2026-01-01T00:00:00Z", "2026-02-20T00:00:00Z", "a 08:55 display 2026-01-12T09:00:00"},
		"other date":       {weekly + `"alerts": {"a": {"trigger": {"offset": "-PT15M"}}}, "recurrenceOverrides": {"2026-01-12T09:00:00": {"start": "2026-01-13T12:00:00"}, "2026-01-19T09:00:00": {"alerts": {"x": {"trigger": {"offset": "-P2D"}}}}, "2026-01-26T09:00:00": {"excluded": true}}`, "2026-01-12T00:00:00Z", "2026-02-01T00:00:00Z", "a 11:45 display 2026-01-12T09:00:00; x 09:00 display 2026-01-19T09:00:00"},
		"zone of calendar": {`"calendarIds": {"local": true}, "start": "2026-01-05T09:00:00", "alerts": {"a": {"trigger": {"offset": "PT0S"}}}`, "2026-01-05T00:00:00Z", "2026-01-06T00:00:00Z", "a 08:00 display "},
		"no zone":          {`"calendarIds": {"work": true}, "start": "2026-01-05T09:00:00", "alerts": {"a": {"trigger": {"offset": "PT0S"}}}`, "2026-01-05T00:00:00Z", "2026-01-06T00:00:00Z", "a 14:00 display "},
		"not subscribed":   {`"calendarIds": {"muted": true}, "start": "2026-01-05T09:00:00", "alerts": {"a": {"trigger": {"offset": "PT0S"}}}`, "2026-01-05T00:00:00Z", "2026-01-06T00:00:00Z", ""},
		"draft":            {work + `"isDraft": true, "alerts": {"a": {"trigger": {"offset": "PT0S"}}}`, "2026-01-05T00:00:00Z", "2026-01-06T00:00:00Z", ""},
	} {
		got, err := parse(t, x.event).DueAlerts(calendars, Zone("America/New_York"), moment(t, x.from), moment(t, x.until))
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
		var all []string
		for _, d := range got {
			all = append(all, fmt.Sprintf("%s %s %s %s", d.ID, d.At.UTC().Format("15:04"), d.Action, d.RecurrenceID))
		}
		if s := strings.Join(all, "; "); s != x.want {
			t.Errorf("%s: got %q, want %q", name, s, x.want)
		}
	}
	often := parse(t, work+`"recurrenceRule": {"frequency": "secondly"}, "alerts": {"a": {"trigger": {"offset": "PT0S"}}}`)
	if _, err := often.DueAlerts(calendars, time.UTC, moment(t, "2026-01-06T00:00:00Z"), moment(t, "2026-01-07T00:00:00Z")); !errors.Is(err, ErrCannotExpand) {
		t.Error("every second:", err)
	}

	m := DueAlert{ID: "a", RecurrenceID: "2026-01-12T09:00:00"}.Message("ann", &Event{ID: "e", UID: "u"})
	b, _ := json.Marshal(m.Data)
	if want := `{"@type":"CalendarAlert","accountId":"ann","calendarEventId":"e","uid":"u","recurrenceId":"2026-01-12T09:00:00","alertId":"a"}`; string(b) != want || m.Type != "CalendarAlert" || m.Event != "calendarAlert" {
		t.Errorf("got %s %+v", b, m)
	}
	b, _ = json.Marshal(DueAlert{ID: "a"}.Message("ann", &Event{ID: "e"}).Data)
	if !strings.Contains(string(b), `"recurrenceId":null`) {
		t.Errorf("got %s", b)
	}
}

func TestMerge(t *testing.T) {
	at := func(hour int) jmap.UTCDate { return jmap.UTCDate{Time: time.Date(2026, 1, 5, hour, 0, 0, 0, time.UTC)} }
	for in, want := range map[string]string{
		"":                    "",
		"1-3c 2-4c":           "1-4c",
		"1-2c 2-3c":           "1-3c",
		"1-2c 2-3t":           "1-2c 2-3t",
		"1-2c 3-4c":           "1-2c 3-4c",
		"1-9t 3-6u 4-5c":      "1-3t 3-4u 4-5c 5-6u 6-9t",
		"4-5c 1-9c 3-6u 9-9t": "1-9c",
		"1-5t 1-5t 5-6c 1-2u": "1-2u 2-5t 5-6c",
	} {
		var periods []busyPeriod
		for _, s := range strings.Fields(in) {
			var a, b int
			var level string
			fmt.Sscanf(s, "%d-%d%s", &a, &b, &level)
			periods = append(periods, busyPeriod{Start: at(a), End: at(b), Status: levels[strings.Index("cut", level)]})
		}
		var got []string
		for _, p := range merge(periods) {
			got = append(got, fmt.Sprintf("%d-%d%s", p.Start.Hour(), p.End.Hour(), p.Status[:1]))
		}
		if s := strings.Join(got, " "); s != want {
			t.Errorf("%s: got %s, want %s", in, s, want)
		}
	}
}

func TestAvailability(t *testing.T) {
	s := &Schedule{Account: "ann", Addresses: []string{"mailto:ann@example.com"}, TimeZone: "Europe/Amsterdam"}
	var refuse error
	f := newFixture(t, false, Limits{}, func(c *Config, _ *jmap.Server) {
		c.Availability = func(_ context.Context, account, principal jmap.ID, after, before time.Time) (*Schedule, error) {
			if account != "ann" || principal != "p1" || !after.Before(before) {
				t.Error("asked for", account, principal, after, before)
			}
			return s, refuse
		}
	})
	calendar := func(id jmap.ID, include string, r Rights) Calendar {
		return Calendar{ID: id, IsSubscribed: true, IncludeInAvailability: include, MyRights: r}
	}
	busy, read := Rights{MayReadFreeBusy: true}, Rights{MayReadFreeBusy: true, MayReadItems: true}
	s.Calendars = []Calendar{calendar("busy", "all", busy), calendar("read", "all", read), calendar("attending", "attending", busy), calendar("none", "none", busy), calendar("closed", "all", Rights{}), {ID: "left", IncludeInAvailability: "all", MyRights: read}}
	ask := func(user, more string, want ...string) {
		t.Helper()
		f.call(user, "Principal/getAvailability", `"id": "p1", "utcStart": "2026-01-05T00:00:00Z", "utcEnd": "2026-01-19T00:00:00Z"`+more, want...)
	}
	period := func(start, end, status string) string {
		return `{"utcStart":"2026-01-` + start + `:00:00Z","utcEnd":"2026-01-` + end + `:00:00Z","busyStatus":"` + status + `","event":null,"accountId":null}`
	}
	event := func(calendar, more string) Event {
		return *parse(t, `"id": "e1", "calendarIds": {"`+calendar+`": true}, "title": "Dentist", "start": "2026-01-05T09:00:00", "timeZone": "Etc/UTC", "duration": "PT1H"`+more)
	}
	floating := event("busy", "")
	floating.TimeZone = ""
	me := func(more string) string {
		return `, "participants": {"a": {"calendarAddress": "mailto:ANN@example.com"` + more + `}}`
	}
	one := period("05T09", "05T10", "confirmed")
	for name, x := range map[string]struct {
		event Event
		want  string
	}{
		"plain":            {event("busy", ""), one},
		"no zone":          {floating, period("05T08", "05T09", "confirmed")},
		"tentative":        {event("busy", `, "status": "tentative"`), period("05T09", "05T10", "tentative")},
		"cancelled":        {event("busy", `, "status": "cancelled"`), ""},
		"free":             {event("busy", `, "freeBusyStatus": "free"`), ""},
		"secret":           {event("busy", `, "privacy": "secret"`), ""},
		"private":          {event("busy", `, "privacy": "private"`), one},
		"not subscribed":   {event("left", ""), ""},
		"no right":         {event("closed", ""), ""},
		"does not count":   {event("none", ""), ""},
		"not attending":    {event("attending", ""), ""},
		"attending":        {event("attending", me(`, "participationStatus": "accepted"`)), one},
		"not answered":     {event("busy", me("")), period("05T09", "05T10", "unavailable")},
		"own meeting":      {event("busy", me(`, "isOwner": true`)), one},
		"maybe":            {event("busy", me(`, "participationStatus": "tentative"`)), period("05T09", "05T10", "tentative")},
		"declined":         {event("busy", me(`, "participationStatus": "declined"`)), ""},
		"series":           {event("busy", `, "recurrenceRule": {"frequency": "weekly"}, "recurrenceOverrides": {"2026-01-12T09:00:00": {"start": "2026-01-13T09:00:00", "status": "tentative"}}`), one + "," + period("13T09", "13T10", "tentative")},
		"unknown calendar": {event("other", ""), ""},
	} {
		s.Events = []Event{x.event}
		t.Run(name, func(t *testing.T) { f.T = t; ask("ann", "", `"list":[`+x.want+`]`) })
	}
	f.T = t

	// Details, only with the right to read, and never what is personal.
	s.Events = []Event{event("read", `, "alerts": {"a": {"trigger": {"offset": "PT0S"}}}, "recurrenceRule": {"frequency": "weekly"}`), event("busy", ""), event("read", `, "privacy": "private"`)}
	ask("ann", `, "showDetails": true`, `"title":"Dentist"`, `"accountId":"ann"`, `"id":"e1_20260112T090000"`, `"event":null`, "!alerts", `"recurrenceId":"2026-01-12T09:00:00"`)
	ask("ann", `, "showDetails": true, "eventProperties": ["id", "utcStart"]`, `"event":{"id":"e1_20260105T090000","utcStart":"2026-01-05T09:00:00Z"}`, "!Dentist")
	ask("ann", "", "!Dentist", `"list":[`+one+","+period("12T09", "12T10", "confirmed")+"]")
	both := event("read", "")
	both.CalendarIDs["busy"], both.CalendarIDs["unknown"] = true, true
	s.Events = []Event{both}
	ask("ann", `, "showDetails": true`, `"calendarIds":{"read":true}`)
	s.Own = true
	s.Events = []Event{event("busy", `, "privacy": "secret"`)}
	ask("ann", "", one)
	s.Own = false

	f.call("ann", "Principal/getAvailability", `"id": "p1", "utcStart": "2026-01-05T00:00:00Z", "utcEnd": "2026-07-05T00:00:00Z"`, "tooLarge")
	f.call("ann", "Principal/getAvailability", `"id": "p1", "utcStart": "2026-01-05T00:00:00Z", "utcEnd": "2026-01-05T00:00:00Z"`, "invalidArguments")
	f.call("ann", "Principal/getAvailability", `"id": "p1"`, "invalidArguments")
	// Each of these series is just within what one rule may take.
	hard := event("busy", `, "recurrenceRule": {"frequency": "secondly", "count": 300000}`)
	hard.Start, hard.Duration = "2026-01-01T12:00:00", ""
	s.Events = []Event{hard}
	ask("ann", "", `"list":[]`)
	s.Events = slices.Repeat([]Event{hard}, 10)
	ask("ann", "", `"tooLarge"`)
	refuse = jmap.ErrForbidden
	ask("ann", "", `"type":"forbidden"`)
	refuse = jmap.ErrNotFound
	ask("ann", "", `"type":"notFound"`)
}

type files map[jmap.ID]string

func (f files) Upload(context.Context, jmap.ID, string, io.Reader) (jmap.ID, error) {
	return "", jmap.ErrForbidden
}
func (f files) Download(_ context.Context, _, id jmap.ID) (io.ReadCloser, error) {
	if s, ok := f[id]; ok {
		return io.NopCloser(bytes.NewReader([]byte(s))), nil
	}
	return nil, jmap.ErrNotFound
}

func TestParseFile(t *testing.T) {
	f := newFixture(t, false, Limits{}, func(c *Config, srv *jmap.Server) {
		srv.Blobs = files{"good": "ICAL Lunch", "bad": "x"}
		c.Parse = func(_ context.Context, r io.Reader) ([]Event, error) {
			b, err := io.ReadAll(r)
			title, ok := strings.CutPrefix(string(b), "ICAL ")
			if !ok {
				return nil, ErrNotParsable
			}
			return []Event{{UID: "u", Title: title, Start: "2026-01-05T12:00:00"}}, err
		}
	})
	f.call("ann", "CalendarEvent/parse", `"blobIds": ["good", "bad", "gone", "good"]`, `"parsed":{"good":[{`, `"title":"Lunch"`, `"notFound":["gone"]`, `"notParsable":["bad"]`, "!calendarIds", "!isDraft")
	f.call("ann", "CalendarEvent/parse", `"blobIds": ["good"], "properties": ["title", "id"]`, `"good":[{"id":null,"title":"Lunch"}]`, `"notFound":null`)
	f.call("ann", "CalendarEvent/parse", `"properties": []`, "invalidArguments")
}
