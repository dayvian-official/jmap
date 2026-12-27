// Package calendars adds JMAP for calendars to a server of package jmap. The
// events are JSCalendar events, which can repeat, in the time zones of the IANA
// database.
//
// Your storage keeps calendars and events. The package checks everything that
// clients send, works with single dates of a series, and decides what someone may
// see and change in a calendar that is shared with them. See [Config] for what it
// needs.
//
// These standards are not final yet. The package follows
// draft-ietf-jmap-calendars-36 and draft-ietf-calext-jscalendarbis-25, and will
// change when they do.
package calendars

import (
	"encoding/json/jsontext"

	"github.com/dayvian-official/jmap"
)

// Other has the properties that this package does not know. They come from a
// vendor, such as "example.com:color", or from a newer version of the standard.
// Storage must keep them.
type Other map[string]jsontext.Value

// Patch is a change of an event: paths such as "locations/l1/name" with their
// new value, or null to remove what is there.
type Patch map[string]jsontext.Value

// Event is an event, or a series of events: a JSCalendar Event with the
// additions of JMAP.
//
// An empty text, false or 0 is the same as a property that is not there.
//
// Storage must keep to these rules:
//
//   - Keep all properties, also those in Other. BaseEventID and IsOrigin are not
//     needed.
//   - What is in [Personal] is different for each user.
//   - An ID does not end in "_" and a date, such as "_20260105T090000". The
//     package uses that for one date of a series.
//   - If a message from an organizer changes an event, Privacy stays as it is.
type Event struct {
	ID               jmap.ID           `json:"id"`
	BaseEventID      *jmap.ID          `json:"baseEventId,omitzero" jmap:"server"` // for one date of a series
	CalendarIDs      jmap.Set[jmap.ID] `json:"calendarIds"`
	IsOrigin         bool              `json:"isOrigin" jmap:"server"` // false for an invitation from elsewhere
	IsDraft          bool              `json:"isDraft"`
	UseDefaultAlerts bool              `json:"useDefaultAlerts"`
	MayInviteSelf    bool              `json:"mayInviteSelf,omitzero"`
	MayInviteOthers  bool              `json:"mayInviteOthers,omitzero"`
	HideAttendees    bool              `json:"hideAttendees,omitzero"`

	// UTCStart and UTCEnd are only for clients that cannot work with time
	// zones. Storage never sees them.
	UTCStart *jmap.UTCDate `json:"utcStart,omitzero"`
	UTCEnd   *jmap.UTCDate `json:"utcEnd,omitzero"`

	Type      string              `json:"@type"`   // always "Event"
	Version   string              `json:"version"` // always "2.0"
	UID       string              `json:"uid" js:"required"`
	RelatedTo map[string]Relation `json:"relatedTo,omitzero"` // by UID
	ProdID    string              `json:"prodId,omitzero"`
	Created   *jmap.UTCDate       `json:"created,omitzero"`
	Updated   *jmap.UTCDate       `json:"updated,omitzero"`
	Sequence  int64               `json:"sequence,omitzero" js:"min=0"`
	Method    string              `json:"method,omitzero"` // only in a message about an event

	Title                  string                      `json:"title,omitzero"`
	Description            string                      `json:"description,omitzero"`
	DescriptionContentType string                      `json:"descriptionContentType,omitzero" js:"form=text"` // empty means "text/plain"
	ShowWithoutTime        bool                        `json:"showWithoutTime,omitzero"`                       // all day
	Locations              map[jmap.ID]Location        `json:"locations,omitzero" js:"form=id"`
	MainLocationID         jmap.ID                     `json:"mainLocationId,omitzero"`
	VirtualLocations       map[jmap.ID]VirtualLocation `json:"virtualLocations,omitzero" js:"form=id"`
	Links                  map[jmap.ID]Link            `json:"links,omitzero" js:"form=id"`
	Locale                 string                      `json:"locale,omitzero" js:"language"`
	Keywords               jmap.Set[string]            `json:"keywords,omitzero"`
	Categories             jmap.Set[string]            `json:"categories,omitzero" js:"uri"`
	Color                  string                      `json:"color,omitzero" js:"form=color"`

	Start       LocalTime `json:"start,omitzero" js:"form=local"`
	TimeZone    string    `json:"timeZone,omitzero" js:"form=zone"` // empty means the time zone of whoever looks at it
	Duration    Duration  `json:"duration,omitzero" js:"form=duration"`
	EndTimeZone string    `json:"endTimeZone,omitzero" js:"form=zone"`
	Status      string    `json:"status,omitzero" js:"enum=confirmed|cancelled|tentative"` // empty means "confirmed"

	RecurrenceID         LocalTime       `json:"recurrenceId,omitzero" js:"form=local"` // for one date of a series
	RecurrenceIDTimeZone string          `json:"recurrenceIdTimeZone,omitzero" js:"form=zone"`
	RecurrenceRule       *RecurrenceRule `json:"recurrenceRule,omitzero"`
	// RecurrenceOverrides are the dates that differ from the series, or that
	// are added to it. {"excluded": true} takes a date away.
	RecurrenceOverrides map[LocalTime]Patch `json:"recurrenceOverrides,omitzero" js:"form=local"`

	Priority       int64  `json:"priority,omitzero" js:"min=0,max=9"` // 1 is the highest
	FreeBusyStatus string `json:"freeBusyStatus,omitzero" js:"enum=free|busy"`
	Privacy        string `json:"privacy,omitzero" js:"enum=public|private|secret"`

	OrganizerCalendarAddress string                  `json:"organizerCalendarAddress,omitzero" js:"uri"`
	SentBy                   string                  `json:"sentBy,omitzero" js:"form=email"`
	Participants             map[jmap.ID]Participant `json:"participants,omitzero" js:"form=id"`
	Alerts                   map[jmap.ID]Alert       `json:"alerts,omitzero" js:"form=id"`

	Other Other `json:",embed"`
}

// SetDefaults implements [jmap.Defaulter].
func (e *Event) SetDefaults() { e.Type, e.Version = "Event", "2.0" }

// The parts of an [Event]. Type is the "@type" of the standard, which is only
// needed for a [Trigger] with a moment.
type (
	// Relation says how another event relates to this one, or another alert to
	// an alert. An empty Relation means "parent".
	Relation struct {
		Type     string           `json:"@type,omitzero"`
		Relation jmap.Set[string] `json:"relation,omitzero" js:"enum=first|next|child|parent|snooze"`
		Other    Other            `json:",embed"`
	}

	// Link is a file or page that belongs to something. It has an Href or, for
	// a file in the account, a BlobID.
	Link struct {
		Type        string           `json:"@type,omitzero"`
		Href        string           `json:"href,omitzero" js:"uri"`
		BlobID      jmap.ID          `json:"blobId,omitzero"`
		ContentType string           `json:"contentType,omitzero" js:"form=media"`
		Size        int64            `json:"size,omitzero" js:"min=0"`
		Rel         string           `json:"rel,omitzero"` // empty means "enclosure", an attachment
		Display     jmap.Set[string] `json:"display,omitzero" js:"enum=badge|graphic|fullsize|thumbnail"`
		Title       string           `json:"title,omitzero"`
		Other       Other            `json:",embed"`
	}

	// Location is a place.
	Location struct {
		Type          string           `json:"@type,omitzero"`
		Name          string           `json:"name,omitzero"`
		LocationTypes jmap.Set[string] `json:"locationTypes,omitzero" js:"filled"` // of RFC 4589
		Coordinates   string           `json:"coordinates,omitzero" js:"uri"`      // starts with "geo:"
		Links         map[jmap.ID]Link `json:"links,omitzero" js:"filled,form=id"`
		Other         Other            `json:",embed"`
	}

	// VirtualLocation is a place to meet online or by phone.
	VirtualLocation struct {
		Type     string           `json:"@type,omitzero"`
		Name     string           `json:"name,omitzero"`
		URI      string           `json:"uri" js:"required,uri"`
		Features jmap.Set[string] `json:"features,omitzero" js:"enum=audio|chat|feed|moderator|phone|screen|video"`
		Other    Other            `json:",embed"`
	}

	// RecurrenceRule says how an event repeats, as in iCalendar.
	RecurrenceRule struct {
		Type           string    `json:"@type,omitzero"`
		Frequency      string    `json:"frequency" js:"required"` // "yearly", "monthly", "weekly", "daily", "hourly", "minutely" or "secondly"
		Interval       int64     `json:"interval,omitzero" js:"min=1"`
		RScale         string    `json:"rscale,omitzero"` // empty means "gregorian", the only one that this package can calculate with
		Skip           string    `json:"skip,omitzero"`   // "omit", "backward" or "forward"
		FirstDayOfWeek string    `json:"firstDayOfWeek,omitzero"`
		ByDay          []NDay    `json:"byDay,omitzero"`
		ByMonthDay     []int64   `json:"byMonthDay,omitzero" js:"filled,min=-31,max=31"`
		ByMonth        []string  `json:"byMonth,omitzero" js:"filled,form=month"`
		ByYearDay      []int64   `json:"byYearDay,omitzero" js:"filled,min=-366,max=366"`
		ByWeekNo       []int64   `json:"byWeekNo,omitzero" js:"filled,min=-53,max=53"`
		ByHour         []int64   `json:"byHour,omitzero" js:"filled,min=0,max=23"`
		ByMinute       []int64   `json:"byMinute,omitzero" js:"filled,min=0,max=59"`
		BySecond       []int64   `json:"bySecond,omitzero" js:"filled,min=0,max=60"`
		BySetPosition  []int64   `json:"bySetPosition,omitzero" js:"filled"`
		Count          *int64    `json:"count,omitzero"`
		Until          LocalTime `json:"until,omitzero" js:"form=local"`
		Other          Other     `json:",embed"`
	}

	// NDay is a day of the week, such as "mo", or only the nth one of the month
	// or year. -1 is the last one.
	NDay struct {
		Type        string `json:"@type,omitzero"`
		Day         string `json:"day" js:"required"`
		NthOfPeriod int64  `json:"nthOfPeriod,omitzero" js:"min=-366,max=366"`
		Other       Other  `json:",embed"`
	}

	// Participant is someone or something that takes part. Everything except the
	// Name, Description and Links needs a CalendarAddress.
	Participant struct {
		Type                   string           `json:"@type,omitzero"`
		Name                   string           `json:"name,omitzero"`
		Email                  string           `json:"email,omitzero" js:"form=email"`
		Description            string           `json:"description,omitzero"`
		DescriptionContentType string           `json:"descriptionContentType,omitzero" js:"form=text"`
		CalendarAddress        string           `json:"calendarAddress,omitzero" js:"uri"` // such as "mailto:ann@example.com"
		Kind                   string           `json:"kind,omitzero" js:"enum=individual|group|location|resource"`
		Role                   string           `json:"role,omitzero" js:"enum=chair|required|optional|informational"` // empty means "required"
		IsOwner                bool             `json:"isOwner,omitzero"`
		ParticipationStatus    string           `json:"participationStatus,omitzero" js:"enum=needs-action|accepted|declined|tentative|delegated"`
		ExpectReply            bool             `json:"expectReply,omitzero"`
		SentBy                 string           `json:"sentBy,omitzero" js:"form=email"`
		DelegatedTo            jmap.Set[string] `json:"delegatedTo,omitzero" js:"filled,uri"`
		DelegatedFrom          jmap.Set[string] `json:"delegatedFrom,omitzero" js:"filled,uri"`
		MemberOf               jmap.Set[string] `json:"memberOf,omitzero" js:"filled,uri"`
		Links                  map[jmap.ID]Link `json:"links,omitzero" js:"filled,form=id"`
		ScheduleSequence       int64            `json:"scheduleSequence,omitzero" js:"min=0"` // of the last answer
		ScheduleUpdated        *jmap.UTCDate    `json:"scheduleUpdated,omitzero"`
		Other                  Other            `json:",embed"`
	}

	// Alert is a reminder.
	Alert struct {
		Type         string               `json:"@type,omitzero"`
		Trigger      Trigger              `json:"trigger" js:"required"`
		Acknowledged *jmap.UTCDate        `json:"acknowledged,omitzero"`
		RelatedTo    map[jmap.ID]Relation `json:"relatedTo,omitzero" js:"form=id"`
		Action       string               `json:"action,omitzero" js:"enum=display|email"` // empty means "display"
		Other        Other                `json:",embed"`
	}

	// Trigger is when an alert goes off: at an Offset from the start or end of
	// the event, or at a moment. The Type of a moment is "AbsoluteTrigger".
	// Ignore an alert with another type than these two, and keep it.
	Trigger struct {
		Type       string        `json:"@type,omitzero" js:"type=*"`
		Offset     Duration      `json:"offset,omitzero" js:"form=offset"`
		RelativeTo string        `json:"relativeTo,omitzero"` // "start" or "end", empty means "start"
		When       *jmap.UTCDate `json:"when,omitzero"`
		Other      Other         `json:",embed"`
	}
)
