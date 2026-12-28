package calendars

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/dayvian-official/jmap"
)

// Personal is what each user of a shared calendar has for themselves in an
// event. Storage keeps it apart from the event, with [Event.TakePersonal] and
// [Event.AddPersonal]. Someone else starts with an empty one. An account that
// only one person can open does not need this.
type Personal struct {
	Keywords         jmap.Set[string]    `json:"keywords,omitzero"`
	Color            string              `json:"color,omitzero"`
	FreeBusyStatus   string              `json:"freeBusyStatus,omitzero"`
	UseDefaultAlerts bool                `json:"useDefaultAlerts,omitzero"`
	Alerts           map[jmap.ID]Alert   `json:"alerts,omitzero"`
	Updated          *jmap.UTCDate       `json:"updated,omitzero"`
	Overrides        map[LocalTime]Patch `json:"recurrenceOverrides,omitzero"`
}

// personal are the properties of [Personal] that one date of a series can have
// too.
var personal = []string{"keywords", "color", "freeBusyStatus", "useDefaultAlerts", "alerts"}

func isPersonal(path string) bool {
	name, _, _ := strings.Cut(path, "/")
	return slices.Contains(personal, name)
}

// TakePersonal removes what is personal from the event and returns it. Updated
// is that of the event, so if nothing else changed, keep it only for this user.
func (e *Event) TakePersonal() Personal { return e.takePersonal(nil) }

// takePersonal takes from the work that is left. Without any, dates can stay on
// which nothing is different.
func (e *Event) takePersonal(work *int) Personal {
	p := Personal{e.Keywords, e.Color, e.FreeBusyStatus, e.UseDefaultAlerts, e.Alerts, e.Updated, nil}
	e.Keywords, e.Color, e.FreeBusyStatus, e.UseDefaultAlerts, e.Alerts = nil, "", "", false, nil
	dates := maps.Clone(e.RecurrenceOverrides) // someone else can have the same map
	var empty []LocalTime
	for date, patch := range dates {
		mine, rest := Patch{}, Patch{}
		for path, value := range patch {
			if isPersonal(path) {
				mine[path] = value
			} else {
				rest[path] = value
			}
		}
		if len(mine) == 0 {
			continue
		}
		if p.Overrides == nil {
			p.Overrides = map[LocalTime]Patch{}
		}
		p.Overrides[date] = mine
		dates[date] = rest
		if len(rest) == 0 {
			empty = append(empty, date)
		}
	}
	for date := range e.inRule(empty, work) {
		delete(dates, date)
	}
	if len(dates) == 0 {
		dates = nil
	}
	e.RecurrenceOverrides = dates
	return p
}

// AddPersonal is the opposite of TakePersonal. It leaves out dates that the
// series does not have any more.
func (e *Event) AddPersonal(p Personal) {
	e.Keywords, e.Color, e.FreeBusyStatus, e.UseDefaultAlerts, e.Alerts = p.Keywords, p.Color, p.FreeBusyStatus, p.UseDefaultAlerts, p.Alerts
	if p.Updated != nil && (e.Updated == nil || p.Updated.After(e.Updated.Time)) {
		e.Updated = p.Updated
	}
	if len(p.Overrides) == 0 {
		return
	}
	dates := maps.Clone(e.RecurrenceOverrides)
	if dates == nil {
		dates = map[LocalTime]Patch{}
	}
	inRule := e.inRule(sorted(p.Overrides), nil)
	for date, mine := range p.Overrides {
		patch, ok := dates[date]
		if patch.excluded() || !ok && !inRule[date] {
			continue
		}
		if patch = maps.Clone(patch); patch == nil {
			patch = Patch{}
		}
		maps.Copy(patch, mine)
		dates[date] = patch
	}
	if len(dates) > 0 {
		e.RecurrenceOverrides = dates
	}
}

// inRule returns which of these dates the series has without an override for
// them. It leaves out dates that would take too long to calculate, also because
// no work is left.
func (e *Event) inRule(dates []LocalTime, work *int) map[LocalTime]bool {
	in := map[LocalTime]bool{}
	if len(dates) <= 10 {
		for _, date := range dates {
			if ok, err := e.has(date, work); ok && err == nil {
				in[date] = true
			}
		}
		return in
	}
	// Someone can send very many dates, so go through the rule only once.
	want := map[LocalTime]bool{}
	for _, date := range dates {
		want[date] = true
	}
	last := slices.Max(dates)
	for date, err := range e.dates(slices.Min(dates), work) {
		if err != nil || date > last {
			break
		}
		if want[date] {
			in[date] = true
		}
	}
	return in
}

// Diff returns the patch that turns one event into another, for example for an
// [EventNotification]. A changed date of a series is in it as a whole.
func Diff(before, after *Event) (Patch, error) {
	a, err := toMap(before)
	if err != nil {
		return nil, err
	}
	b, err := toMap(after)
	if err != nil {
		return nil, err
	}
	out := Patch{}
	return out, diff("", a, b, out)
}

func diff(prefix string, a, b map[string]any, out Patch) error {
	for name := range a {
		if _, ok := b[name]; !ok {
			out[prefix+escape(name)] = jsontext.Value("null")
		}
	}
	for name, now := range b {
		was, ok := a[name]
		if ok && reflect.DeepEqual(was, now) {
			continue
		}
		path := prefix + escape(name)
		x, isMap := was.(map[string]any)
		y, both := now.(map[string]any)
		// A null in a patch inside this patch would mean something else.
		if isMap && both && !strings.HasPrefix(path, "recurrenceOverrides/") {
			if err := diff(path+"/", x, y, out); err != nil {
				return err
			}
			continue
		}
		raw, err := json.Marshal(now, json.Deterministic(true))
		if err != nil {
			return err
		}
		out[path] = raw
	}
	return nil
}

func escape(name string) string { return strings.NewReplacer("~", "~0", "/", "~1").Replace(name) }

// toMap returns the event as decoded JSON.
func toMap(v any) (out map[string]any, err error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return out, json.Unmarshal(raw, &out)
}

func fromMap[T any](o any) (*T, error) {
	raw, err := json.Marshal(o)
	if err != nil {
		return nil, err
	}
	out := new(T)
	return out, json.Unmarshal(raw, out)
}

func (e *Event) clone() (*Event, error) { return fromMap[Event](e) }
