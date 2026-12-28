package calendars

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"
	"uuid"

	"github.com/dayvian-official/jmap"
	"github.com/dayvian-official/jmap/internal/jsobject"
	"github.com/dayvian-official/jmap/internal/storage"
)

// UIDTx is what the transaction of Events has more than [jmap.Tx].
type UIDTx interface {
	// SameUID returns the events of the account with this UID, as they are in
	// the transaction. There is more than one if someone is only invited to
	// some dates of a series. Storage that has its own rule for this, such as one
	// for each calendar, returns nothing and refuses the event itself, with
	// [ErrDuplicate].
	SameUID(uid string) ([]Event, error)
}

// UIDStore is [UIDTx] for a store that is [jmap.Separate].
type UIDStore interface {
	SameUID(ctx context.Context, account jmap.ID, uid string) ([]Event, error)
}

// events returns the store as clients may use it.
func (m *server) events() jmap.Reader[Event] {
	v := view{m, m.Events}
	w, isWriter := m.Events.(jmap.Writer[Event])
	s, isSeparate := m.Events.(jmap.Separate[Event])
	switch {
	case isWriter && isSeparate:
		panic("calendars: Events implements both jmap.Writer and jmap.Separate")
	case isWriter:
		return writer{v, w}
	case isSeparate:
		if _, ok := s.(UIDStore); !ok {
			panic("calendars: Events must implement UIDStore")
		}
		return separate{v, s}
	}
	return v
}

type writer struct {
	view
	w jmap.Writer[Event]
}

func (w writer) Write(ctx context.Context, account jmap.ID, fn func(jmap.Tx[Event]) error) error {
	a, err := w.m.access(ctx, account)
	if err != nil {
		return err
	}
	return w.w.Write(ctx, account, func(in jmap.Tx[Event]) error {
		uids, ok := in.(UIDTx)
		if !ok {
			return errors.New("calendars: the transaction of Events must implement UIDTx")
		}
		return fn(tx{in, ctx, a, uids.SameUID})
	})
}

type separate struct {
	view
	s jmap.Separate[Event]
}

// bound is a store that is separate as a transaction.
type bound struct {
	ctx     context.Context
	account jmap.ID
	s       jmap.Separate[Event]
}

func (b bound) State() (jmap.State, error) { return b.s.State(b.ctx, b.account) }
func (b bound) Create(e *Event) error      { return b.s.Create(b.ctx, b.account, e) }
func (b bound) Destroy(id jmap.ID) error   { return b.s.Destroy(b.ctx, b.account, id) }
func (b bound) SameUID(uid string) ([]Event, error) {
	return b.s.(UIDStore).SameUID(b.ctx, b.account, uid)
}
func (b bound) Update(id jmap.ID, change func(*Event) error) error {
	return b.s.Update(b.ctx, b.account, id, change)
}

func (s separate) tx(ctx context.Context, account jmap.ID) (tx, error) {
	a, err := s.m.access(ctx, account)
	b := bound{ctx, account, s.s}
	return tx{b, ctx, a, b.SameUID}, err
}

func (s separate) State(ctx context.Context, account jmap.ID) (jmap.State, error) {
	return s.s.State(ctx, account)
}

func (s separate) Create(ctx context.Context, account jmap.ID, e *Event) error {
	t, err := s.tx(ctx, account)
	if err != nil {
		return err
	}
	return t.Create(e)
}

func (s separate) Update(ctx context.Context, account, id jmap.ID, change func(*Event) error) error {
	t, err := s.tx(ctx, account)
	if err != nil {
		return err
	}
	return t.Update(id, change)
}

func (s separate) Destroy(ctx context.Context, account, id jmap.ID) error {
	t, err := s.tx(ctx, account)
	if err != nil {
		return err
	}
	return t.Destroy(id)
}

// tx checks what clients do with events.
type tx struct {
	jmap.Tx[Event]
	ctx     context.Context
	a       *access
	sameUID func(string) ([]Event, error)
}

func now() *jmap.UTCDate { return &jmap.UTCDate{Time: time.Now().UTC().Truncate(time.Second)} }

func (t tx) Create(e *Event) error {
	next, err := e.clone() // a repeated transaction starts from the same event
	if err != nil {
		return err
	}
	if next.Start != "" && next.UTCStart != nil {
		return jmap.Invalid("only one of these can be set", "start", "utcStart")
	}
	if next.Duration != "" && next.UTCEnd != nil {
		return jmap.Invalid("only one of these can be set", "duration", "utcEnd")
	}
	if err := t.a.useUTC(&Event{}, next); err != nil {
		return err
	}
	if err := t.a.mayMove(next, nil, next.CalendarIDs); err != nil {
		return err
	}
	if next.UID == "" {
		next.UID = uuid.NewV4().String()
	}
	if next.Created == nil {
		next.Created = now()
	}
	if err := t.finish(nil, next); err != nil {
		return err
	}
	if err := t.Tx.Create(next); err != nil {
		return err
	}
	return t.answer(e, next, "")
}

// answer puts the stored event in the variable that the client hears about.
func (t tx) answer(e, stored *Event, date LocalTime) error {
	utcStart, utcEnd := e.UTCStart, e.UTCEnd
	shown, err := t.a.show(stored)
	if err != nil {
		return err
	}
	if shown == nil { // they may write in this calendar, but not read
		*e = Event{ID: stored.ID}
		return nil
	}
	if date != "" {
		if shown, err = shown.dateEvent(date, t.a.work); err != nil {
			return err
		}
	}
	*e = *shown
	e.UTCStart, e.UTCEnd = utcStart, utcEnd
	return nil
}

func (t tx) Update(id jmap.ID, change func(*Event) error) error {
	base, date := splitID(id)
	var client, stored *Event
	err := t.Tx.Update(base, func(e *Event) error {
		stored = e
		before, err := e.clone()
		if err != nil {
			return err
		}
		shown, err := t.see(before)
		if err != nil {
			return err
		}
		after, err := shown.clone()
		if err != nil {
			return err
		}
		if date == "" {
			client = after
			if err := change(client); err != nil {
				return err
			}
			sent := *client
			after = &sent
			if err := t.a.useUTC(shown, after); err != nil {
				return err
			}
		} else {
			was, err := shown.dateEvent(date, t.a.work)
			if err != nil {
				return err
			}
			if client, err = was.clone(); err != nil {
				return err
			}
			if err := change(client); err != nil {
				return err
			}
			sent := *client
			if err := t.a.useUTC(was, &sent); err != nil {
				return err
			}
			if err := after.setDate(date, &sent, t.a.work); err != nil {
				return err
			}
		}
		next, err := t.a.merge(before, shown, after)
		if err != nil {
			return err
		}
		if err := t.finish(before, next); err != nil {
			return err
		}
		*e = *next
		return nil
	})
	if err != nil {
		return err
	}
	if client == nil {
		return errors.New("calendars: the store updated an event without calling change")
	}
	return t.answer(client, stored, date)
}

// see returns what the user sees of an event that they want to change.
func (t tx) see(e *Event) (*Event, error) {
	shown, err := t.a.show(e)
	if err != nil {
		return nil, err
	}
	if shown == nil {
		return nil, jmap.ErrNotFound
	}
	if !t.a.own && !isPublic(e) {
		return nil, jmap.ErrForbidden
	}
	return shown, nil
}

// errLook stops a change that only wanted to read the event.
var errLook = &jmap.Error{Type: "serverFail", Description: "nothing changed"}

func (t tx) Destroy(id jmap.ID) error {
	base, date := splitID(id)
	if date != "" {
		return t.exclude(base, date)
	}
	var refused error
	err := t.Tx.Update(id, func(e *Event) error {
		if _, refused = t.see(e); refused == nil && !t.a.in(e, t.a.mayWrite(e)) {
			refused = jmap.ErrForbidden
		}
		return errLook
	})
	if refused != nil {
		return refused
	}
	if err != nil && !errors.Is(err, errLook) {
		return err
	}
	return t.Tx.Destroy(id)
}

// exclude takes one date away from a series.
func (t tx) exclude(base jmap.ID, date LocalTime) error {
	return t.Tx.Update(base, func(e *Event) error {
		before, err := e.clone()
		if err != nil {
			return err
		}
		shown, err := t.see(before)
		if err != nil {
			return err
		}
		if !t.a.in(before, t.a.mayWrite(before)) {
			return jmap.ErrForbidden
		}
		next, err := shown.clone()
		if err != nil {
			return err
		}
		inRule, err := next.has(date, t.a.work)
		if err != nil {
			return err
		}
		patch, ok := next.RecurrenceOverrides[date]
		if !next.Repeats() || patch.excluded() || !ok && !inRule {
			return jmap.ErrNotFound
		}
		if next.RecurrenceOverrides == nil {
			next.RecurrenceOverrides = map[LocalTime]Patch{}
		}
		if inRule {
			next.RecurrenceOverrides[date] = Patch{"excluded": jsontext.Value("true")}
		} else {
			delete(next.RecurrenceOverrides, date)
		}
		if err := t.finish(before, next); err != nil {
			return err
		}
		*e = *next
		return nil
	})
}

// setDate changes the series so that one date of it becomes the given event.
func (e *Event) setDate(date LocalTime, one *Event, work *int) error {
	plain := *e
	plain.RecurrenceOverrides = maps.Clone(e.RecurrenceOverrides)
	delete(plain.RecurrenceOverrides, date)
	raw, err := plain.plain()
	if err != nil {
		return err
	}
	was, err := plain.instance(raw, date)
	if err != nil {
		return err
	}
	was.ID, was.BaseEventID = one.ID, one.BaseEventID
	patch, err := Diff(was, one)
	if err != nil {
		return err
	}
	if e.IsOrigin {
		delete(patch, "updated") // the server decides
	}
	if path := patch.forbidden(); path != "" {
		name, _, _ := strings.Cut(path, "/")
		return jmap.Invalid("one date of a series cannot change "+path, name)
	}
	inRule, err := e.has(date, work)
	if err != nil {
		return err
	}
	if e.RecurrenceOverrides == nil {
		e.RecurrenceOverrides = map[LocalTime]Patch{}
	}
	if len(patch) == 0 && inRule {
		delete(e.RecurrenceOverrides, date)
	} else {
		e.RecurrenceOverrides[date] = patch
	}
	return nil
}

// useUTC turns the times in UTC into those of the event.
func (a *access) useUTC(before, e *Event) error {
	if e.UTCStart != nil {
		if e.Start != before.Start {
			return jmap.Invalid("only one of these can be set", "start", "utcStart")
		}
		if e.TimeZone == "" {
			zones := map[string]bool{}
			for id := range e.CalendarIDs {
				name := ""
				if c := a.calendars[id]; c != nil && c.TimeZone != nil {
					name = *c.TimeZone
				}
				zones[name] = true
			}
			e.TimeZone = "Etc/UTC"
			if names := sorted(zones); len(names) == 1 && names[0] != "" {
				e.TimeZone = names[0]
			}
		}
		zone := Zone(e.TimeZone)
		if zone == nil {
			return jmap.Invalid("this server does not know the time zone", "timeZone")
		}
		e.Start = LocalTimeOf(e.UTCStart.In(zone))
	}
	if e.UTCEnd != nil {
		if e.Duration != before.Duration {
			return jmap.Invalid("only one of these can be set", "duration", "utcEnd")
		}
		start, _, err := e.Times(time.UTC)
		if err != nil {
			return err
		}
		if e.UTCEnd.Before(start) {
			return jmap.Invalid("the end is before the start", "utcEnd")
		}
		e.Duration = between(start, e.UTCEnd.Time)
	}
	e.UTCStart, e.UTCEnd = nil, nil
	return nil
}

// mayMove checks the calendars that an event goes to or leaves.
func (a *access) mayMove(e *Event, before, after jmap.Set[jmap.ID]) error {
	may := a.mayWrite(e)
	for id := range after {
		if before[id] {
			continue
		}
		c := a.calendars[id]
		if c == nil {
			return jmap.Invalid("there is no such calendar", "calendarIds")
		}
		if !may(c.MyRights) {
			return jmap.ErrForbidden
		}
	}
	for id := range before {
		if c := a.calendars[id]; !after[id] && (c == nil || !may(c.MyRights)) {
			return jmap.ErrForbidden
		}
	}
	return nil
}

// merge applies what the client changed in the event as they see it, if they may
// do that, and returns the new event.
func (a *access) merge(before, shown, after *Event) (*Event, error) {
	if err := a.mayMove(before, before.CalendarIDs, after.CalendarIDs); err != nil {
		return nil, err
	}
	if after.IsDraft && !before.IsDraft {
		return nil, jmap.Invalid("an event cannot become a draft", "isDraft")
	}
	if a.in(before, a.mayWrite(before)) {
		return after, nil // which has everything
	}
	was, err := toMap(shown)
	if err != nil {
		return nil, err
	}
	is, err := toMap(after)
	if err != nil {
		return nil, err
	}
	next, err := toMap(before)
	if err != nil {
		return nil, err
	}
	private := a.in(before, func(r Rights) bool { return r.MayUpdatePrivate })
	rsvp := a.in(before, func(r Rights) bool { return r.MayRSVP })
	people, dates := false, false
	names := maps.Clone(was)
	maps.Copy(names, is)
	for name := range names {
		if reflect.DeepEqual(was[name], is[name]) {
			continue
		}
		switch {
		case name == "calendarIds", isPersonal(name) && private, name == "updated" && private:
			if next[name] = is[name]; is[name] == nil {
				delete(next, name)
			}
		case name == "participants" && rsvp:
			people = true
		case name == "recurrenceOverrides" && (private || rsvp):
			dates = true
		default:
			return nil, jmap.ErrForbidden
		}
	}
	out, err := fromMap[Event](next)
	if err != nil {
		return nil, err
	}
	if people {
		if out.Participants, err = a.answers(before, shown.Participants, after.Participants, before.Participants); err != nil {
			return nil, err
		}
	}
	if dates {
		if err := a.mergeDates(before, shown, after, out, private, rsvp); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// mergeDates is merge for the dates that differ from their series.
func (a *access) mergeDates(before, shown, after, out *Event, private, rsvp bool) error {
	all := maps.Clone(shown.RecurrenceOverrides)
	if all == nil {
		all = map[LocalTime]Patch{}
	}
	maps.Copy(all, after.RecurrenceOverrides)
	raw, err := json.Marshal(before.Participants)
	if err != nil {
		return err
	}
	if len(raw)*len(all) > maxOverridden {
		return jmap.Invalid("it is too large", "recurrenceOverrides")
	}
	inRule, err := before.inRule(sorted(all), a.work) // they cannot change the rule
	if err != nil {
		return err
	}
	for _, date := range sorted(all) {
		was, had := shown.RecurrenceOverrides[date]
		is, has := after.RecurrenceOverrides[date]
		if had == has && maps.EqualFunc(was, is, same) {
			continue
		}
		// They cannot add dates or take them away.
		if was.excluded() || is.excluded() || (!had || !has) && !inRule[date] {
			return jmap.ErrForbidden
		}
		next := maps.Clone(out.RecurrenceOverrides[date])
		if next == nil {
			next = Patch{}
		}
		people := false
		paths := maps.Clone(was)
		if paths == nil {
			paths = Patch{}
		}
		maps.Copy(paths, is)
		for path := range paths {
			if same(was[path], is[path]) {
				continue
			}
			switch {
			case isPeople(path) && rsvp:
				people = true
			case isPersonal(path) && private:
				if next[path] = is[path]; is[path] == nil {
					delete(next, path)
				}
			default:
				return jmap.ErrForbidden
			}
		}
		if people {
			old, err := patchPeople(shown.Participants, was)
			if err != nil {
				return err
			}
			sent, err := patchPeople(after.Participants, is)
			if err != nil {
				return jmap.Invalid("the patch does not fit the event", "recurrenceOverrides")
			}
			real, err := patchPeople(out.Participants, next)
			if err != nil {
				return err
			}
			if real, err = a.answers(before, old, sent, real); err != nil {
				return err
			}
			if next, err = next.withPeople(out.Participants, real); err != nil {
				return err
			}
		}
		if out.RecurrenceOverrides == nil {
			out.RecurrenceOverrides = map[LocalTime]Patch{}
		}
		if out.RecurrenceOverrides[date] = next; len(next) == 0 && inRule[date] {
			delete(out.RecurrenceOverrides, date)
		}
	}
	return nil
}

func same(a, b jsontext.Value) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	x, y := a.Clone(), b.Clone()
	return x.Canonicalize() == nil && y.Canonicalize() == nil && string(x) == string(y)
}

// answers returns the participants after a change by someone who may only answer
// an invitation. was and is are as they see it, and all is everyone.
func (a *access) answers(e *Event, was, is, all map[jmap.ID]Participant) (map[jmap.ID]Participant, error) {
	out := maps.Clone(all)
	if out == nil {
		out = map[jmap.ID]Participant{}
	}
	in := false
	for id, p := range was {
		in = in || a.isMe(p)
		q, ok := is[id]
		if !ok {
			return nil, jmap.ErrForbidden
		}
		if reflect.DeepEqual(p, q) {
			continue
		}
		p.ParticipationStatus, p.ExpectReply, p.ScheduleSequence, p.ScheduleUpdated = q.ParticipationStatus, q.ExpectReply, q.ScheduleSequence, q.ScheduleUpdated
		if !a.isMe(p) || !reflect.DeepEqual(p, q) {
			return nil, jmap.ErrForbidden
		}
		out[id] = q
	}
	hidden := len(was) < len(all)
	for id, p := range is {
		if _, ok := was[id]; ok {
			continue
		}
		if p.IsOwner || !(e.MayInviteSelf && a.isMe(p) || e.MayInviteOthers && in) {
			return nil, jmap.ErrForbidden
		}
		if hidden {
			// They must not find out who else is there.
			there := false
			for _, q := range all {
				there = there || p.CalendarAddress != "" && normal(p.CalendarAddress) == normal(q.CalendarAddress)
			}
			if there {
				continue
			}
			if _, taken := all[id]; taken {
				id = jmap.ID(uuid.NewV4().String())
			}
		}
		out[id] = p
	}
	return out, nil
}

// content returns what counts as a change of the event for everyone.
func (e *Event) content(work *int) (map[string]any, error) {
	c := *e
	if _, err := c.takePersonal(work); err != nil {
		return nil, err
	}
	o, err := toMap(&c)
	for _, name := range []string{"calendarIds", "isDraft", "isOrigin", "updated", "sequence"} {
		delete(o, name)
	}
	return o, err
}

// finish fills in what the server decides, and checks the whole event. before is
// nil for a new one.
func (t tx) finish(before, e *Event) error {
	l := t.a.m.Limits
	if len(e.CalendarIDs) == 0 {
		return jmap.Invalid("an event is in at least one calendar", "calendarIds")
	}
	if l.CalendarsPerEvent > 0 && len(e.CalendarIDs) > l.CalendarsPerEvent {
		return jmap.Invalid("the event is in too many calendars", "calendarIds")
	}
	if e.Method != "" {
		return jmap.Invalid("it is only for a message about an event", "method")
	}
	if !t.a.own && !isPublic(e) {
		return jmap.Invalid("only events in calendars of your own can be private", "privacy")
	}
	if err := t.a.organize(before, e); err != nil {
		return err
	}
	var err error
	if e.IsOrigin, err = t.a.local(e); err != nil {
		return err
	}
	if e.IsOrigin {
		e.Updated = now()
		if before == nil && e.Created.After(e.Updated.Time) {
			e.Created = e.Updated
		}
	}
	if before != nil && e.IsOrigin && e.Sequence <= before.Sequence {
		was, err := before.content(t.a.work)
		if err != nil {
			return err
		}
		is, err := e.content(t.a.work)
		if err != nil {
			return err
		}
		if e.Sequence != before.Sequence || !reflect.DeepEqual(was, is) {
			e.Sequence = before.Sequence + 1
		}
	}
	if err := t.check(before, e); err != nil {
		return err
	}
	return t.unique(before, e)
}

// organize gives an event with participants an address for their answers.
func (a *access) organize(before, e *Event) error {
	addresses := func(e *Event) bool {
		for _, p := range e.Participants {
			if p.CalendarAddress != "" {
				return true
			}
		}
		return false
	}
	switch has := addresses(e); {
	case has && e.OrganizerCalendarAddress == "":
		for _, id := range sorted(e.Participants) {
			if p := e.Participants[id]; p.IsOwner && a.isMe(p) {
				e.OrganizerCalendarAddress = p.CalendarAddress
				return nil
			}
		}
		// The default one, or else one that gets the answers for these calendars.
		first := ""
		for _, one := range slices.SortedStableFunc(slices.Values(a.identities), func(x, y ParticipantIdentity) int { return btoi(y.IsDefault) - btoi(x.IsDefault) }) {
			first = cmp.Or(first, one.CalendarAddress)
			e.OrganizerCalendarAddress = one.CalendarAddress
			if ok, err := a.local(e); err != nil || ok {
				return err
			}
		}
		e.OrganizerCalendarAddress = first
	case !has && before != nil && addresses(before) && e.OrganizerCalendarAddress == before.OrganizerCalendarAddress:
		e.OrganizerCalendarAddress = "" // it is about nobody
	}
	return nil
}

func (t tx) check(before, e *Event) error {
	raw, err := json.Marshal(e)
	if err != nil {
		return err
	}
	if len(raw) > t.a.m.Limits.EventSize {
		return jmap.ErrTooLarge
	}
	found := problems(e)
	bad := func(property, text string) {
		found = append(found, jsobject.Problem{Property: property, Path: property, Text: text})
	}
	if most := t.a.m.Limits.ParticipantsPerEvent; len(e.Participants) > most {
		bad("participants", "has too many people")
	} else if len(found) == 0 { // which also says that this is not too much work
		for date, patch := range e.RecurrenceOverrides {
			if there, err := patchPeople(e.Participants, patch); err == nil && len(there) > most {
				bad("recurrenceOverrides", "has too many people on "+string(date))
			}
		}
	}
	if len(found) == 0 {
		found = append(found, t.a.outside(e)...)
	}
	if !jmap.IsCopy(t.ctx) { // prepareCopy looked at the files
		known := map[jmap.ID]bool{}
		if before != nil {
			o, err := toMap(before)
			if err != nil {
				return err
			}
			storage.EachFile(o, func(id jmap.ID) jmap.ID { known[id] = true; return id })
		}
		o, err := toMap(e)
		if err != nil {
			return err
		}
		for name, value := range o {
			storage.EachFile(map[string]any{name: value}, func(id jmap.ID) jmap.ID {
				if _, ok := storage.File(t.ctx, id); !ok && !known[id] {
					bad(name, "has a file that does not exist")
				}
				return id
			})
		}
	}
	if before != nil && len(found) > 0 {
		// An event from elsewhere can have mistakes. They must not stop someone
		// from changing the rest.
		old := append(problems(before), t.a.outside(before)...)
		found = slices.DeleteFunc(found, func(p jsobject.Problem) bool { return slices.Contains(old, p) })
	}
	return refuse(found)
}

// outside finds dates before the first or after the last one that the server
// accepts.
func (a *access) outside(e *Event) (found []jsobject.Problem) {
	first, last := a.m.Limits.First, a.m.Limits.Last
	test := func(property string, at time.Time) {
		if at.Before(first) || at.After(last) {
			found = append(found, jsobject.Problem{Property: property, Path: property, Text: "is too early or too late"})
		}
	}
	zone := cmp.Or(Zone(e.TimeZone), time.UTC)
	if start, end, err := e.Times(time.UTC); err == nil {
		test("start", start)
		test("duration", end)
	}
	if e.RecurrenceRule != nil && e.RecurrenceRule.Until != "" {
		test("recurrenceRule", e.RecurrenceRule.Until.In(zone))
	}
	if e.RecurrenceID != "" {
		test("recurrenceId", e.RecurrenceID.In(cmp.Or(Zone(e.RecurrenceIDTimeZone), time.UTC)))
	}
	for name, at := range map[string]*jmap.UTCDate{"created": e.Created, "updated": e.Updated} {
		if at != nil {
			test(name, at.Time)
		}
	}
	for date, patch := range e.RecurrenceOverrides {
		test("recurrenceOverrides", date.In(zone))
		if one, err := e.timesOf(date, patch); err == nil {
			if start, end, err := one.Times(time.UTC); err == nil {
				test("recurrenceOverrides", start)
				test("recurrenceOverrides", end)
			}
		}
	}
	return found
}

// withoutNulls leaves out what a client sends as null in a new event. The
// standard says that it is the same.
func withoutNulls(next jmap.Handler) jmap.Handler {
	return func(ctx context.Context, c *jmap.Call) (any, error) {
		var create map[jmap.ID]map[string]jsontext.Value
		if raw := c.Args["create"]; raw == nil || json.Unmarshal(raw, &create) != nil {
			return next(ctx, c) // which refuses what is wrong
		}
		for _, one := range create {
			maps.DeleteFunc(one, func(_ string, v jsontext.Value) bool { return v.Kind() == 'n' })
		}
		raw, err := json.Marshal(create, json.FormatNilMapAsNull(true))
		if err != nil {
			return nil, err
		}
		c.Args["create"] = raw
		return next(ctx, c)
	}
}

type privacyKey struct{}

// withPrivacy remembers which events get another privacy in this call, because
// all events with the same UID have to change together.
func withPrivacy(next jmap.Handler) jmap.Handler {
	return func(ctx context.Context, c *jmap.Call) (any, error) {
		var updates map[jmap.ID]struct {
			Privacy *jsontext.Value           `json:"privacy"`
			Other   map[string]jsontext.Value `json:",embed"`
		}
		if raw := c.Args["update"]; raw != nil && json.Unmarshal(raw, &updates) != nil {
			return next(ctx, c) // which refuses it
		}
		planned := map[jmap.ID]string{}
		for id, u := range updates {
			if u.Privacy != nil {
				value := ""
				_ = json.Unmarshal(*u.Privacy, &value)
				planned[id] = value
			}
		}
		return next(context.WithValue(ctx, privacyKey{}, planned), c)
	}
}

// unique checks the rules for events with the same UID.
func (t tx) unique(before, e *Event) error {
	level := func(s string) string { return cmp.Or(s, "public") }
	fresh := before == nil || before.UID != e.UID || before.RecurrenceID != e.RecurrenceID
	if !fresh && level(before.Privacy) == level(e.Privacy) {
		return nil
	}
	same, err := t.sameUID(e.UID)
	if err != nil {
		return err
	}
	planned, _ := t.ctx.Value(privacyKey{}).(map[jmap.ID]string)
	for i := range same {
		s := &same[i]
		if s.ID == e.ID && before != nil {
			continue
		}
		if fresh && (s.RecurrenceID == "" || e.RecurrenceID == "" || s.RecurrenceID == e.RecurrenceID) {
			shown, err := t.a.show(s)
			if err != nil {
				return err
			}
			if shown == nil {
				return jmap.ErrForbidden // without saying why
			}
			return ErrDuplicate(s.ID)
		}
		privacy, ok := planned[s.ID]
		if !ok {
			privacy = s.Privacy
		}
		if level(privacy) != level(e.Privacy) {
			return jmap.Invalid("another event with this UID has another privacy", "privacy")
		}
	}
	return nil
}

// ErrDuplicate refuses an event because the account has another one with the same
// UID. [Register] does this for everything that clients send.
func ErrDuplicate(existing jmap.ID) error {
	return &jmap.Error{Type: "alreadyExists", Description: "An event with this uid exists already.", Extra: map[string]any{"existingId": existing}}
}

// prepareCopy gives the other account its own files.
func (m *server) prepareCopy(ctx context.Context, c jmap.Copy[Event]) error {
	if !m.own(ctx, c.From) && !isPublic(c.Original) {
		return jmap.ErrForbidden
	}
	original := map[jmap.ID]bool{}
	o, err := toMap(c.Original)
	if err != nil {
		return err
	}
	storage.EachFile(o, func(id jmap.ID) jmap.ID { original[id] = true; return id })
	if o, err = toMap(c.New); err != nil {
		return err
	}
	copied := map[jmap.ID]jmap.ID{}
	var refused error
	for name, value := range o {
		storage.EachFile(map[string]any{name: value}, func(id jmap.ID) jmap.ID {
			made, ok := copied[id]
			if ok || refused != nil {
				return made
			}
			if original[id] {
				made, err = m.jmap.CopyBlob(ctx, c.From, c.To, id)
			} else {
				made = id
				_, err = storage.TypeOf(ctx, m.jmap, c.To, id)
			}
			if errors.Is(err, jmap.ErrNotFound) {
				refused = jmap.Invalid("a file of the event does not exist", name)
			} else if err != nil {
				refused = err
			}
			copied[id] = made
			return made
		})
	}
	if refused != nil || len(copied) == 0 {
		return refused
	}
	made, err := fromMap[Event](o)
	if err != nil {
		return err
	}
	*c.New = *made
	return nil
}
