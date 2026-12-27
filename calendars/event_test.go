package calendars

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/dayvian-official/jmap"
)

func parse(t *testing.T, text string) *Event {
	t.Helper()
	e := &Event{}
	e.SetDefaults()
	e.UID, e.Start = "u", "2026-01-05T09:00:00"
	if err := json.Unmarshal([]byte("{"+text+"}"), e); err != nil {
		t.Fatalf("%s: %v", text, err)
	}
	return e
}

func TestLocalTime(t *testing.T) {
	for _, x := range []struct{ zone, local, want string }{
		{"Etc/UTC", "2026-01-05T09:00:00", "2026-01-05T09:00:00Z"},
		{"Europe/Amsterdam", "2026-07-05T09:00:00", "2026-07-05T07:00:00Z"},
		// The two examples of the draft: a time that is there twice, and one that is not there.
		{"America/Los_Angeles", "2020-11-01T01:30:00", "2020-11-01T08:30:00Z"},
		{"Australia/Melbourne", "2020-10-04T02:30:00", "2020-10-03T16:30:00Z"},
		{"Europe/Amsterdam", "2026-10-25T02:30:00", "2026-10-25T00:30:00Z"},
		{"Europe/Amsterdam", "2026-10-25T03:00:00", "2026-10-25T02:00:00Z"},
		{"Europe/Amsterdam", "2026-03-29T02:30:00", "2026-03-29T01:30:00Z"},
		{"Pacific/Apia", "2011-12-30T12:00:00", "2011-12-30T22:00:00Z"}, // a day that did not exist
		{"Etc/UTC", "2026-02-30T09:00:00", "0001-01-01T00:00:00Z"},
	} {
		if got := LocalTime(x.local).In(Zone(x.zone)).UTC().Format(time.RFC3339); got != x.want {
			t.Errorf("%s in %s: %s, want %s", x.local, x.zone, got, x.want)
		}
	}
	for _, name := range []string{"Local", "Nowhere/City", "../etc/passwd", "/etc/passwd", ""} {
		if Zone(name) != nil {
			t.Errorf("%q is a time zone", name)
		}
	}
}

func TestDuration(t *testing.T) {
	for s, want := range map[string]string{
		"P1W": "7 0s", "P1W2D": "9 0s", "P1DT12H": "1 12h0m0s", "PT0S": "0 0s", "PT1H30M": "0 1h30m0s", "PT90M": "0 1h30m0s", "PT1H2M3S": "0 1h2m3s", "-P1DT1H": "-1 -1h0m0s", "+PT5M": "0 5m0s",
		"P": "", "PT": "", "P1DT": "", "PT1H3S": "", "P1D1W": "", "PT1M1H": "", "PT1": "", "1D": "", "P1Y": "", "PT1.5H": "", "P1H": "", "PT1D": "", "P-1D": "", "--P1D": "", "P99999999999999999999D": "", "PT999999999999H": "",
	} {
		days, exact, ok := Duration(s).Parts()
		if got := fmt.Sprint(days, " ", exact); ok != (want != "") || ok && got != want {
			t.Errorf("%s: %s %v, want %q", s, got, ok, want)
		}
	}
	zone := Zone("Europe/Amsterdam")
	start := LocalTime("2026-03-28T12:00:00").In(zone)
	for d, want := range map[Duration]string{"P1D": "2026-03-29T12:00:00", "PT24H": "2026-03-29T13:00:00", "-P1D": "2026-03-27T12:00:00", "P1DT1H": "2026-03-29T13:00:00"} {
		if got := LocalTimeOf(add(start, d)); string(got) != want {
			t.Errorf("%s: %s, want %s", d, got, want)
		}
	}
	for seconds, want := range map[int]Duration{0: "PT0S", 5: "PT5S", 60: "PT1M", 3600: "PT1H", 3605: "PT1H0M5S", 90061: "PT25H1M1S"} {
		got := between(start, start.Add(time.Duration(seconds)*time.Second))
		if _, exact, ok := got.Parts(); got != want || !ok || exact != time.Duration(seconds)*time.Second {
			t.Errorf("%d: %s, want %s", seconds, got, want)
		}
	}
}

// valid are events that the standard allows, among them its own examples.
var valid = []string{
	`"title": "Some event", "timeZone": "America/New_York", "duration": "PT1H", "updated": "2020-01-02T18:23:04Z"`,
	`"title": "April Fool's Day", "showWithoutTime": true, "duration": "P1D", "recurrenceRule": {"@type": "RecurrenceRule", "frequency": "yearly"}`,
	`"timeZone": "Europe/Berlin", "endTimeZone": "Asia/Tokyo", "locations": {"1": {"@type": "Location", "name": "Frankfurt"}, "2": {"coordinates": "geo:35.76,140.38", "locationTypes": {"airport": true}}}, "mainLocationId": "1"`,
	`"virtualLocations": {"v": {"uri": "https://example.com/meet", "features": {"video": true, "example.com:holo": true}}}, "links": {"l": {"href": "https://example.com/a.png", "rel": "icon", "display": {"badge": true}}, "b": {"blobId": "B1", "contentType": "text/plain; charset=x"}}`,
	`"description": "<b>x</b>", "descriptionContentType": "text/html; charset=UTF-8", "locale": "en-GB", "keywords": {"a b": true}, "categories": {"http://example.com/c": true}, "color": "DarkRed"`,
	`"color": "#aAbB01", "priority": 9, "freeBusyStatus": "free", "privacy": "example.com:hidden", "status": "tentative", "example.com:x": {"Start": 1}, "somethingNew": [1]`,
	`"organizerCalendarAddress": "mailto:o@example.com", "participants": {"a": {"name": "Ann", "email": "ann@example.com", "calendarAddress": "mailto:ann@example.com", "isOwner": true, "role": "chair", "scheduleUpdated": "2026-01-01T00:00:00Z"}, "b": {"name": "A guest"}}`,
	`"alerts": {"a": {"trigger": {"offset": "-PT15M"}, "acknowledged": "2026-01-01T00:00:00Z"}, "b": {"trigger": {"@type": "AbsoluteTrigger", "when": "2026-01-01T00:00:00Z"}, "relatedTo": {"a": {"relation": {"snooze": true}}}, "action": "email"}, "c": {"trigger": {"@type": "example.com:Place", "where": "x"}}}`,
	`"recurrenceId": "2026-01-05T09:00:00", "recurrenceIdTimeZone": "Etc/UTC", "relatedTo": {"other": {}, "next": {"relation": {"next": true}}}`,
	`"recurrenceRule": {"frequency": "weekly", "interval": 2, "byDay": [{"day": "mo"}, {"@type": "NDay", "day": "fr", "nthOfPeriod": -1}], "byMonth": ["3L", "12"], "byMonthDay": [-31], "until": "2026-06-24T09:00:00"},
	 "recurrenceOverrides": {"2026-01-07T14:00:00": {"title": "Introduction"}, "2026-04-01T09:00:00": {"excluded": true}, "2026-06-25T09:00:00": {"start": "2026-06-25T10:00:00", "duration": "PT2H"}, "2026-02-02T09:00:00": {}}`,
	`"participants": {"a": {"name": "Ann"}}, "recurrenceOverrides": {"2026-01-07T14:00:00": {"participants/a/description": "Late", "participants/b": {"name": "Bob"}, "alerts": {"x": {"trigger": {"offset": "PT0S"}}}}, "2026-01-08T14:00:00": {"participants/a": null}}`,
}

func TestValid(t *testing.T) {
	for _, text := range valid {
		e := parse(t, text)
		if err := e.Check(); err != nil {
			t.Errorf("%s: %v", text, err)
		}
		// Nothing is lost.
		raw, err := json.Marshal(e, json.Deterministic(true))
		if err != nil {
			t.Fatal(err)
		}
		got, sent := map[string]jsontext.Value{}, map[string]jsontext.Value{}
		if json.Unmarshal(raw, &got) != nil || json.Unmarshal([]byte("{"+text+"}"), &sent) != nil {
			t.Fatal(string(raw))
		}
		for name, want := range sent {
			have := got[name]
			if want.Canonicalize() != nil || have.Canonicalize() != nil || string(have) != string(want) {
				t.Errorf("%s became %s", want, have)
			}
		}
	}
}

func TestInvalid(t *testing.T) {
	for text, want := range map[string]string{
		`"@type": "Group"`:                      "@type",
		`"version": "1.0"`:                      "version",
		`"uid": ""`:                             "uid",
		`"start": ""`:                           "start",
		`"start": "2026-02-30T00:00:00"`:        "start",
		`"start": "2026-02-03T00:00:00Z"`:       "start",
		`"start": "2026-02-03T00:00:00.5"`:      "start",
		`"updated": "2026-02-03T00:00:00.5Z"`:   "updated",
		`"method": "invite"`:                    "method",
		`"timeZone": "no zone"`:                 "timeZone",
		`"endTimeZone": "Etc/UTC"`:              "endTimeZone",
		`"duration": "-PT1H"`:                   "duration",
		`"duration": "1 hour"`:                  "duration",
		`"status": "maybe"`:                     "status",
		`"Title": "x"`:                          "Title",
		`"some thing": 1`:                       "some thing",
		`"excluded": true`:                      "excluded",
		`"color": "#abc"`:                       "color",
		`"color": "redish"`:                     "color",
		`"priority": 10`:                        "priority",
		`"sequence": -1`:                        "sequence",
		`"descriptionContentType": "image/png"`: "descriptionContentType",
		`"descriptionContentType": "text/plain; charset=latin1"`:             "descriptionContentType",
		`"categories": {"work": true}`:                                       "categories",
		`"relatedTo": {"x": {"relation": {"snooze": true}}}`:                 "relatedTo",
		`"locations": {"a": {}}`:                                             "locations",
		`"locations": {"a b": {"name": "x"}}`:                                "locations",
		`"locations": {"a": {"name": "x", "links": {}}}`:                     "locations",
		`"locations": {"a": {"coordinates": "http://x"}}`:                    "locations",
		`"mainLocationId": "a"`:                                              "mainLocationId",
		`"virtualLocations": {"a": {"name": "x"}}`:                           "virtualLocations",
		`"links": {"a": {}}`:                                                 "links",
		`"links": {"a": {"href": "x:y", "blobId": "b"}}`:                     "links",
		`"links": {"a": {"href": "x:y", "display": {"badge": true}}}`:        "links",
		`"participants": {"a": {"email": "a@example.com"}}`:                  "participants",
		`"participants": {"a": {"isOwner": true}}`:                           "participants",
		`"participants": {"a": {"calendarAddress": "mailto:a@example.com"}}`: "organizerCalendarAddress",
		`"organizerCalendarAddress": "mailto:a@example.com"`:                 "organizerCalendarAddress",
		`"organizerCalendarAddress": "mailto:a@example.com", "participants": {"a": {"calendarAddress": "mailto:a@example.com", "email": "Ann <a@example.com>"}}`: "participants",
		`"organizerCalendarAddress": "mailto:a@example.com", "participants": {"a": {"calendarAddress": "mailto:a@example.com", "delegatedTo": {}}}`:              "participants",
		`"alerts": {"a": {}}`: "alerts",
		`"alerts": {"a": {"trigger": {"offset": "PT1H", "relativeTo": "middle"}}}`:                  "alerts",
		`"alerts": {"a": {"trigger": {"@type": "AbsoluteTrigger"}}}`:                                "alerts",
		`"alerts": {"a": {"trigger": {"when": "2026-01-01T00:00:00Z", "offset": "PT1H"}}}`:          "alerts",
		`"recurrenceId": "2026-01-05T09:00:00", "recurrenceRule": {"frequency": "daily"}`:           "recurrenceId",
		`"recurrenceIdTimeZone": "Etc/UTC"`:                                                         "recurrenceIdTimeZone",
		`"recurrenceRule": {}`:                                                                      "recurrenceRule",
		`"recurrenceRule": {"frequency": "Daily"}`:                                                  "recurrenceRule",
		`"recurrenceRule": {"frequency": "daily", "interval": -1}`:                                  "recurrenceRule",
		`"recurrenceRule": {"frequency": "daily", "count": 0}`:                                      "recurrenceRule",
		`"recurrenceRule": {"frequency": "daily", "count": 1, "until": "2026-01-05T09:00:00"}`:      "recurrenceRule",
		`"recurrenceRule": {"frequency": "daily", "byDay": []}`:                                     "recurrenceRule",
		`"recurrenceRule": {"frequency": "daily", "byDay": [{"day": "monday"}]}`:                    "recurrenceRule",
		`"recurrenceRule": {"frequency": "daily", "byHour": []}`:                                    "recurrenceRule",
		`"recurrenceRule": {"frequency": "daily", "byHour": [24]}`:                                  "recurrenceRule",
		`"recurrenceRule": {"frequency": "daily", "byMonthDay": [0]}`:                               "recurrenceRule",
		`"recurrenceRule": {"frequency": "daily", "byMonth": ["0"]}`:                                "recurrenceRule",
		`"recurrenceRule": {"frequency": "daily", "byMonth": ["L"]}`:                                "recurrenceRule",
		`"recurrenceOverrides": {"tomorrow": {}}`:                                                   "recurrenceOverrides",
		`"recurrenceOverrides": {"2026-01-07T14:00:00": {"excluded": true, "title": "x"}}`:          "recurrenceOverrides",
		`"recurrenceOverrides": {"2026-01-07T14:00:00": {"excluded": false}}`:                       "recurrenceOverrides",
		`"recurrenceOverrides": {"2026-01-07T14:00:00": {"uid": "x"}}`:                              "recurrenceOverrides",
		`"recurrenceOverrides": {"2026-01-07T14:00:00": {"calendarIds/x": true}}`:                   "recurrenceOverrides",
		`"recurrenceOverrides": {"2026-01-07T14:00:00": {"recurrenceRule/count": 3}}`:               "recurrenceOverrides",
		`"recurrenceOverrides": {"2026-01-07T14:00:00": {"participants/a/calendarAddress": "x:y"}}`: "recurrenceOverrides",
		`"recurrenceOverrides": {"2026-01-07T14:00:00": {"locations/a/name": "x"}}`:                 "recurrenceOverrides",
		`"recurrenceOverrides": {"2026-01-07T14:00:00": {"start": null}}`:                           "recurrenceOverrides",
		`"recurrenceOverrides": {"2026-01-07T14:00:00": {"title": 5}}`:                              "recurrenceOverrides",
		`"recurrenceOverrides": {"2026-01-07T14:00:00": {"status": "maybe"}}`:                       "recurrenceOverrides",
	} {
		e := parse(t, text)
		bad, _ := errors.AsType[*jmap.Error](e.Check())
		if bad == nil || strings.Join(bad.Properties, " ") != want {
			t.Errorf("%s: %v %+v", text, bad, bad)
		}
	}
}

func TestOccurrences(t *testing.T) {
	utc := func(s string) time.Time {
		at, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return at
	}
	series := `"timeZone": "Europe/Amsterdam", "duration": "PT1H", "recurrenceRule": {"frequency": "daily"}, "recurrenceOverrides": {
		"2026-03-28T09:00:00": {"excluded": true},
		"2026-03-30T09:00:00": {"start": "2026-04-02T07:00:00", "title": "Moved"},
		"2026-06-01T09:00:00": {"start": "2026-03-29T23:00:00", "timeZone": "Etc/UTC", "duration": "PT30M"},
		"2026-03-29T15:30:00": {}}`
	for _, x := range []struct{ event, zone, after, before, want string }{
		{`"title": "x"`, "Europe/Amsterdam", "2026-01-05T07:59:59Z", "2026-01-05T08:00:01Z", "/2026-01-05T08:00:00Z/0s"},
		{`"title": "x"`, "Etc/UTC", "2026-01-05T07:59:59Z", "2026-01-05T09:00:00Z", ""},
		{`"duration": "PT1H"`, "Etc/UTC", "2026-01-05T10:00:00Z", "2026-01-06T09:00:00Z", ""}, // it ended just then
		{`"duration": "P2D", "recurrenceRule": {"frequency": "weekly"}`, "Etc/UTC", "2027-01-06T08:00:00Z", "2027-01-06T08:30:00Z", "2027-01-04T09:00:00/2027-01-04T09:00:00Z/48h0m0s"},
		{series, "Etc/UTC", "2026-03-27T00:00:00Z", "2026-04-01T00:00:00Z",
			"2026-03-27T09:00:00/2026-03-27T08:00:00Z/1h0m0s 2026-03-29T09:00:00/2026-03-29T07:00:00Z/1h0m0s 2026-03-29T15:30:00/2026-03-29T13:30:00Z/1h0m0s " +
				"2026-06-01T09:00:00/2026-03-29T23:00:00Z/30m0s 2026-03-31T09:00:00/2026-03-31T07:00:00Z/1h0m0s"},
		{series, "Etc/UTC", "2026-04-02T04:00:00Z", "2026-04-02T06:00:00Z", "2026-03-30T09:00:00/2026-04-02T05:00:00Z/1h0m0s"},
		{series, "Etc/UTC", "2025-01-01T00:00:00Z", "2026-01-06T00:00:00Z", "2026-01-05T09:00:00/2026-01-05T08:00:00Z/1h0m0s"},
		{`"recurrenceOverrides": {"2026-02-01T10:00:00": {}, "2026-01-05T09:00:00": {"excluded": true}}`, "Etc/UTC", "2020-01-01T00:00:00Z", "2030-01-06T00:00:00Z", "2026-02-01T10:00:00/2026-02-01T10:00:00Z/0s"},
		{`"recurrenceRule": {"frequency": "secondly"}`, "Etc/UTC", "2026-01-07T00:00:00Z", "2026-01-08T00:00:00Z", ErrCannotExpand.Error()},
		{`"recurrenceRule": {"frequency": "daily", "rscale": "chinese"}`, "Etc/UTC", "2026-01-07T00:00:00Z", "2026-01-08T00:00:00Z", ErrCannotExpand.Error()},
		{`"timeZone": "Nowhere/City"`, "Etc/UTC", "2026-01-07T00:00:00Z", "2026-01-08T00:00:00Z", jmap.Invalid("this server does not know the time zone").Error()},
		{`"recurrenceRule": {"frequency": "yearly", "interval": 1000}`, "Etc/UTC", "9000-01-07T00:00:00Z", "9999-12-31T23:59:59Z", "9026-01-05T09:00:00/9026-01-05T09:00:00Z/0s"},
	} {
		e := parse(t, x.event)
		if err := e.Check(); err != nil {
			t.Fatal(err)
		}
		found, err := e.Occurrences(Zone(x.zone), utc(x.after), utc(x.before), 100)
		var out []string
		for _, o := range found {
			out = append(out, fmt.Sprintf("%s/%s/%v", o.ID, o.Start.UTC().Format(time.RFC3339), o.End.Sub(o.Start)))
		}
		if err != nil {
			out = []string{err.Error()}
		}
		if got := strings.Join(out, " "); got != x.want {
			t.Errorf("%s from %s to %s\n got %s\nwant %s", x.event, x.after, x.before, got, x.want)
		}
	}
}

func TestInstance(t *testing.T) {
	e := parse(t, `"title": "Meeting", "timeZone": "Europe/Amsterdam", "keywords": {"a": true}, "example.com:x": 1, "recurrenceRule": {"frequency": "weekly", "count": 3},
		"recurrenceOverrides": {"2026-01-12T09:00:00": {"title": "Other", "keywords/b": true, "start": "2026-01-13T10:00:00"}, "2026-01-19T09:00:00": {"excluded": true}, "2026-05-01T09:00:00": {}}`)
	show := func(id LocalTime) string {
		one, err := e.Instance(id)
		if err != nil {
			return err.Error()
		}
		if one.RecurrenceRule != nil || one.RecurrenceOverrides != nil || one.RecurrenceID != id || one.RecurrenceIDTimeZone != "Europe/Amsterdam" || one.UID != "u" || string(one.Other["example.com:x"]) != "1" {
			t.Errorf("%+v", one)
		}
		if err := one.Check(); err != nil {
			t.Error(err)
		}
		return fmt.Sprint(one.Start, " ", one.Title, " ", len(one.Keywords))
	}
	missing := jmap.ErrNotFound.Error()
	for id, want := range map[LocalTime]string{
		"2026-01-05T09:00:00": "2026-01-05T09:00:00 Meeting 1",
		"2026-01-12T09:00:00": "2026-01-13T10:00:00 Other 2",
		"2026-05-01T09:00:00": "2026-05-01T09:00:00 Meeting 1",
		"2026-01-19T09:00:00": missing, // excluded
		"2026-01-26T09:00:00": missing, // after the last one
		"2026-01-06T09:00:00": missing,
		"never":               missing,
	} {
		if got := show(id); got != want {
			t.Errorf("%s: %s, want %s", id, got, want)
		}
	}
	if len(e.Keywords) != 1 {
		t.Error("the series changed")
	}
	if _, err := parse(t, `"title": "x"`).Instance("2026-01-05T09:00:00"); !errors.Is(err, jmap.ErrNotFound) {
		t.Error("an event that does not repeat has no instances")
	}
}

// FuzzEvent looks for input that crashes, takes long, or that Check accepts and
// the rest cannot handle.
func FuzzEvent(f *testing.F) {
	for _, text := range valid {
		f.Add("{" + text + "}")
	}
	f.Fuzz(func(t *testing.T, text string) {
		e := &Event{Type: "Event", Version: "2.0", UID: "u", Start: "2026-01-05T09:00:00"}
		if json.Unmarshal([]byte(text), e) != nil || e.Check() != nil {
			return
		}
		begin := time.Now()
		found, err := e.Occurrences(time.UTC, begin.AddDate(-1, 0, 0), begin.AddDate(1, 0, 0), 50)
		if bad, ok := errors.AsType[*jmap.Error](err); err != nil && !ok {
			t.Fatal(err)
		} else if ok && bad.Type != ErrCannotExpand.Type && bad.Properties == nil {
			t.Fatal(bad)
		}
		if err == nil && e.Repeats() {
			for _, o := range found {
				one, err := e.Instance(o.ID)
				if err != nil {
					t.Fatal(o.ID, err)
				}
				if start, end, err := one.Times(time.UTC); err != nil || !start.Equal(o.Start) || !end.Equal(o.End) {
					t.Fatal(o, start, end, err)
				}
				if err := one.Check(); err != nil {
					t.Fatal(o.ID, err)
				}
			}
		}
		if time.Since(begin) > 3*time.Second { // perhaps the computer was busy
			begin = time.Now()
			_ = e.Check()
			_, _ = e.Occurrences(time.UTC, begin.AddDate(-1, 0, 0), begin.AddDate(1, 0, 0), 50)
			if d := time.Since(begin); d > 2*time.Second {
				t.Fatal("it took", d)
			}
		}
	})
}
