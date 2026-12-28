package calendars

import (
	"context"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dayvian-official/jmap"
)

func TestSearch(t *testing.T) {
	fixture{T: t}.both("", func(f fixture) {
		work, home := `"calendarIds": {"work": true}, `, `"calendarIds": {"home": true}, `
		floating := f.put(home + `"uid": "u1", "title": "Lunch", "start": "2026-01-05T12:00:00", "duration": "PT1H"`)
		york := f.put(home + `"uid": "u2", "title": "Call", "start": "2026-01-05T09:00:00", "timeZone": "America/New_York", "duration": "PT1H", "keywords": {"urgent": true}`)
		angeles := f.put(home + `"uid": "u3", "title": "Call later", "start": "2026-01-05T09:00:00", "timeZone": "America/Los_Angeles", "duration": "PT1H"`)
		weekly := f.put(work + `"uid": "u4", "title": "Réunion", "start": "2026-01-06T09:00:00", "timeZone": "Etc/UTC", "duration": "PT1H", "recurrenceRule": {"frequency": "weekly", "count": 4},
			"participants": {"a": {"name": "Ann", "calendarAddress": "mailto:ann@example.com", "isOwner": true}, "c": {"name": "Carl Jones", "calendarAddress": "mailto:carl@example.com"}},
			"locations": {"l": {"name": "Room one"}}, "recurrenceOverrides": {"2026-01-13T09:00:00": {"title": "Party", "start": "2026-01-14T09:00:00"}, "2026-01-20T09:00:00": {"excluded": true}, "2026-02-20T09:00:00": {"locations/l/name": "Garden"}}`)
		secret := f.put(work + `"title": "Hidden Party", "start": "2026-01-06T09:00:00", "privacy": "secret"`)
		private := f.put(work + `"title": "Private Party", "start": "2026-01-06T09:00:00", "privacy": "private"`)
		quiet := f.put(work + `"title": "Quiet", "start": "2026-01-06T08:00:00", "hideAttendees": true, "participants": {"a": {"calendarAddress": "mailto:ann@example.com", "isOwner": true}, "c": {"name": "Carl Jones", "calendarAddress": "mailto:carl@example.com"}}`)

		query := func(user, args string, want ...string) {
			f.Helper()
			text := `"ids":[]`
			if len(want) > 0 {
				text = `"ids":["` + strings.Join(want, `","`) + `"]`
			}
			f.call(user, "CalendarEvent/query", `"sort": [{"property": "start"}], `+args, text)
		}
		query("ann", `"filter": {"inCalendar": "home"}`, floating, york, angeles)
		query("ann", `"filter": {"inCalendar": "home"}, "timeZone": "America/Los_Angeles"`, york, angeles, floating)
		query("ann", `"filter": {"title": "CALL"}`, york, angeles)
		query("ann", `"filter": {"text": "call urgent"}`, york)
		query("ann", `"filter": {"uid": "u3"}`, angeles)
		query("ann", `"filter": {"title": "reunion"}`, weekly)
		query("ann", `"filter": {"title": "party", "inCalendar": "work"}`, weekly, secret, private)
		query("ann", `"filter": {"location": "garden", "title": "party"}`, weekly) // on two dates
		query("ann", `"filter": {"participant": "jones"}`, quiet, weekly)
		query("ann", `"filter": {"owner": "jones"}`)
		query("ann", `"filter": {"owner": "ann@example.com", "text": "\"room one\""}`, weekly)
		query("ann", `"filter": {"operator": "NOT", "conditions": [{"inCalendar": "work"}, {"title": "call"}]}`, floating)

		// What Bob may not see, he cannot find either.
		query("bob", `"filter": {"text": "party"}`, weekly)
		query("bob", `"filter": {"participant": "jones"}`, weekly)
		query("bob", `"filter": null`, quiet, weekly, private)

		// Days.
		query("ann", `"filter": {"after": "2026-01-05T13:00:00", "inCalendar": "home"}`, york, angeles)
		query("ann", `"filter": {"before": "2026-01-05T12:00:01", "inCalendar": "home"}`, floating)
		query("ann", `"filter": {"after": "2026-01-05T12:00:00", "before": "2026-01-05T15:00:00", "inCalendar": "home"}, "timeZone": "Asia/Tokyo"`, floating)
		query("ann", `"filter": {"after": "2026-02-20T09:30:00"}`, weekly)
		query("ann", `"filter": {"after": "2026-02-20T10:00:00"}`)
		query("ann", `"filter": {"operator": "AND", "conditions": [{"after": "2026-01-10T00:00:00"}, {"before": "2026-01-20T00:00:00"}]}`, weekly)
		if f.asked != "" && f.asked != "2026-01-09 2026-01-21" {
			f.Error("the storage was asked for", f.asked)
		}

		// Single dates.
		on := func(day string) string { return weekly + "_2026" + day + "T090000" }
		days := `"filter": {"after": "2026-01-06T09:30:00", "before": "2026-03-01T00:00:00", "inCalendar": "work"%s}, "expandRecurrences": true`
		query("ann", fmt.Sprintf(days, ""), on("0106"), on("0113"), on("0127"), on("0220"))
		query("ann", fmt.Sprintf(days, `, "title": "party"`), on("0113"))
		query("ann", fmt.Sprintf(days, `, "title": "party", "location": "garden"`))
		query("ann", fmt.Sprintf(days, `, "location": "garden"`), on("0220"))
		query("ann", `"filter": {"after": "2026-01-05T00:00:00", "before": "2026-01-05T13:00:00"}, "expandRecurrences": true`, floating)
		f.call("ann", "CalendarEvent/query", fmt.Sprintf(days, "")+`, "position": 1, "limit": 2, "calculateTotal": true`, `"total":4`, `"canCalculateChanges":false`)
		f.call("ann", "CalendarEvent/queryChanges", fmt.Sprintf(days, "")+`, "sinceQueryState": "0"`, "cannotCalculateChanges")
		for args, want := range map[string]string{
			`"expandRecurrences": true`: "invalidArguments",
			`"expandRecurrences": true, "filter": {"after": "2026-01-05T00:00:00"}`:                                                                       "invalidArguments",
			`"expandRecurrences": true, "filter": {"operator": "AND", "conditions": [{"after": "2026-01-05T00:00:00", "before": "2026-01-06T00:00:00"}]}`: "invalidArguments",
			`"expandRecurrences": true, "filter": {"after": "2026-01-05T00:00:00", "before": "2027-01-11T00:00:00"}`:                                      "expandDurationTooLarge",
			`"filter": {"after": "yesterday"}`:                        "invalidArguments",
			`"timeZone": "Nowhere/City"`:                              "invalidArguments",
			`"sort": [{"property": "title"}]`:                         "unsupportedSort",
			`"filter": {"text": "` + strings.Repeat("a ", 101) + `"}`: "unsupportedFilter",
			`"filter": {"color": "red"}`:                              "unsupportedFilter",
		} {
			f.call("ann", "CalendarEvent/query", args, want)
		}

		// Changes of a list.
		state := len(f.log)
		f.set("ann", `"update": {"`+york+`": {"title": "Lunch"}}`, `"updated":{"`)
		f.call("ann", "CalendarEvent/queryChanges", fmt.Sprintf(`"filter": {"title": "lunch"}, "sort": [{"property": "start"}], "sinceQueryState": "%d"`, state), `"removed":["`+york+`"]`, `"added":[{"id":"`+york+`","index":1}]`)

		// A series that is too much work only stops the search for single dates.
		bad := f.put(home + `"title": "Often", "start": "2026-03-05T09:00:00", "recurrenceRule": {"frequency": "secondly"}`)
		query("ann", `"filter": {"after": "2026-03-06T00:00:00"}`, bad)
		f.call("ann", "CalendarEvent/query", `"filter": {"after": "2026-03-06T00:00:00", "before": "2026-03-07T00:00:00"}, "expandRecurrences": true`, "cannotCalculateOccurrences", bad)
	})
}

// Many series that are hard to calculate do not keep the server busy for long.
func TestSearchLimit(t *testing.T) {
	f := newFixture(t, false, Limits{})
	for range 10 {
		f.put(`"calendarIds": {"home": true}, "start": "2026-01-01T00:00:00", "recurrenceRule": {"frequency": "hourly", "interval": 25, "byMonth": ["2"], "byMonthDay": [30]}`)
	}
	f.call("ann", "CalendarEvent/query", `"filter": {"after": "2027-01-01T00:00:00"}`, `"cannotCalculateOccurrences"`)
	f.call("ann", "CalendarEvent/query", `"filter": {"title": "x"}`, `"ids":[]`)
}

// Dates on which only something personal is different are looked for in the rule.
func TestPersonalLimit(t *testing.T) {
	f := newFixture(t, false, Limits{})
	var dates []string
	for i := range 10 {
		dates = append(dates, fmt.Sprintf(`"2026-01-04T20:3%d:00": {"color": "red"}`, i))
	}
	hard := `"recurrenceRule": {"frequency": "secondly", "count": 1000000}, "recurrenceOverrides": {` + strings.Join(dates, ",") + `}`
	var updates []string
	last := ""
	for range 7 {
		last = f.put(`"calendarIds": {"home": true}, "start": "2026-01-01T00:00:00"`)
		updates = append(updates, `"`+last+`": {`+hard+`}`)
	}
	plain := f.put(`"calendarIds": {"home": true}, "start": "2026-01-01T00:00:00"`)
	updates = append(updates, `"`+plain+`": {"title": "Lunch"}`)
	got := f.set("ann", `"update": {`+strings.Join(updates, ",")+`}`, `"updated":{"e1"`, `"`+plain+`":{`, `"notUpdated":{"`, `"`+last+`":{"type":"cannotCalculateOccurrences"`)
	if _, refused, _ := strings.Cut(got, `"notUpdated"`); strings.Contains(refused, `"`+plain+`"`) || strings.Contains(refused, `"e1"`) {
		t.Error(got)
	}
}

// A set stops when the client is gone.
func TestSetGone(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	f := newFixture(t, true, Limits{}, func(c *Config, _ *jmap.Server) {
		c.IsLocal = func(context.Context, jmap.ID, *Event) (bool, error) {
			cancel()
			return true, nil
		}
	})
	one := `{"calendarIds": {"home": true}, "start": "2026-01-01T00:00:00", "organizerCalendarAddress": "mailto:ann@example.com", "participants": {"a": {"calendarAddress": "mailto:ann@example.com", "isOwner": true}}}`
	body := `{"using": ["urn:ietf:params:jmap:core", "` + Capability + `"], "methodCalls": [["CalendarEvent/set", {"accountId": "ann", "create": {"a": ` + one + `, "b": ` + one + `, "c": ` + one + `}}, "0"]]}`
	r := httptest.NewRequestWithContext(ctx, "POST", "/jmap/api", strings.NewReader(body))
	r.SetBasicAuth("ann", "")
	r.Header.Set("Content-Type", "application/json")
	f.srv.ServeHTTP(httptest.NewRecorder(), r)
	if n := len(f.events["ann"]); n != 1 {
		t.Error(n, "events after the client was gone")
	}
}

// The same for single dates by their ID, and for all calls in a request together.
func TestDateLimit(t *testing.T) {
	f := newFixture(t, false, Limits{})
	var far []string
	for range 7 {
		// This date is just within what one rule may take.
		id := f.put(`"calendarIds": {"work": true}, "start": "2026-01-01T00:00:00", "recurrenceRule": {"frequency": "secondly", "count": 1000000}`)
		far = append(far, `"`+id+`_20260104T203500"`)
	}
	plain := f.put(`"calendarIds": {"work": true}, "title": "Lunch", "start": "2026-01-01T00:00:00"`)
	send := func(calls ...string) string {
		body := `{"using": ["urn:ietf:params:jmap:core", "` + Capability + `"], "methodCalls": [` + strings.Join(calls, ",") + `]}`
		r := httptest.NewRequest("POST", "/jmap/api", strings.NewReader(body))
		r.SetBasicAuth("ann", "")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		f.srv.ServeHTTP(w, r)
		return w.Body.String()
	}
	get := func(ids ...string) string {
		return `["CalendarEvent/get", {"accountId": "ann", "properties": ["title"], "ids": [` + strings.Join(ids, ",") + `]}, "0"]`
	}
	if got := send(get(far[0])); !strings.Contains(got, `"id":`+far[0]) {
		t.Error("one date:", got)
	}
	if got := send(get(far...)); !strings.Contains(got, `"requestTooLarge"`) || strings.Contains(got, `"list"`) {
		t.Error("many dates:", got)
	}

	var calls []string
	for _, id := range far {
		calls = append(calls, get(id))
	}
	calls = append(calls, get(`"`+plain+`"`),
		`["CalendarEvent/set", {"accountId": "ann", "update": {`+far[0]+`: {"title": "x"}}}, "0"]`)
	got := send(calls...)
	for _, want := range []string{`"id":` + far[0], `"requestTooLarge"`, `"title":"Lunch"`, `"notUpdated":{` + far[0] + `:{"type":"cannotCalculateOccurrences"`} {
		if !strings.Contains(got, want) {
			t.Error("many calls: no", want, "in", got)
		}
	}
	if strings.Contains(got, `"id":`+far[6]) {
		t.Error("many calls: no limit in", got)
	}
}

func TestNotifications(t *testing.T) {
	f := newFixture(t, false, Limits{})
	at := func(day int) jmap.UTCDate { return jmap.UTCDate{Time: time.Date(2026, 1, day, 0, 0, 0, 0, time.UTC)} }
	event := func(more string) *Event {
		e := parse(t, `"id": "e1", "calendarIds": {"work": true}, "title": "Meeting", "color": "red", "alerts": {}, "updated": "2026-01-01T00:00:00Z"`)
		e2 := parse(t, more)
		if more != "" {
			e2.ID, e2.CalendarIDs = e.ID, e.CalendarIDs
			return e2
		}
		return e
	}
	guests := `"title": "Meeting", "hideAttendees": true, "organizerCalendarAddress": "mailto:ann@example.com", "participants": {"a": {"calendarAddress": "mailto:ann@example.com", "isOwner": true}, "c": {"calendarAddress": "mailto:carl@example.com"%s}}, "sequence": %d`
	quiet, answered := event(fmt.Sprintf(guests, "", 1)), event(fmt.Sprintf(guests, `, "participationStatus": "accepted"`, 2))
	private := event(`"title": "Secret", "privacy": "private"`)
	coloured := event("")
	coloured.Color = "blue"
	f.notes = []EventNotification{
		{ID: "n1", Created: at(1), ChangedBy: Person{Name: "Dan"}, After: event("")},
		{ID: "n2", Created: at(2), Before: event(""), After: event(`"title": "Other", "color": "green", "isDraft": true`)},
		{ID: "n3", Created: at(3), Before: event("")},
		{ID: "n4", Created: at(4), Before: event(""), After: private},
		{ID: "n5", Created: at(5), Before: quiet, After: answered},
		{ID: "n6", Created: at(6), Before: event(""), After: coloured},
		{ID: "n7", Created: at(7)},
	}
	get := func(user, id string, want ...string) {
		t.Helper()
		f.call(user, "CalendarEventNotification/get", `"ids": ["`+id+`"]`, want...)
	}
	get("bob", "n1", `"type":"created"`, `"changedBy":{"name":"Dan","email":null,"principalId":null,"calendarAddress":null}`, `"comment":null`, `"isDraft":false`, `"calendarEventId":"e1"`, `"title":"Meeting"`, "!eventPatch", "!red", "!calendarIds")
	get("bob", "n2", `"type":"updated"`, `"title":"Meeting"`, `"eventPatch":{"title":"Other","updated":null}`, `"isDraft":true`)
	get("bob", "n3", `"type":"destroyed"`, "!isDraft", "!eventPatch")
	get("bob", "n4", `"notFound":["n4"]`)
	get("ann", "n4", `"title":"Secret"`)
	get("bob", "n5", `"notFound":["n5"]`)
	get("ann", "n5", `"participants/c/participationStatus":"accepted"`)
	get("ann", "n6", `"notFound":["n6"]`)
	f.call("bob", "CalendarEventNotification/changes", `"sinceState": "1"`, `"created":["n1","n2","n3"]`)
	f.call("ann", "CalendarEventNotification/query", `"filter": {"after": "2026-01-02T00:00:00Z", "before": "2026-01-05T00:00:00Z"}, "sort": [{"property": "created", "isAscending": false}]`, `"ids":["n4","n3","n2"]`)
	f.call("ann", "CalendarEventNotification/query", `"filter": {"type": "created", "calendarEventIds": ["e1"]}`, `"ids":["n1"]`)
	f.call("ann", "CalendarEventNotification/query", `"filter": {"calendarEventIds": []}`, `"ids":[]`)
	f.call("ann", "CalendarEventNotification/set", `"create": {"x": {}}, "update": {"n2": {"comment": "x"}}, "destroy": ["n1"]`, `"notCreated":{"x":{"type":"forbidden"`, `"notUpdated":{"n2":{"type":"forbidden"`, `"destroyed":["n1"]`)
	get("ann", "n1", `"notFound":["n1"]`)
}
