package calendars

import (
	"encoding/json/v2"
	"mime"
	"net/mail"
	"slices"
	"strconv"
	"strings"

	"github.com/dayvian-official/jmap"
	"github.com/dayvian-official/jmap/internal/jsobject"
)

func init() {
	forms := jsobject.Forms
	forms["local"] = func(s string) bool { return LocalTime(s).Valid() }
	forms["duration"] = isDuration
	forms["offset"] = isOffset
	forms["color"] = isColor
	forms["email"] = isEmail
	forms["month"] = func(s string) bool {
		n, err := strconv.Atoi(strings.TrimSuffix(s, "L"))
		return err == nil && n >= 1 && n <= 13 && s[0] != '0' && s[0] != '+'
	}
	forms["media"] = func(s string) bool {
		kind, _, err := mime.ParseMediaType(s)
		return err == nil && strings.Contains(kind, "/")
	}
	forms["text"] = func(s string) bool {
		kind, params, err := mime.ParseMediaType(s)
		charset, has := params["charset"]
		return err == nil && strings.HasPrefix(kind, "text/") && (!has || strings.EqualFold(charset, "utf-8"))
	}
}

var (
	frequencies = []string{"yearly", "monthly", "weekly", "daily", "hourly", "minutely", "secondly"}
	methods     = []string{"publish", "request", "reply", "add", "cancel", "refresh", "counter", "declinecounter"}

	// sameForAll are the properties that one date of a series cannot change,
	// with those that JMAP adds.
	sameForAll = []string{
		"@type", "method", "organizerCalendarAddress", "privacy", "prodId", "recurrenceId", "recurrenceIdTimeZone", "sentBy", "uid", "version",
		"id", "baseEventId", "calendarIds", "isOrigin", "isDraft", "utcStart", "utcEnd", "mayInviteSelf", "mayInviteOthers", "hideAttendees",
		"recurrenceOverrides", "recurrenceRule",
	}
)

func isEmail(s string) bool {
	a, err := mail.ParseAddress("<" + s + ">")
	return err == nil && len(s) <= 900 && a.String() == "<"+s+">"
}

// Check reports what the standard does not allow in an event, as an
// [*jmap.Error] of the type "invalidProperties", or nil. It does not look at the
// calendars, or whether a time zone exists.
func (e *Event) Check() error { return refuse(problems(e)) }

func refuse(found []jsobject.Problem) error {
	if len(found) == 0 {
		return nil
	}
	var names []string
	for _, p := range found {
		names = append(names, p.Property)
	}
	slices.Sort(names)
	return jmap.Invalid(found[0].String(), slices.Compact(names)...)
}

// maxOverridden is the most bytes of all dates that differ from their series
// together. Checking one needs a copy of the event.
const maxOverridden = 20_000_000

func problems(e *Event) []jsobject.Problem {
	found := jsobject.Check(e, more)
	if len(e.RecurrenceOverrides) == 0 {
		return found
	}
	bad := func(id LocalTime, text string) {
		found = append(found, jsobject.Problem{Property: "recurrenceOverrides", Path: "recurrenceOverrides/" + string(id), Text: text})
	}
	base, err := e.plain()
	if err != nil || len(base)*len(e.RecurrenceOverrides) > maxOverridden {
		bad("", "is too large")
		return found
	}
	known := slices.Clone(found)
	for _, id := range sorted(e.RecurrenceOverrides) {
		patch := e.RecurrenceOverrides[id]
		if patch.excluded() {
			if len(patch) > 1 {
				bad(id, "cannot have more than excluded")
			}
			continue
		}
		if path := patch.forbidden(); path != "" {
			bad(id, "cannot change "+path)
			continue
		}
		one, err := e.instance(base, id)
		if err != nil {
			bad(id, "does not fit the event")
			continue
		}
		for _, p := range jsobject.Check(one, more) {
			// What is wrong in the event itself was already reported.
			if !slices.Contains(known, p) {
				bad(id, "gives a wrong value: "+p.String())
				break
			}
		}
	}
	return found
}

func (p Patch) excluded() bool { return string(p["excluded"]) == "true" }

// forbidden returns a path that one date of a series cannot change.
func (p Patch) forbidden() string {
	for _, path := range sorted(p) {
		first, rest, _ := strings.Cut(path, "/")
		if slices.Contains(sameForAll, first) || first == "excluded" {
			return path
		}
		if first == "participants" && strings.HasSuffix(rest, "/calendarAddress") && strings.Count(rest, "/") == 1 {
			return path
		}
	}
	return ""
}

// more checks the rules about several properties together.
func more(v any) (property, text string) {
	whole := func(name string, dates ...*jmap.UTCDate) (string, string) {
		for _, d := range dates {
			if d != nil && d.Nanosecond() != 0 {
				return name, "cannot have a fraction of a second"
			}
		}
		return "", ""
	}
	switch v := v.(type) {
	case *Event:
		return v.more()
	case *Relation:
		return "", ""
	case *Link:
		if (v.Href == "") == (v.BlobID == "") {
			return "href", "or blobId is required, and not both"
		}
		if v.BlobID != "" && v.Rel != "" && v.Rel != "enclosure" {
			return "blobId", "is only for an attachment"
		}
		if v.Display != nil && v.Rel != "icon" {
			return "display", "is only for an icon"
		}
	case *Location:
		if v.Name == "" && v.LocationTypes == nil && v.Coordinates == "" && v.Links == nil && len(v.Other) == 0 {
			return "name", "or another part of the location is required"
		}
		if v.Coordinates != "" && !strings.HasPrefix(v.Coordinates, "geo:") {
			return "coordinates", "must start with geo:"
		}
	case *RecurrenceRule:
		return v.more()
	case *NDay:
		if !slices.Contains(weekdays, v.Day) {
			return "day", "is not a day of the week"
		}
	case *Participant:
		if v.DescriptionContentType != "" && v.Description == "" {
			return "descriptionContentType", "is only for a description"
		}
		if v.CalendarAddress == "" && (v.Email != "" || v.Kind != "" || v.Role != "" || v.IsOwner || v.ParticipationStatus != "" ||
			v.ExpectReply || v.SentBy != "" || v.DelegatedTo != nil || v.DelegatedFrom != nil || v.MemberOf != nil) {
			return "calendarAddress", "is required for this participant"
		}
		return whole("scheduleUpdated", v.ScheduleUpdated)
	case *Alert:
		for id, r := range v.RelatedTo {
			if text := onlyKnown(r, "first", "next", "child", "parent", "snooze"); text != "" {
				return "relatedTo/" + string(id), text
			}
		}
		return whole("acknowledged", v.Acknowledged)
	case *Trigger:
		switch v.Type {
		case "", "OffsetTrigger":
			if v.Offset == "" {
				return "offset", "is required"
			}
			if v.When != nil {
				return "when", `is only for the "@type" AbsoluteTrigger`
			}
			if v.RelativeTo != "" && v.RelativeTo != "start" && v.RelativeTo != "end" {
				return "relativeTo", "must be start or end"
			}
		case "AbsoluteTrigger":
			if v.When == nil || v.Offset != "" || v.RelativeTo != "" {
				return "when", "is required for an AbsoluteTrigger, and nothing else"
			}
			return whole("when", v.When)
		}
	}
	return "", ""
}

func onlyKnown(r Relation, known ...string) string {
	for name := range r.Relation {
		if !slices.Contains(known, name) && !jsobject.IsVendor(name) {
			return "is not a known relation"
		}
	}
	return ""
}

func (e *Event) more() (property, text string) {
	for name, d := range map[string]*jmap.UTCDate{"created": e.Created, "updated": e.Updated} {
		if d != nil && d.Nanosecond() != 0 {
			return name, "cannot have a fraction of a second"
		}
	}
	for _, r := range e.RelatedTo {
		if text := onlyKnown(r, "first", "next", "child", "parent"); text != "" {
			return "relatedTo", text
		}
	}
	addresses := false
	for _, p := range e.Participants {
		addresses = addresses || p.CalendarAddress != ""
	}
	switch {
	case e.Type != "Event":
		return "@type", "must be Event"
	case e.Version != "2.0":
		return "version", "must be 2.0"
	case e.Method != "" && !slices.Contains(methods, e.Method):
		return "method", "is not a known value"
	case e.Start == "" && e.Method == "":
		return "start", "is required"
	case e.EndTimeZone != "" && e.TimeZone == "":
		return "endTimeZone", "is only for an event with a timeZone"
	case e.RecurrenceIDTimeZone != "" && e.RecurrenceID == "":
		return "recurrenceIdTimeZone", "is only for an event with a recurrenceId"
	case e.RecurrenceID != "" && (e.RecurrenceRule != nil || e.RecurrenceOverrides != nil):
		return "recurrenceId", "is not for an event that repeats"
	case e.RecurrenceRule != nil && e.Start == "":
		return "recurrenceRule", "is only for an event with a start"
	case e.MainLocationID != "" && e.Locations[e.MainLocationID].Name == "":
		return "mainLocationId", "is not the ID of a location with a name"
	case e.OrganizerCalendarAddress != "" && !addresses:
		return "organizerCalendarAddress", "is only for an event with a participant that has a calendarAddress"
	case e.OrganizerCalendarAddress == "" && addresses:
		return "organizerCalendarAddress", "is required for participants with a calendarAddress"
	case e.SentBy != "" && e.OrganizerCalendarAddress == "":
		return "sentBy", "is only for an event with an organizerCalendarAddress"
	case e.Other["excluded"] != nil:
		return "excluded", "is only for a date of a series"
	}
	return "", ""
}

func (r *RecurrenceRule) more() (property, text string) {
	switch {
	case r.Frequency != "" && !slices.Contains(frequencies, r.Frequency):
		return "frequency", "is not a known value"
	case r.Skip != "" && r.Skip != "omit" && r.Skip != "backward" && r.Skip != "forward":
		return "skip", "is not a known value"
	case r.FirstDayOfWeek != "" && !slices.Contains(weekdays, r.FirstDayOfWeek):
		return "firstDayOfWeek", "is not a day of the week"
	case r.Count != nil && *r.Count < 1:
		return "count", "must be 1 or more"
	case r.Count != nil && r.Until != "":
		return "until", "cannot be there with count"
	case r.ByDay != nil && len(r.ByDay) == 0:
		return "byDay", "is empty"
	}
	for name, list := range map[string][]int64{"byMonthDay": r.ByMonthDay, "byYearDay": r.ByYearDay, "byWeekNo": r.ByWeekNo, "bySetPosition": r.BySetPosition} {
		if slices.Contains(list, 0) {
			return name, "cannot have 0"
		}
	}
	return "", ""
}

// colors are the names of CSS Color Module Level 3, section 4.3.
var colors = strings.Fields(`aliceblue antiquewhite aqua aquamarine azure beige bisque black blanchedalmond blue blueviolet brown burlywood
	cadetblue chartreuse chocolate coral cornflowerblue cornsilk crimson cyan darkblue darkcyan darkgoldenrod darkgray darkgreen darkgrey
	darkkhaki darkmagenta darkolivegreen darkorange darkorchid darkred darksalmon darkseagreen darkslateblue darkslategray darkslategrey
	darkturquoise darkviolet deeppink deepskyblue dimgray dimgrey dodgerblue firebrick floralwhite forestgreen fuchsia gainsboro ghostwhite
	gold goldenrod gray green greenyellow grey honeydew hotpink indianred indigo ivory khaki lavender lavenderblush lawngreen lemonchiffon
	lightblue lightcoral lightcyan lightgoldenrodyellow lightgray lightgreen lightgrey lightpink lightsalmon lightseagreen lightskyblue
	lightslategray lightslategrey lightsteelblue lightyellow lime limegreen linen magenta maroon mediumaquamarine mediumblue mediumorchid
	mediumpurple mediumseagreen mediumslateblue mediumspringgreen mediumturquoise mediumvioletred midnightblue mintcream mistyrose moccasin
	navajowhite navy oldlace olive olivedrab orange orangered orchid palegoldenrod palegreen paleturquoise palevioletred papayawhip peachpuff
	peru pink plum powderblue purple red rosybrown royalblue saddlebrown salmon sandybrown seagreen seashell sienna silver skyblue slateblue
	slategray slategrey snow springgreen steelblue tan teal thistle tomato turquoise violet wheat white whitesmoke yellow yellowgreen`)

func isColor(s string) bool {
	if digits, ok := strings.CutPrefix(s, "#"); ok {
		return len(digits) == 6 && strings.Trim(strings.ToLower(digits), "0123456789abcdef") == ""
	}
	return slices.Contains(colors, strings.ToLower(s))
}

// plain returns the event as JSON without what makes it a series.
func (e *Event) plain() ([]byte, error) {
	p := *e
	p.RecurrenceRule, p.RecurrenceOverrides = nil, nil
	return json.Marshal(p)
}
