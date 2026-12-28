package calendars

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dayvian-official/jmap"
	"github.com/dayvian-official/jmap/internal/jsobject"
	"github.com/dayvian-official/jmap/internal/storage"
	"github.com/dayvian-official/jmap/principals"
)

const (
	// Capability is the capability of JMAP for calendars.
	Capability = "urn:ietf:params:jmap:calendars"
	// AvailabilityCapability is for asking when a principal is busy.
	AvailabilityCapability = "urn:ietf:params:jmap:principals:availability"
	// ParseCapability is for reading iCalendar files.
	ParseCapability = "urn:ietf:params:jmap:calendars:parse"
)

// Config connects the server to your storage. Storage checks permissions
// itself, with [jmap.UserFrom], except for what the fields say.
type Config struct {
	// Calendars stores calendars. See [Calendar] for the rules. If it also
	// implements [jmap.Writer] or [jmap.Separate], clients can change them. If
	// the transaction implements [jmap.DefaultTx], they can choose the default
	// one.
	Calendars jmap.Reader[Calendar]

	// Identities stores who the user is in an account. See
	// [ParticipantIdentity]. Clients can change them in the same way as
	// calendars.
	Identities jmap.Reader[ParticipantIdentity]

	// Events stores the events. See [Event] and [Personal] for the rules. If it
	// also implements [jmap.Writer] or [jmap.Separate], clients can change
	// them. Then its transaction implements [UIDTx], or the store itself
	// [UIDStore].
	//
	// The package uses the rights of the calendars to decide what someone may
	// see and change. So Events returns every event of the account as a whole,
	// and accepts every change.
	//
	// The package also does the searching, for the same reason. It loads all
	// events for that, unless Events implements [Finder].
	Events jmap.Reader[Event]

	// HidesPrivate says that Events itself decides who may see private events:
	// it leaves out the others, also in Changes, and the package shows all that
	// it returns. This is for an account with calendars of several people.
	// Without it, only the owner of the account sees them, and other people see
	// when they are, as the draft says.
	HidesPrivate bool

	// IsLocal reports whether the answers to an event come to the account: they
	// go to its OrganizerCalendarAddress, such as "mailto:ann@example.com", which
	// is not empty. An event for which this is false is an invitation from
	// elsewhere, so the answer is the same for every user. It is true for the
	// addresses in Identities of everyone who can open the account. It runs for
	// every event that a client reads, and can run inside a transaction of
	// Events.
	IsLocal func(ctx context.Context, account jmap.ID, e *Event) (bool, error)

	// Notifications stores what each user has to hear about changes by others.
	// See [EventNotification] for the rules. If it implements [jmap.Writer] or
	// [jmap.Separate], clients can dismiss them, for which only Destroy is
	// called. If it is nil, there never are any.
	Notifications jmap.Reader[EventNotification]

	// Availability returns what the calendars of a principal say about their
	// time between two moments. The account is the one with the principals. It
	// returns [jmap.ErrNotFound] for one that the user may not know about, and
	// [jmap.ErrForbidden] if they may not ask this. If it is nil, clients cannot
	// ask when someone is busy.
	Availability func(ctx context.Context, account, principal jmap.ID, after, before time.Time) (*Schedule, error)

	// Parse reads the events in an iCalendar file. It returns [ErrNotParsable]
	// for a file that is something else. If it is nil, clients have to do this
	// themselves.
	Parse func(ctx context.Context, file io.Reader) ([]Event, error)

	// Limits has a default for every field that is zero.
	Limits Limits
}

// Limits is what clients have to keep to.
type Limits struct {
	CalendarsPerEvent    int       // 0 means no limit
	ParticipantsPerEvent int       // default 1,000
	EventSize            int       // bytes of an event as JSON, default 1,000,000
	First, Last          time.Time // of all dates in an event, default the years 1900 to 2200
	ExpandDays           int       // that a client can search in for single dates of a series, default 370
	AvailabilityDays     int       // that a client can ask about at once, default 100

	// FixedCalendars says that clients cannot create calendars.
	FixedCalendars bool
}

// Calendar is a list of events. Storage must keep to these rules:
//
//   - Return only calendars that the user may read. A right to see when someone
//     is busy is not enough.
//   - IsDefault is true for one calendar in an account.
//   - Return [ErrHasEvents] for destroying one with events in it, unless
//     [RemoveEvents] says that they may go. An event that is in no other calendar
//     is then destroyed, without a message to its participants.
//   - Everything from Name to DefaultAlertsWithoutTime, except Description, is
//     stored for each user separately. Name, Color and TimeZone start as what the
//     owner has, the rest with its default.
type Calendar struct {
	ID           jmap.ID `json:"id"`
	Description  *string `json:"description"`
	IsSubscribed bool    `json:"isSubscribed"`

	Name      string  `json:"name" js:"required"`
	Color     *string `json:"color" js:"form=color"`
	SortOrder int64   `json:"sortOrder" js:"min=0,max=2147483647"`
	IsVisible bool    `json:"isVisible"`
	TimeZone  *string `json:"timeZone" js:"form=zone"` // for events without one
	// IncludeInAvailability says which events make someone busy: "all",
	// "attending" or "none".
	IncludeInAvailability string `json:"includeInAvailability"`
	// The default alerts are for events with UseDefaultAlerts. The second one is
	// for those that last all day.
	DefaultAlertsWithTime    map[jmap.ID]Alert `json:"defaultAlertsWithTime" js:"form=id"`
	DefaultAlertsWithoutTime map[jmap.ID]Alert `json:"defaultAlertsWithoutTime" js:"form=id"`

	IsDefault bool                `json:"isDefault" jmap:"server"`
	ShareWith jmap.Shares[Rights] `json:"shareWith"`
	MyRights  Rights              `json:"myRights" jmap:"server"`
}

// SetDefaults implements [jmap.Defaulter].
func (c *Calendar) SetDefaults() { c.IsSubscribed, c.IsVisible = true, true }

// MarshalJSON implements [json.Marshaler]. JMAP writes missing alerts as null.
func (c Calendar) MarshalJSON() ([]byte, error) {
	type plain Calendar
	return json.Marshal(plain(c), json.FormatNilMapAsNull(true), json.Deterministic(true))
}

// Rights is what someone may do with a calendar.
type Rights struct {
	MayReadFreeBusy  bool `json:"mayReadFreeBusy"`
	MayReadItems     bool `json:"mayReadItems"`
	MayWriteAll      bool `json:"mayWriteAll"`
	MayWriteOwn      bool `json:"mayWriteOwn"`      // events without an owner, or that they own
	MayUpdatePrivate bool `json:"mayUpdatePrivate"` // what is in [Personal]
	MayRSVP          bool `json:"mayRSVP"`          // answer an invitation
	MayShare         bool `json:"mayShare"`
	MayDelete        bool `json:"mayDelete"`
}

// AllRights is what someone may do with their own calendars.
var AllRights = Rights{true, true, true, true, true, true, true, true}

// ParticipantIdentity is an address that the user can have as a participant. In
// an account of someone else, storage decides whether the user acts as the owner
// or as themselves. Storage returns [jmap.ErrForbidden] for an address that does
// not belong to the user.
type ParticipantIdentity struct {
	ID              jmap.ID `json:"id"`
	Name            string  `json:"name"`
	CalendarAddress string  `json:"calendarAddress"` // such as "mailto:ann@example.com"
	IsDefault       bool    `json:"isDefault" jmap:"server"`
}

// Errors for storage to return.
var (
	// ErrHasEvents refuses to destroy a calendar with events in it.
	ErrHasEvents = &jmap.Error{Type: "calendarHasEvent"}
	// ErrNoScheduleMethod refuses a change because a participant has an address
	// that the server cannot send to.
	ErrNoScheduleMethod = &jmap.Error{Type: "noSupportedScheduleMethods"}
)

type (
	removeEventsKey struct{}
	sendKey         struct{}
)

// RemoveEvents reports, inside a write to Calendars, whether destroying a
// calendar may also remove the events in it.
func RemoveEvents(ctx context.Context) bool { return ctx.Value(removeEventsKey{}) != nil }

// SendMessages reports, inside a write to Events, whether the client wants the
// participants or the organizer to hear of the change. Storage sends these
// messages, or returns [ErrNoScheduleMethod].
func SendMessages(ctx context.Context) bool { return ctx.Value(sendKey{}) != nil }

// flag reads an argument that is true or false, and puts it in the context if it
// is true.
func flag(name string, key any) func(jmap.Handler) jmap.Handler {
	return func(next jmap.Handler) jmap.Handler {
		return func(ctx context.Context, c *jmap.Call) (any, error) {
			on := false
			if err := c.Take(name, &on); err != nil {
				return nil, err
			}
			if on {
				ctx = context.WithValue(ctx, key, true)
			}
			return next(ctx, c)
		}
	}
}

// Register adds calendars to the server. Set [jmap.Server.Blobs] first if events
// may have attachments.
func Register(s *jmap.Server, c Config) {
	if c.Calendars == nil || c.Identities == nil || c.Events == nil || c.IsLocal == nil {
		panic("calendars: Calendars, Identities, Events and IsLocal are required")
	}
	l := &c.Limits
	if l.ParticipantsPerEvent <= 0 {
		l.ParticipantsPerEvent = 1000
	}
	if l.EventSize <= 0 {
		l.EventSize = 1_000_000
	}
	if l.First.IsZero() {
		l.First = time.Date(1900, 1, 1, 0, 0, 0, 0, time.UTC)
	}
	if l.Last.IsZero() {
		l.Last = time.Date(2200, 12, 31, 23, 59, 59, 0, time.UTC)
	}
	if l.ExpandDays <= 0 {
		l.ExpandDays = 370
	}
	if l.AvailabilityDays <= 0 {
		l.AvailabilityDays = 100
	}
	m := &server{c, s}

	jmap.Register(s, Capability, "Calendar", jmap.Checked(c.Calendars, m.checkCalendar))
	if storage.CanWrite(c.Calendars) {
		s.Wrap("Calendar/set", jmap.WithSetDefault)
		s.Wrap("Calendar/set", flag("onDestroyRemoveEvents", removeEventsKey{}))
		s.Wrap("Calendar/set", m.withAccess)
	}
	jmap.Register(s, Capability, "ParticipantIdentity", jmap.Checked(c.Identities, checkIdentity))
	if storage.CanWrite(c.Identities) {
		s.Wrap("ParticipantIdentity/set", jmap.WithSetDefault)
	}

	jmap.Register(s, Capability, "CalendarEvent", m.events())
	s.Wrap("CalendarEvent/get", withGetOptions)
	if storage.CanWrite(c.Events) {
		s.Wrap("CalendarEvent/set", jmap.WithDestroyFirst)
		s.Wrap("CalendarEvent/set", flag("sendSchedulingMessages", sendKey{}))
		s.Wrap("CalendarEvent/set", storage.WithFiles(s))
		s.Wrap("CalendarEvent/set", withPrivacy)
		s.Wrap("CalendarEvent/set", withoutNulls)
		s.Wrap("CalendarEvent/set", m.withAccess)
		jmap.RegisterCopy(s, "CalendarEvent", m.prepareCopy)
		s.Wrap("CalendarEvent/copy", m.withAccess)
	}

	jmap.RegisterQuery(s, "CalendarEvent", querier{view{m, c.Events}})
	s.Wrap("CalendarEvent/query", withQueryOptions)
	s.Wrap("CalendarEvent/queryChanges", withQueryOptions)

	notes := m.notifications()
	jmap.Register(s, Capability, "CalendarEventNotification", notes)
	if storage.CanWrite(notes) {
		s.Wrap("CalendarEventNotification/set", jmap.WithOnlyDestroy)
	}
	jmap.RegisterQuery(s, "CalendarEventNotification", storage.Querier(notes, newNotificationSearch))

	if c.Availability != nil {
		s.Handle(AvailabilityCapability, "Principal/getAvailability", m.availability)
		s.Describe(AvailabilityCapability, nil, func(jmap.Account) any {
			return map[string]any{"maxAvailabilityDuration": fmt.Sprintf("P%dD", l.AvailabilityDays)}
		})
	}
	if c.Parse != nil {
		s.Handle(ParseCapability, "CalendarEvent/parse", m.parse)
	}

	s.Describe(Capability, nil, func(a jmap.Account) any {
		var most *int
		if l.CalendarsPerEvent > 0 {
			most = &l.CalendarsPerEvent
		}
		return map[string]any{
			"maxCalendarsPerEvent":     most,
			"minDateTime":              jmap.UTCDate{Time: l.First},
			"maxDateTime":              jmap.UTCDate{Time: l.Last},
			"maxExpandedQueryDuration": fmt.Sprintf("P%dD", l.ExpandDays),
			"maxParticipantsPerEvent":  l.ParticipantsPerEvent,
			"mayCreateCalendar":        storage.CanWrite(c.Calendars) && !a.ReadOnly && !l.FixedCalendars,
		}
	})
}

// server holds what the methods need.
type server struct {
	Config
	jmap *jmap.Server
}

func (m *server) checkCalendar(ctx context.Context, account jmap.ID, before, after *Calendar) error {
	if before == nil {
		if m.Limits.FixedCalendars {
			return jmap.ErrForbidden
		}
		if after.IncludeInAvailability == "" {
			after.IncludeInAvailability = "none"
			if isOwn(ctx, account) {
				after.IncludeInAvailability = "all"
			}
		}
	}
	found := jsobject.Check(after, more)
	bad := func(property, text string) {
		found = append(found, jsobject.Problem{Property: property, Path: property, Text: text})
	}
	if len(after.Name) > 255 || strings.ContainsFunc(after.Name, func(r rune) bool { return r < ' ' || r == 0x7f }) {
		bad("name", "is not one line of at most 255 bytes")
	}
	if !slices.Contains([]string{"all", "attending", "none"}, after.IncludeInAvailability) {
		bad("includeInAvailability", "is not a known value")
	}
	// The IDs of the alerts are unique in the whole account.
	a, err := m.access(ctx, account)
	if err != nil {
		return err
	}
	used := map[jmap.ID]bool{}
	for id, c := range a.calendars {
		if before == nil || id != before.ID {
			for id := range c.DefaultAlertsWithTime {
				used[id] = true
			}
			for id := range c.DefaultAlertsWithoutTime {
				used[id] = true
			}
		}
	}
	for property, alerts := range map[string]map[jmap.ID]Alert{"defaultAlertsWithTime": after.DefaultAlertsWithTime, "defaultAlertsWithoutTime": after.DefaultAlertsWithoutTime} {
		for id, alert := range alerts {
			if alert.Trigger.Type == "AbsoluteTrigger" {
				bad(property, "cannot have an AbsoluteTrigger")
			}
			if _, both := after.DefaultAlertsWithTime[id]; used[id] || both && property == "defaultAlertsWithoutTime" {
				bad(property, "has the ID of another alert: "+string(id))
			}
		}
	}
	if err := refuse(found); err != nil {
		return err
	}
	if before == nil {
		return nil
	}
	return principals.CheckShares(ctx, account, before.MyRights.MayShare, before.MyRights, before.ShareWith, after.ShareWith)
}

func checkIdentity(_ context.Context, _ jmap.ID, _, after *ParticipantIdentity) error {
	if after.CalendarAddress == "" || !jsobject.IsURI(after.CalendarAddress) {
		return jmap.Invalid("it is not a URI", "calendarAddress")
	}
	if len(after.Name) > 1000 {
		return jmap.Invalid("it is too long", "name")
	}
	return nil
}

// isOwn reports whether the account belongs to the user.
func isOwn(ctx context.Context, account jmap.ID) bool {
	return slices.ContainsFunc(jmap.UserFrom(ctx).Accounts, func(a jmap.Account) bool { return a.ID == account && a.Personal })
}

// own reports whether the user may see every private event that Events returns.
func (m *server) own(ctx context.Context, account jmap.ID) bool {
	return m.HidesPrivate || isOwn(ctx, account)
}

// dateID is the ID of one date of a series: that of the series, and the date
// without the characters that an ID cannot have.
func dateID(base jmap.ID, date LocalTime) jmap.ID {
	return base + "_" + jmap.ID(strings.NewReplacer("-", "", ":", "").Replace(string(date)))
}

// splitID is the opposite of dateID. The date is empty for the ID of an event as
// it is stored.
func splitID(id jmap.ID) (base jmap.ID, date LocalTime) {
	i := len(id) - len("_20260102T150405")
	if i < 1 || id[i] != '_' || id[i+9] != 'T' {
		return id, ""
	}
	d, t := id[i+1:i+9], id[i+10:]
	for _, digits := range []jmap.ID{d, t} {
		if _, err := strconv.ParseUint(string(digits), 10, 32); err != nil {
			return id, ""
		}
	}
	date = LocalTime(d[:4] + "-" + d[4:6] + "-" + d[6:] + "T" + t[:2] + ":" + t[2:4] + ":" + t[4:])
	if !date.Valid() {
		return id, ""
	}
	return id[:i], date
}
