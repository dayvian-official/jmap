package calendars

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dayvian-official/jmap"
)

// store has one account, "ann", that Bob can open too, and "bob", which only Bob
// can open.
type store struct {
	events    map[jmap.ID]map[jmap.ID]Event // by account, without what is personal
	personal  map[string]Personal           // by user and event
	calendars map[jmap.ID]map[jmap.ID]Calendar
	rights    map[jmap.ID]Rights // of Bob, in the calendars of Ann
	files     map[string]string
	log       []string // IDs of events that changed
	n         int
	sent      bool // the last change asked for messages
	notes     []EventNotification
	asked     string // what Find was asked for
}

type (
	calendarStore struct{ *store }
	identityStore struct{ *store }
	eventStore    struct{ *store }
	inOne         struct{ eventStore }
	apart         struct{ eventStore }
	storeTx       struct {
		eventStore
		ctx     context.Context
		account jmap.ID
	}
	calendarTx struct {
		calendarStore
		ctx     context.Context
		account jmap.ID
	}
	fileStore struct{ *store }
	noteStore struct{ *store }
)

func (s calendarStore) Get(ctx context.Context, account jmap.ID, ids []jmap.ID, _ []string) (out []Calendar, _ jmap.State, _ error) {
	for _, id := range sorted(s.calendars[account]) {
		c := s.calendars[account][id]
		if c.MyRights = AllRights; !isOwn(ctx, account) {
			c.MyRights = s.rights[id]
		}
		if c.MyRights.MayReadItems && (ids == nil || slices.Contains(ids, id)) {
			out = append(out, c)
		}
	}
	return out, jmap.State(fmt.Sprint(s.n)), nil
}

func (s calendarStore) Changes(context.Context, jmap.ID, jmap.State, int) (jmap.Changes, error) {
	return jmap.Changes{}, jmap.ErrCannotCalculateChanges
}

func (s calendarStore) Write(ctx context.Context, account jmap.ID, fn func(jmap.Tx[Calendar]) error) error {
	return fn(calendarTx{s, ctx, account})
}

func (t calendarTx) State() (jmap.State, error) { return jmap.State(fmt.Sprint(t.n)), nil }
func (t calendarTx) Create(c *Calendar) error {
	t.n++
	c.ID, c.MyRights = jmap.ID(fmt.Sprint("c", t.n)), AllRights
	t.calendars[t.account][c.ID] = *c
	return nil
}
func (t calendarTx) Update(id jmap.ID, change func(*Calendar) error) error {
	found, _, _ := t.Get(t.ctx, t.account, []jmap.ID{id}, nil)
	if len(found) == 0 {
		return jmap.ErrNotFound
	}
	if err := change(&found[0]); err != nil {
		return err
	}
	t.n++
	t.calendars[t.account][id] = found[0]
	return nil
}
func (t calendarTx) Destroy(id jmap.ID) error {
	for _, e := range t.events[t.account] {
		if e.CalendarIDs[id] && !RemoveEvents(t.ctx) {
			return ErrHasEvents
		}
	}
	t.n++
	delete(t.calendars[t.account], id)
	return nil
}

func (s identityStore) Get(ctx context.Context, _ jmap.ID, ids []jmap.ID, _ []string) ([]ParticipantIdentity, jmap.State, error) {
	name := jmap.UserFrom(ctx).Name
	return []ParticipantIdentity{
		{ID: "i0", CalendarAddress: "mailto:other-" + name + "@example.com"},
		{ID: "i1", Name: name, CalendarAddress: "mailto:" + name + "@example.com", IsDefault: true},
	}, "1", nil
}
func (s identityStore) Changes(context.Context, jmap.ID, jmap.State, int) (jmap.Changes, error) {
	return jmap.Changes{}, jmap.ErrCannotCalculateChanges
}

func (s eventStore) state() jmap.State { return jmap.State(fmt.Sprint(len(s.log))) }

func (s eventStore) load(ctx context.Context, account, id jmap.ID) (*Event, bool) {
	e, ok := s.events[account][id]
	if !ok {
		return nil, false
	}
	out, err := e.clone()
	if err != nil {
		panic(err)
	}
	out.AddPersonal(s.personal[jmap.UserFrom(ctx).Name+string(id)])
	return out, true
}

func (s eventStore) Get(ctx context.Context, account jmap.ID, ids []jmap.ID, _ []string) (out []Event, _ jmap.State, _ error) {
	if ids == nil {
		ids = sorted(s.events[account])
	}
	for _, id := range ids {
		if e, ok := s.load(ctx, account, id); ok {
			out = append(out, *e)
		}
	}
	return out, s.state(), nil
}

func (s eventStore) Changes(_ context.Context, account jmap.ID, since jmap.State, _ int) (jmap.Changes, error) {
	out := jmap.Changes{New: s.state()}
	var from int
	fmt.Sscan(string(since), &from)
	for _, id := range slices.Compact(slices.Sorted(slices.Values(s.log[from:]))) {
		if _, ok := s.events[account][jmap.ID(id)]; ok {
			out.Updated = append(out.Updated, jmap.ID(id))
		} else {
			out.Destroyed = append(out.Destroyed, jmap.ID(id))
		}
	}
	return out, nil
}

func (s eventStore) save(ctx context.Context, account jmap.ID, e *Event) {
	s.sent = SendMessages(ctx)
	row, _ := e.clone()
	s.personal[jmap.UserFrom(ctx).Name+string(e.ID)] = row.TakePersonal()
	s.events[account][e.ID] = *row
	s.log = append(s.log, string(e.ID))
}

func (t storeTx) State() (jmap.State, error) { return t.state(), nil }
func (t storeTx) Create(e *Event) error {
	t.n++
	e.ID = jmap.ID(fmt.Sprint("e", t.n))
	t.save(t.ctx, t.account, e)
	return nil
}
func (t storeTx) Update(id jmap.ID, change func(*Event) error) error {
	e, ok := t.load(t.ctx, t.account, id)
	if !ok {
		return jmap.ErrNotFound
	}
	if err := change(e); err != nil {
		return err
	}
	t.save(t.ctx, t.account, e)
	return nil
}
func (t storeTx) Destroy(id jmap.ID) error {
	if _, ok := t.events[t.account][id]; !ok {
		return jmap.ErrNotFound
	}
	delete(t.events[t.account], id)
	t.log = append(t.log, string(id))
	return nil
}
func (t storeTx) SameUID(uid string) (out []Event, _ error) {
	for _, id := range sorted(t.events[t.account]) {
		if e := t.events[t.account][id]; e.UID == uid {
			out = append(out, e)
		}
	}
	return out, nil
}

func (s inOne) Write(ctx context.Context, account jmap.ID, fn func(jmap.Tx[Event]) error) error {
	before, personal, log := maps.Clone(s.events[account]), maps.Clone(s.personal), slices.Clone(s.log)
	err := fn(storeTx{s.eventStore, ctx, account})
	if err != nil {
		s.events[account], s.personal, s.log = before, personal, log
	}
	return err
}

func (s apart) State(ctx context.Context, account jmap.ID) (jmap.State, error) { return s.state(), nil }
func (s apart) Create(ctx context.Context, account jmap.ID, e *Event) error {
	return storeTx{s.eventStore, ctx, account}.Create(e)
}
func (s apart) Update(ctx context.Context, account, id jmap.ID, change func(*Event) error) error {
	return storeTx{s.eventStore, ctx, account}.Update(id, change)
}
func (s apart) Destroy(ctx context.Context, account, id jmap.ID) error {
	return storeTx{s.eventStore, ctx, account}.Destroy(id)
}
func (s apart) SameUID(ctx context.Context, account jmap.ID, uid string) ([]Event, error) {
	return storeTx{s.eventStore, ctx, account}.SameUID(uid)
}

func (s fileStore) Upload(_ context.Context, account jmap.ID, _ string, r io.Reader) (jmap.ID, error) {
	raw, err := io.ReadAll(r)
	s.n++
	id := fmt.Sprint("f", s.n)
	s.files[string(account)+id] = string(raw)
	return jmap.ID(id), err
}
func (s fileStore) Download(_ context.Context, account, id jmap.ID) (io.ReadCloser, error) {
	text, ok := s.files[string(account)+string(id)]
	if !ok {
		return nil, jmap.ErrNotFound
	}
	return io.NopCloser(strings.NewReader(text)), nil
}

func (s noteStore) Get(_ context.Context, _ jmap.ID, ids []jmap.ID, _ []string) (out []EventNotification, _ jmap.State, _ error) {
	for _, n := range s.notes {
		if ids == nil || slices.Contains(ids, n.ID) {
			out = append(out, n)
		}
	}
	return out, "2", nil
}
func (s noteStore) Changes(context.Context, jmap.ID, jmap.State, int) (jmap.Changes, error) {
	out := jmap.Changes{New: "2"}
	for _, n := range s.notes {
		out.Created = append(out.Created, n.ID)
	}
	return out, nil
}
func (s noteStore) State(context.Context, jmap.ID) (jmap.State, error)        { return "2", nil }
func (s noteStore) Create(context.Context, jmap.ID, *EventNotification) error { panic("created") }
func (s noteStore) Update(context.Context, jmap.ID, jmap.ID, func(*EventNotification) error) error {
	panic("updated")
}
func (s noteStore) Destroy(_ context.Context, _, id jmap.ID) error {
	s.notes = slices.DeleteFunc(s.notes, func(n EventNotification) bool { return n.ID == id })
	return nil
}

// Find implements [Finder] for the storage with separate transactions.
func (s apart) Find(ctx context.Context, account jmap.ID, after, before time.Time) ([]Event, jmap.State, error) {
	s.asked = after.Format(time.DateOnly) + " " + before.Format(time.DateOnly)
	return s.Get(ctx, account, nil, nil)
}

// guest is what Bob may do in most tests: read, answer and have his own alerts.
var guest = Rights{MayReadItems: true, MayRSVP: true, MayUpdatePrivate: true}

type fixture struct {
	*testing.T
	*store
	srv *jmap.Server
}

func newFixture(t *testing.T, separate bool, limits Limits, change ...func(*Config, *jmap.Server)) fixture {
	zone := "Europe/Amsterdam"
	s := &store{
		events:   map[jmap.ID]map[jmap.ID]Event{"ann": {}, "bob": {}},
		personal: map[string]Personal{},
		calendars: map[jmap.ID]map[jmap.ID]Calendar{
			"ann": {"work": {ID: "work", Name: "Work", TimeZone: &zone, IncludeInAvailability: "all"}, "home": {ID: "home", Name: "Home", IncludeInAvailability: "all"}, "team": {ID: "team", Name: "Team", TimeZone: &zone, IncludeInAvailability: "all"}},
			"bob": {"bobs": {ID: "bobs", Name: "Bob", IncludeInAvailability: "all"}},
		},
		rights: map[jmap.ID]Rights{"work": guest, "team": {MayReadItems: true, MayWriteOwn: true, MayUpdatePrivate: true, MayRSVP: true}},
		files:  map[string]string{"annf": "text", "annsecond": "text"},
	}
	srv := &jmap.Server{URL: "http://example.com", Blobs: fileStore{s}, Authenticate: func(r *http.Request) (jmap.User, error) {
		name, _, _ := r.BasicAuth()
		u := jmap.User{Name: name, Accounts: []jmap.Account{{ID: "ann", Personal: name == "ann"}}}
		if name == "bob" {
			u.Accounts = append(u.Accounts, jmap.Account{ID: "bob", Personal: true})
		}
		return u, nil
	}}
	var events jmap.Reader[Event] = inOne{eventStore{s}}
	if separate {
		events = apart{eventStore{s}}
	}
	config := Config{Calendars: calendarStore{s}, Identities: identityStore{s}, Events: events, Notifications: noteStore{s}, Limits: limits, IsLocal: func(_ context.Context, account jmap.ID, e *Event) (bool, error) {
		for _, name := range []string{"ann", "bob"} {
			if account != "bob" || name == "bob" {
				if a := strings.ToLower(e.OrganizerCalendarAddress); a == "mailto:"+name+"@example.com" || a == "mailto:other-"+name+"@example.com" {
					return true, nil
				}
			}
		}
		return false, nil
	}}
	for _, f := range change {
		f(&config, srv)
	}
	Register(srv, config)
	return fixture{t, s, srv}
}

// call sends one method. The answer has to contain every text in want, and not
// those that start with "!".
func (f fixture) call(user, method, args string, want ...string) string {
	f.Helper()
	capability := Capability
	switch method {
	case "Principal/getAvailability":
		capability = AvailabilityCapability
	case "CalendarEvent/parse":
		capability = ParseCapability
	}
	body := fmt.Sprintf(`{"using": ["urn:ietf:params:jmap:core", %q], "methodCalls": [[%q, {"accountId": "ann", %s}, "0"]]}`, capability, method, args)
	if strings.Contains(args, `"accountId"`) {
		body = strings.Replace(body, `"accountId": "ann", `, "", 1)
	}
	r := httptest.NewRequest("POST", "/jmap/api", strings.NewReader(body))
	r.SetBasicAuth(user, "")
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	f.srv.ServeHTTP(w, r)
	got := w.Body.String()
	for _, text := range want {
		if text, not := strings.CutPrefix(text, "!"); strings.Contains(got, text) == not {
			f.Errorf("%s of %s with %s\n got %s\nwant %v %s", method, user, args, got, !not, text)
		}
	}
	return got
}

func (f fixture) set(user, args string, want ...string) string {
	f.Helper()
	return f.call(user, "CalendarEvent/set", args, want...)
}

func (f fixture) get(user, id, props string, want ...string) string {
	f.Helper()
	return f.call(user, "CalendarEvent/get", fmt.Sprintf(`"ids": [%q], "properties": %s`, id, props), want...)
}

// put stores an event of Ann and returns its ID.
func (f fixture) put(members string) string {
	f.Helper()
	if got := f.set("ann", `"create": {"x": {`+members+`}}`); !strings.Contains(got, `"created":{"x"`) {
		f.Fatal(got)
	}
	return fmt.Sprint("e", f.n)
}

func (f fixture) both(name string, run func(fixture)) {
	for _, separate := range []bool{false, true} {
		f.Run(fmt.Sprint(name, separate), func(t *testing.T) { run(newFixture(t, separate, Limits{})) })
	}
}

func TestCalendars(t *testing.T) {
	f := newFixture(t, false, Limits{})
	f.call("bob", "Calendar/get", `"ids": null`, `"id":"work"`, `"id":"team"`, `!"id":"home"`, `"defaultAlertsWithTime":null`, `"mayRSVP":true`)
	alert := `{"trigger": {"@type": "OffsetTrigger", "offset": "-PT5M"}}`
	f.call("ann", "Calendar/set", `"create": {"a": {"name": "New", "color": "red", "defaultAlertsWithTime": {"a1": `+alert+`}}}`, `"created":{"a"`, `"includeInAvailability":"all"`)
	for sent, bad := range map[string]string{
		`"name": ""`: "name", `"name": "a\nb"`: "name", `"name": "x", "color": "reddish"`: "color", `"name": "x", "sortOrder": -1`: "sortOrder",
		`"name": "x", "includeInAvailability": "some"`: "includeInAvailability", `"name": "x", "timeZone": "no zone"`: "timeZone", `"name": "x", "isDefault": true`: "isDefault",
		`"name": "x", "defaultAlertsWithTime": {"a1": ` + alert + `}`:                                                            "defaultAlertsWithTime",
		`"name": "x", "defaultAlertsWithTime": {"n": ` + alert + `}, "defaultAlertsWithoutTime": {"n": ` + alert + `}`:           "defaultAlertsWithoutTime",
		`"name": "x", "defaultAlertsWithTime": {"n": {"trigger": {"@type": "AbsoluteTrigger", "when": "2026-01-01T00:00:00Z"}}}`: "defaultAlertsWithTime",
	} {
		f.call("ann", "Calendar/set", `"create": {"a": {`+sent+`}}`, `"properties":["`+bad+`"]`)
	}
	f.call("bob", "Calendar/set", `"update": {"work": {"shareWith": {"p1": {"mayReadItems": true}}}}`, `"notUpdated":{"work":{"type":"forbidden"`)
	f.put(`"calendarIds": {"home": true}, "start": "2026-01-05T09:00:00"`)
	f.call("ann", "Calendar/set", `"destroy": ["home"]`, `"calendarHasEvent"`)
	f.call("ann", "Calendar/set", `"destroy": ["home"], "onDestroyRemoveEvents": true`, `"destroyed":["home"]`)
	f.call("ann", "ParticipantIdentity/get", `"ids": null`, "mailto:ann@example.com")
	f.call("ann", "ParticipantIdentity/set", `"create": {}`, "unknownMethod")

	r := httptest.NewRequest("GET", "/.well-known/jmap", nil)
	r.SetBasicAuth("ann", "")
	w := httptest.NewRecorder()
	f.srv.ServeHTTP(w, r)
	for _, want := range []string{`"minDateTime":"1900-01-01T00:00:00Z"`, `"maxCalendarsPerEvent":null`, `"mayCreateCalendar":true`} {
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("the session has no %s: %s", want, w.Body)
		}
	}
}

func TestEvents(t *testing.T) {
	fixture{T: t}.both("", func(f fixture) {
		id := f.put(`"calendarIds": {"work": true}, "title": "Meeting", "start": "2026-01-05T09:00:00", "timeZone": "Europe/Amsterdam", "duration": "PT1H",
			"sequence": 4, "updated": "2020-01-01T00:00:00Z", "created": "2199-01-01T00:00:00Z", "locale": null, "iCalendar": {"x": 1},
			"participants": {"a": {"calendarAddress": "mailto:Ann@Example.com", "isOwner": true}, "c": {"calendarAddress": "mailto:carl@example.com"}}`)
		all := f.get("ann", id, "null", `"organizerCalendarAddress":"mailto:Ann@Example.com"`, `"isOrigin":true`, `"isDraft":false`, `"useDefaultAlerts":false`, `"@type":"Event"`,
			`"version":"2.0"`, `"uid":"`, `"sequence":4`, "!2199", "!2020-01-01", "!utcStart", "!iCalendar")
		if strings.Contains(all, `"created":""`) {
			f.Error("no date of creation")
		}
		f.get("ann", id, `["iCalendar", "utcStart", "utcEnd"]`, `"iCalendar":{"x":1}`, `"utcStart":"2026-01-05T08:00:00Z"`, `"utcEnd":"2026-01-05T09:00:00Z"`)
		f.get("ann", id, `["utcStart", "recurrenceOverrides"]`, "invalidArguments")
		f.call("ann", "CalendarEvent/get", `"ids": [], "timeZone": "Nowhere/City"`, "invalidArguments")

		// The sequence only counts what matters to everyone.
		update := func(patch string, want ...string) {
			f.Helper()
			f.set("ann", fmt.Sprintf(`"update": {%q: {%s}}`, id, patch), want...)
		}
		update(`"color": "red", "alerts": {"a": {"trigger": {"offset": "PT0S"}}}`, `"updated":{"`+id, `!"sequence"`)
		update(`"calendarIds/home": true`, `"updated":{"`+id, `!"sequence"`)
		update(`"title": "Other"`, `"sequence":5`)
		update(`"title": "More", "sequence": 9`, `"updated":{"`+id, `!"sequence":`)
		update(`"title": "Less", "sequence": 2`, `"sequence":10`)
		update(`"isDraft": true`, `"properties":["isDraft"]`)
		update(`"method": "request"`, `"properties":["method"]`)
		update(`"isOrigin": false`, `"properties":["isOrigin"]`)
		update(`"calendarIds": {}`, `"properties":["calendarIds"]`)
		update(`"calendarIds": {"none": true}`, `"properties":["calendarIds"]`)
		update(`"start": "2300-01-01T00:00:00"`, `"properties":["duration","start"]`)
		update(`"participants": null`, `"organizerCalendarAddress":null`)

		// Times in UTC.
		update(`"utcStart": "2026-07-01T10:00:00Z", "utcEnd": "2026-07-01T12:30:00Z"`, `"updated":{"`+id, `"start":"2026-07-01T12:00:00"`, `"duration":"PT2H30M"`, `!"utcStart"`)
		update(`"utcStart": "2026-07-01T10:00:00Z", "start": "2026-07-01T10:00:00"`, `"properties":["start","utcStart"]`)
		update(`"utcEnd": "2020-07-01T10:00:00Z"`, `"properties":["utcEnd"]`)
		f.set("ann", `"create": {"y": {"calendarIds": {"work": true}, "utcStart": "2026-07-01T10:00:00Z"}}`, `"timeZone":"Europe/Amsterdam"`, `"start":"2026-07-01T12:00:00"`)
		f.set("ann", `"create": {"y": {"calendarIds": {"work": true, "home": true}, "utcStart": "2026-07-01T10:00:00Z"}}`, `"timeZone":"Etc/UTC"`)

		// An invitation from elsewhere.
		in := f.put(`"calendarIds": {"work": true}, "uid": "in", "start": "2026-01-05T09:00:00", "updated": "2020-01-01T00:00:00Z", "organizerCalendarAddress": "mailto:carl@example.com",
			"participants": {"a": {"calendarAddress": "mailto:ann@example.com"}, "c": {"calendarAddress": "mailto:carl@example.com", "isOwner": true}}`)
		f.set("ann", fmt.Sprintf(`"sendSchedulingMessages": true, "update": {%q: {"participants/a/participationStatus": "accepted"}}`, in), `"updated":{"`+in, `!"sequence"`)
		if !f.sent {
			f.Error("the storage did not hear about the messages")
		}
		f.get("ann", in, "null", `"isOrigin":false`, `"updated":"2020-01-01T00:00:00Z"`, `!"sequence"`)

		// Events with the same UID.
		f.set("ann", `"create": {"y": {"calendarIds": {"work": true}, "uid": "in", "start": "2026-01-05T09:00:00"}}`, `"An event with this uid exists already."`, `"alreadyExists"`, `"existingId":"`+in+`"`)
		f.set("ann", `"destroy": ["`+in+`"], "create": {"y": {"calendarIds": {"work": true}, "uid": "in", "recurrenceId": "2026-01-05T09:00:00", "start": "2026-01-05T09:00:00"},
			"z": {"calendarIds": {"work": true}, "uid": "in", "recurrenceId": "2026-01-06T09:00:00", "start": "2026-01-06T09:00:00"}}`, `"created":{"y"`, `"z":{`, `!"notCreated":{`)
		one, two := fmt.Sprint("e", f.n-1), fmt.Sprint("e", f.n)
		f.set("ann", `"update": {"`+one+`": {"privacy": "secret"}}`, `"properties":["privacy"]`)
		f.set("ann", `"update": {"`+one+`": {"privacy": "secret"}, "`+two+`": {"privacy": "secret"}}`, `!notUpdated":{`)

		// Attachments.
		f.set("ann", fmt.Sprintf(`"update": {%q: {"links": {"l": {"blobId": "nope"}}}}`, id), `"properties":["links"]`)
		f.set("ann", fmt.Sprintf(`"update": {%q: {"links": {"l": {"blobId": "f"}}}}`, id), `"updated":{"`+id)
		delete(f.files, "annf")
		f.set("ann", fmt.Sprintf(`"update": {%q: {"title": "Still"}}`, id), `"updated":{"`+id) // it was there before
	})
}

func TestDates(t *testing.T) {
	fixture{T: t}.both("", func(f fixture) {
		id := f.put(`"calendarIds": {"work": true}, "title": "Weekly", "start": "2026-01-05T09:00:00", "timeZone": "Europe/Amsterdam", "duration": "PT1H", "recurrenceRule": {"frequency": "weekly"},
			"recurrenceOverrides": {"2026-01-07T09:00:00": {"title": "Extra"}, "2026-01-19T09:00:00": {"title": "Third", "locations": {"l": {"name": "Here"}}}}`)
		on := func(day string) string { return id + "_202601" + day + "T090000" }
		f.get("ann", on("12"), `["title", "start", "baseEventId", "recurrenceId", "recurrenceRule", "utcStart"]`, `"title":"Weekly"`, `"baseEventId":"`+id+`"`, `"recurrenceId":"2026-01-12T09:00:00"`,
			`"start":"2026-01-12T09:00:00"`, `"utcStart":"2026-01-12T08:00:00Z"`, `!"frequency"`)
		f.get("ann", on("19"), "null", `"title":"Third"`, `"Here"`)
		f.get("ann", on("13"), "null", `"notFound":["`+on("13"))

		update := func(day, patch string, want ...string) {
			f.Helper()
			f.set("ann", fmt.Sprintf(`"update": {%q: {%s}}`, on(day), patch), want...)
		}
		overrides := func(want string) {
			f.Helper()
			e := f.events["ann"][jmap.ID(id)]
			raw, _ := json.Marshal(e.RecurrenceOverrides, json.Deterministic(true))
			if string(raw) != want {
				f.Errorf("the overrides are\n %s, want\n %s", raw, want)
			}
		}
		update("12", `"title": "Second", "utcStart": "2026-01-12T10:00:00Z"`, `"updated":{"`+on("12"), `"start":"2026-01-12T11:00:00"`, `"sequence":1`)
		update("19", `"locations/l/name": "There"`, `"updated":{"`+on("19"))
		overrides(`{"2026-01-07T09:00:00":{"title":"Extra"},"2026-01-12T09:00:00":{"start":"2026-01-12T11:00:00","title":"Second"},"2026-01-19T09:00:00":{"locations":{"l":{"name":"There"}},"title":"Third"}}`)
		update("12", `"title": "Weekly", "start": "2026-01-12T09:00:00"`, `"updated":{"`+on("12"))
		update("07", `"title": "Weekly"`, `"updated":{"`+on("07")) // it stays, because the rule does not have it
		overrides(`{"2026-01-07T09:00:00":{},"2026-01-19T09:00:00":{"locations":{"l":{"name":"There"}},"title":"Third"}}`)
		update("12", `"calendarIds": {"home": true}`, `"properties":["calendarIds"]`)
		update("12", `"recurrenceRule": {"frequency": "daily"}`, `"properties":["recurrenceRule"]`)
		update("12", `"start": "soon"`, `"properties":["recurrenceOverrides"]`)

		f.set("ann", fmt.Sprintf(`"destroy": [%q, %q, %q]`, on("07"), on("12"), on("13")), `"destroyed":["`+on("07")+`","`+on("12")+`"]`, `"notDestroyed":{"`+on("13")+`":{"type":"notFound"`)
		overrides(`{"2026-01-12T09:00:00":{"excluded":true},"2026-01-19T09:00:00":{"locations":{"l":{"name":"There"}},"title":"Third"}}`)
		f.get("ann", on("12"), "null", "notFound\":[\"")

		// Only some of the dates that differ.
		f.call("ann", "CalendarEvent/get", `"ids": ["`+id+`"], "recurrenceOverridesAfter": "2026-01-12T08:00:01Z"`, `2026-01-19`, `!2026-01-12`)
		f.call("ann", "CalendarEvent/get", `"ids": ["`+id+`"], "recurrenceOverridesBefore": "2026-01-19T08:00:00Z"`, `2026-01-12`, `!2026-01-19`)
		f.call("ann", "CalendarEvent/get", `"ids": ["`+id+`"], "recurrenceOverridesBefore": "soon"`, `invalidArguments`)
		f.set("ann", `"destroy": ["`+id+`"]`, `"destroyed":["`+id)
	})
}

func TestPrivacy(t *testing.T) {
	fixture{T: t}.both("", func(f fixture) {
		start := `"calendarIds": {"work": true}, "start": "2026-01-05T09:00:00", "duration": "PT1H", "title": "Doctor", "color": "red", "example.com:x": 1, `
		home := f.put(`"calendarIds": {"home": true}, "start": "2026-01-05T09:00:00", "title": "Home"`)
		secret := f.put(start + `"uid": "s", "privacy": "secret"`)
		private := f.put(start + `"privacy": "private", "recurrenceRule": {"frequency": "daily"}, "recurrenceOverrides": {"2026-01-06T09:00:00": {"title": "Dentist", "start": "2026-01-06T10:00:00"}}`)
		strange := f.put(start + `"privacy": "example.com:some"`)
		f.get("ann", secret, "null", "Doctor")
		f.get("bob", secret, "null", `"notFound":["`+secret)
		f.get("bob", home, "null", `"notFound":["`+home)
		f.get("bob", private, "null", `"start":"2026-01-05T09:00:00"`, `"duration":"PT1H"`, `{"start":"2026-01-06T10:00:00"}`, "!Doctor", "!Dentist", "!red", "!example.com:x")
		f.get("bob", private+"_20260106T090000", "null", `"start":"2026-01-06T10:00:00"`, "!Dentist", "!Doctor")
		f.get("bob", strange, "null", "!Doctor", `"id"`)
		f.call("bob", "CalendarEvent/get", `"ids": null`, "!Doctor", "!Home")

		f.set("bob", `"update": {"`+private+`": {"color": "blue"}, "`+secret+`": {"color": "blue"}}, "destroy": ["`+home+`"]`,
			`"`+private+`":{"type":"forbidden"`, `"`+secret+`":{"type":"notFound"`, `"`+home+`":{"type":"notFound"`)
		f.set("bob", `"create": {"x": {"calendarIds": {"team": true}, "start": "2026-01-05T09:00:00", "privacy": "private"}}`, `"properties":["privacy"]`)
		f.set("bob", `"create": {"x": {"calendarIds": {"team": true}, "start": "2026-01-05T09:00:00", "uid": "s"}}`, `"type":"forbidden"`, "!"+secret)

		// Something that becomes secret is gone.
		open := f.put(start + `"uid": "open"`)
		since := len(f.log)
		f.put(start + `"privacy": "secret"`)
		f.set("ann", `"update": {"`+open+`": {"privacy": "secret"}}`, `"updated"`)
		f.call("bob", "CalendarEvent/changes", fmt.Sprintf(`"sinceState": "%d"`, since), `"updated":[]`, open)
		f.call("ann", "CalendarEvent/changes", fmt.Sprintf(`"sinceState": "%d"`, since), `"destroyed":[]`, open)

		copyTo := func(id string, want ...string) {
			f.Helper()
			f.call("bob", "CalendarEvent/copy", `"fromAccountId": "ann", "accountId": "bob", "create": {"k": {"id": "`+id+`", "calendarIds": {"bobs": true}}}`, want...)
		}
		copyTo(private, `"type":"forbidden"`)
		copyTo(secret, `"type":"notFound"`)
		file := f.put(start + `"uid": "file", "links": {"l": {"blobId": "f"}}, "recurrenceOverrides": {"2026-01-07T09:00:00": {"links/l/blobId": "second"}}`)
		copyTo(file, `"created":{"k"`)
		if n := len(f.files); n != 4 {
			f.Errorf("there are %d files, want 4", n)
		}
		copyTo(file, `"alreadyExists"`, `"existingId"`)
		f.call("bob", "CalendarEvent/copy", `"fromAccountId": "bob", "accountId": "ann", "create": {"k": {"id": "`+fmt.Sprint("e", f.n)+`", "uid": "new", "calendarIds": {"team": true}, "privacy": "private", "links": null, "recurrenceOverrides": null}}`, `"notCreated":{"k"`)
	})
}

// The calendars of an account can belong to several people, and then only storage
// knows who may see what, and where the answers go.
func TestStorageDecides(t *testing.T) {
	for _, separate := range []bool{false, true} {
		f := newFixture(t, separate, Limits{}, func(c *Config, _ *jmap.Server) {
			c.HidesPrivate = true
			c.IsLocal = func(_ context.Context, _ jmap.ID, e *Event) (bool, error) {
				return e.CalendarIDs["team"] == (e.OrganizerCalendarAddress == "mailto:other-bob@example.com"), nil
			}
		})
		start := `"start": "2026-01-05T09:00:00", "duration": "PT1H", "title": "Doctor", `
		for _, privacy := range []string{"private", "secret"} {
			f.get("bob", f.put(start+`"calendarIds": {"team": true}, "privacy": "`+privacy+`"`), "null", "Doctor", `"isOrigin":true`)
		}
		f.get("bob", f.put(start+`"calendarIds": {"team": true}, "organizerCalendarAddress": "mailto:bob@example.com", "participants": {"b": {"calendarAddress": "mailto:bob@example.com"}}`), "null", `"isOrigin":false`)
		f.set("bob", `"create": {"x": {`+start+`"calendarIds": {"team": true}, "privacy": "private", "participants": {"c": {"calendarAddress": "mailto:cat@example.net"}}}}`,
			`"organizerCalendarAddress":"mailto:other-bob@example.com"`, `"isOrigin":true`)
		f.set("ann", `"create": {"x": {`+start+`"calendarIds": {"work": true}, "participants": {"c": {"calendarAddress": "mailto:cat@example.net"}}}}`,
			`"organizerCalendarAddress":"mailto:ann@example.com"`)
	}
}

func TestRights(t *testing.T) {
	fixture{T: t}.both("", func(f fixture) {
		people := `"participants": {"a": {"calendarAddress": "mailto:ann@example.com", "isOwner": true}, "b": {"calendarAddress": "mailto:bob@example.com"}, "c": {"calendarAddress": "mailto:carl@example.com"}}`
		id := f.put(`"calendarIds": {"work": true}, "title": "Weekly", "start": "2026-01-05T09:00:00", "color": "red", "alerts": {"x": {"trigger": {"offset": "PT0S"}}}, "recurrenceRule": {"frequency": "weekly"}, ` + people)
		yes, no := `"updated":{"`+id, `"type":"forbidden"`
		update := func(patch string, want ...string) {
			f.Helper()
			f.set("bob", fmt.Sprintf(`"update": {%q: {%s}}`, id, patch), want...)
		}
		f.get("bob", id, "null", "!red", "!alerts")
		update(`"color": "blue", "alerts": {"y": {"trigger": {"offset": "PT0S"}}}`, yes)
		f.get("ann", id, "null", "red", `"x":`, `!"y":`)
		f.get("bob", id, "null", "blue", `"y":`, `!"x":`)
		for _, patch := range []string{`"title": "Mine"`, `"participants/c": null`, `"participants/c/participationStatus": "accepted"`, `"participants/b/isOwner": true`, `"participants/b/name": "Bob"`, `"recurrenceRule": null`,
			`"participants/d": {"calendarAddress": "mailto:dan@example.com"}`, `"calendarIds": {"team": true}`, `"recurrenceOverrides": {"2026-01-12T09:00:00": {"excluded": true}}`,
			`"recurrenceOverrides": {"2026-01-12T09:00:00": {"title": "Mine"}}`, `"recurrenceOverrides": {"2026-01-13T09:00:00": {"color": "red"}}`, `"recurrenceOverrides": {"2026-01-12T09:00:00": {"participants/c": null}}`} {
			update(patch, no)
		}
		update(`"participants/b/participationStatus": "accepted"`, yes, `"sequence":1`)
		f.set("bob", `"destroy": ["`+id+`"]`, no)
		f.set("bob", `"destroy": ["`+id+`_20260112T090000"]`, no)
		one := fmt.Sprintf(`"update": {"%s_20260112T090000": `, id)
		f.set("bob", one+`{"participants/b/participationStatus": "declined", "color": "green"}}`, `"updated":{"`)
		f.set("bob", one+`{"participants/a/participationStatus": "declined"}}`, no)
		e := f.events["ann"][jmap.ID(id)]
		if raw, _ := json.Marshal(e.RecurrenceOverrides); string(raw) != `{"2026-01-12T09:00:00":{"participants/b/participationStatus":"declined"}}` {
			f.Errorf("the overrides are %s", raw)
		}
		f.get("bob", id+"_20260112T090000", "null", "green", "declined")
		f.get("ann", id+"_20260112T090000", "null", "red", "declined")
		update(`"recurrenceOverrides": null`, yes)
		f.get("ann", id, "null", "!declined")

		// It is also in a calendar that Bob cannot see.
		f.set("ann", `"update": {"`+id+`": {"calendarIds/home": true}}`, yes)
		update(`"color": "red"`, no)
		f.set("ann", `"update": {"`+id+`": {"calendarIds/home": null}}`, yes)

		// Without any right to change something.
		f.rights["work"] = Rights{MayReadItems: true}
		update(`"color": "red"`, no)
		update(`"participants/b/participationStatus": "declined"`, no)
		f.set("bob", `"create": {"x": {"calendarIds": {"work": true}, "start": "2026-01-05T09:00:00"}}`, no)

		// Only what is their own.
		mine := `"calendarIds": {"team": true}, "start": "2026-01-05T09:00:00"`
		f.set("bob", `"create": {"x": {`+mine+`, "participants": {"b": {"calendarAddress": "mailto:bob@example.com", "isOwner": true}}}, "y": {`+mine+`}, "z": {`+mine+`, "participants": {"a": {"calendarAddress": "mailto:ann@example.com", "isOwner": true}}}}`,
			`"x":{`, `"y":{`, `"notCreated":{"z":{"type":"forbidden"`)
		free := fmt.Sprint("e", f.n)
		f.set("bob", `"update": {"`+free+`": {"title": "Yes", "calendarIds": {"work": true}}}`, no)
		f.set("bob", `"update": {"`+free+`": {"title": "Yes", "participants": {"a": {"calendarAddress": "mailto:ann@example.com", "isOwner": true}}}}`, `"updated":{"`+free)
		f.set("bob", `"update": {"`+free+`": {"title": "No"}}`, no)
	})
}

func TestHiddenAttendees(t *testing.T) {
	fixture{T: t}.both("", func(f fixture) {
		id := f.put(`"calendarIds": {"work": true}, "start": "2026-01-05T09:00:00", "recurrenceRule": {"frequency": "daily"}, "hideAttendees": true, "mayInviteSelf": true, "mayInviteOthers": true,
			"participants": {"a": {"calendarAddress": "mailto:ann@example.com", "isOwner": true}, "c": {"calendarAddress": "mailto:carl@example.com"}},
			"recurrenceOverrides": {"2026-01-06T09:00:00": {"title": "T", "participants/c/participationStatus": "declined"}, "2026-01-07T09:00:00": {"participants/c/isOwner": true, "participants/a": null}, "2026-01-08T09:00:00": {"participants/c": null}}`)
		f.get("ann", id, "null", "carl")
		f.get("bob", id, `["participants", "recurrenceOverrides"]`, `"participants":{"a":`, `"2026-01-06T09:00:00":{"title":"T"}`, `"participants/c":{"`, `"participants/a":null`, `"2026-01-08T09:00:00":{}`)
		f.get("bob", id+"_20260106T090000", "null", "!carl")
		f.get("bob", id+"_20260107T090000", "null", "carl", "!mailto:ann@example.com\",\"isOwner")
		f.call("ann", "CalendarEvent/get", `"ids": ["`+id+`"], "reduceParticipants": true, "properties": ["participants"]`, "!carl", "ann@")

		people := func() map[jmap.ID]Participant { return f.events["ann"][jmap.ID(id)].Participants }
		update := func(patch string, want ...string) {
			f.Helper()
			f.set("bob", fmt.Sprintf(`"update": {%q: {%s}}`, id, patch), want...)
		}
		update(`"participants/d": {"calendarAddress": "mailto:dan@example.com"}`, "forbidden") // Bob is not in it yet
		update(`"participants/c": {"calendarAddress": "mailto:bob@example.com", "participationStatus": "accepted"}`, `"updated":{"`+id, "bob@example.com", "!carl")
		if p := people(); len(p) != 3 || p["c"].CalendarAddress != "mailto:carl@example.com" {
			f.Errorf("the participants are %v", p)
		}
		// Bob may not learn from the answer that Carl was there already.
		update(`"participants/k": {"calendarAddress": "mailto:CARL@example.com", "participationStatus": "accepted"}`, `"updated":{"`+id, "!CARL", "!carl")
		update(`"participants/d": {"calendarAddress": "mailto:dan@example.com"}`, `"updated":{"`+id, `"participants":{`, "!dan@")
		if p := people(); len(p) != 4 || p["c"].ParticipationStatus != "" {
			f.Errorf("the participants are %v", p)
		}
		f.set("bob", `"update": {"`+id+`_20260109T090000": {"participants/x": {"calendarAddress": "mailto:eve@example.com"}}}`, `"updated":{"`, "!eve@")
		f.get("ann", id+"_20260109T090000", "null", "eve@", "dan@", "carl@")
		f.get("ann", id, `["participants"]`, "!eve@")
		update(`"participants/z": {"calendarAddress": "mailto:zed@example.com", "isOwner": true}`, "forbidden")
	})
}

func TestLimits(t *testing.T) {
	f := newFixture(t, false, Limits{CalendarsPerEvent: 1, ParticipantsPerEvent: 2, EventSize: 1500, FixedCalendars: true})
	at := `"start": "2026-01-05T09:00:00", `
	for sent, want := range map[string]string{
		at + `"calendarIds": {"work": true, "home": true}`:                                                                                                                                `"properties":["calendarIds"]`,
		at + `"calendarIds": {"work": true}, "participants": {"a": {"name": "A"}, "b": {"name": "B"}, "c": {"name": "C"}}`:                                                                `"properties":["participants"]`,
		at + `"calendarIds": {"work": true}, "participants": {"a": {"name": "A"}, "b": {"name": "B"}}, "recurrenceOverrides": {"2026-02-05T09:00:00": {"participants/c": {"name": "C"}}}`: `"properties":["recurrenceOverrides"]`,
		at + `"calendarIds": {"work": true}, "description": "` + strings.Repeat("x", 1500) + `"`:                                                                                          `"type":"tooLarge"`,
		at + `"calendarIds": {"work": true}, "recurrenceRule": {"frequency": "daily", "until": "2300-01-01T00:00:00"}`:                                                                    `"properties":["recurrenceRule"]`,
		at + `"calendarIds": {"work": true}, "recurrenceOverrides": {"1800-02-05T09:00:00": {}}`:                                                                                          `"properties":["recurrenceOverrides"]`,
	} {
		f.set("ann", `"create": {"x": {`+sent+`}}`, want)
	}
	f.call("ann", "Calendar/set", `"create": {"x": {"name": "New"}}`, "forbidden")
}

// TestManyDates sends what would take minutes if every date was looked up apart.
func TestManyDates(t *testing.T) {
	f := newFixture(t, false, Limits{})
	var dates []string
	for i := range 3_000 {
		day := time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC).AddDate(0, 0, i)
		dates = append(dates, fmt.Sprintf(`"%s": {"color": "red"}`, LocalTimeOf(day)))
	}
	begin := time.Now()
	id := f.put(`"calendarIds": {"work": true}, "start": "2026-01-05T09:00:00", "recurrenceRule": {"frequency": "daily", "interval": 7, "byMonthDay": [30], "byMonth": ["2"]}, "recurrenceOverrides": {` + strings.Join(dates, ",") + `}`)
	f.set("ann", `"update": {"`+id+`": {"title": "x"}}`, `"updated":{"`+id)
	if d := time.Since(begin); d > 15*time.Second {
		t.Error("it took", d)
	}
	f.set("bob", `"update": {"`+id+`": {"recurrenceOverrides": {}}}`)
}

// Without the personal change this event does not repeat any more.
func TestPersonalOnStart(t *testing.T) {
	e := parse(t, `"start": "2026-01-05T09:00:00", "recurrenceOverrides": {"2026-01-05T09:00:00": {"color": "red"}}`)
	p := e.TakePersonal()
	if e.Repeats() {
		t.Error("left:", e.RecurrenceOverrides)
	}
	if e.AddPersonal(p); string(e.RecurrenceOverrides["2026-01-05T09:00:00"]["color"]) != `"red"` {
		t.Error("lost:", e.RecurrenceOverrides)
	}
}

func TestPersonal(t *testing.T) {
	e := parse(t, `"title": "x", "color": "red", "alerts": {"a": {"trigger": {"offset": "PT0S"}}}, "recurrenceRule": {"frequency": "daily", "count": 3},
		"recurrenceOverrides": {"2026-01-06T09:00:00": {"color": "blue"}, "2026-01-07T09:00:00": {"title": "y", "alerts/a/action": "email"}, "2026-02-01T09:00:00": {"color": "blue"}}`)
	before, _ := toMap(e)
	p := e.TakePersonal()
	if raw, _ := json.Marshal(e.RecurrenceOverrides, json.Deterministic(true)); string(raw) != `{"2026-01-07T09:00:00":{"title":"y"},"2026-02-01T09:00:00":{}}` || e.Color != "" || e.Alerts != nil {
		t.Errorf("left are %s %+v", raw, e)
	}
	e.AddPersonal(p)
	if after, _ := toMap(e); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Errorf("got %v\nwant %v", after, before)
	}
	// The owner makes the series shorter.
	two := int64(1)
	e.TakePersonal()
	e.RecurrenceRule.Count, e.RecurrenceOverrides = &two, nil
	if e.AddPersonal(p); len(e.RecurrenceOverrides) != 0 {
		t.Errorf("there are new dates: %v", e.RecurrenceOverrides)
	}
}

func TestIdentity(t *testing.T) {
	for address, want := range map[string]bool{"mailto:ann@example.com": true, "https://example.com/ann": true, "": false, "ann@example.com": false} {
		if err := checkIdentity(t.Context(), "", nil, &ParticipantIdentity{CalendarAddress: address}); (err == nil) != want {
			t.Errorf("%q: %v", address, err)
		}
	}
	for a, b := range map[string]string{"MAILTO:Ann@Example.com": "mailto:ann@example.com", "mailto:%61nn@example.com": "mailto:ann@example.com", "https://EXAMPLE.com/A": "https://example.com/A"} {
		if normal(a) != normal(b) {
			t.Errorf("%s is not %s", normal(a), normal(b))
		}
	}
	if normal("https://example.com/a") == normal("https://example.com/A") {
		t.Error("a path has capitals")
	}
}

func TestDateID(t *testing.T) {
	for id, want := range map[jmap.ID]string{"e1_20260105T090000": "e1 2026-01-05T09:00:00", "e1": "e1 ", "_20260105T090000": "_20260105T090000 ", "e_20261305T090000": "e_20261305T090000 ", "e_2026010xT090000": "e_2026010xT090000 ", "e_a_00010101T000000": "e_a 0001-01-01T00:00:00"} {
		base, date := splitID(id)
		if got := fmt.Sprint(base, " ", date); got != want {
			t.Errorf("%s: %q, want %q", id, got, want)
		}
		if date != "" && dateID(base, date) != id {
			t.Errorf("%s became %s", id, dateID(base, date))
		}
	}
}
