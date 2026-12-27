package calendars

import (
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dayvian-official/jmap/internal/jsobject"
)

const localLayout = "2006-01-02T15:04:05"

// LocalTime is a date and time without a time zone, such as
// "2026-12-27T09:30:00". Two of them compare as texts.
type LocalTime string

// LocalTimeOf returns what a clock shows at this moment, in the time zone that
// t has.
func LocalTimeOf(t time.Time) LocalTime { return LocalTime(t.Format(localLayout)) }

// Valid reports whether it is a date that exists.
func (l LocalTime) Valid() bool {
	_, ok := l.clock()
	return ok
}

// clock returns the time as if it were in UTC, which is easy to calculate with.
func (l LocalTime) clock() (time.Time, bool) {
	t, err := time.Parse(localLayout, string(l))
	return t, err == nil && len(l) == len(localLayout)
}

// In returns the moment in a time zone. A time that occurs twice, when the clock
// goes back, is the first one. For a time that does not exist, when the clock
// goes forward, the clock is taken as if it did not change yet. The result is
// the zero time if l is not valid.
func (l LocalTime) In(zone *time.Location) time.Time {
	c, ok := l.clock()
	if !ok {
		return time.Time{}
	}
	return inZone(c, zone)
}

func inZone(c time.Time, zone *time.Location) time.Time {
	offset := func(t time.Time) time.Duration {
		_, seconds := t.Zone()
		return time.Duration(seconds) * time.Second
	}
	at := func(o time.Duration) time.Time { return c.Add(-o).In(zone) }
	// time.Date does not say which of two possible moments it returns.
	t := time.Date(c.Year(), c.Month(), c.Day(), c.Hour(), c.Minute(), c.Second(), 0, zone)
	if clockOf(t) != c {
		if other := at(offset(t)); other.After(t) {
			return other
		}
		return t
	}
	if start, _ := t.ZoneBounds(); !start.IsZero() {
		if first := at(offset(start.Add(-time.Second))); first.Before(start) {
			return first
		}
	}
	return t
}

// clockOf is what a clock shows, as if it were in UTC.
func clockOf(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), 0, time.UTC)
}

// Duration is a length of time as in ISO 8601, such as "P1DT12H" or "PT30M". In
// an [Alert] it can start with a sign. Days and weeks follow the calendar, so
// "P1D" can take 23 or 25 hours.
type Duration string

// maxPart keeps calculations with durations far from an overflow. It is more
// than 10,000 years in seconds.
const maxPart = 400_000_000_000

// Parts returns the days, with weeks included, and the exact time after them. It
// returns false if the duration is not valid. Both are negative after a minus.
func (d Duration) Parts() (days int, exact time.Duration, ok bool) {
	s, sign := string(d), 1
	if rest, minus := strings.CutPrefix(s, "-"); minus {
		s, sign = rest, -1
	} else {
		s = strings.TrimPrefix(s, "+")
	}
	s, ok = strings.CutPrefix(s, "P")
	if !ok || s == "" {
		return 0, 0, false
	}
	var seconds int64
	date, clock, hasClock := strings.Cut(s, "T")
	if hasClock && clock == "" {
		return 0, 0, false
	}
	// read takes the units in this order. Between two parts of the time none
	// can be left out.
	read := func(s, units string, dense bool, sizes ...int64) (sum int64, ok bool) {
		last := -1
		for s != "" {
			end := strings.IndexFunc(s, func(r rune) bool { return r < '0' || r > '9' })
			if end <= 0 {
				return 0, false
			}
			n, err := strconv.ParseInt(s[:end], 10, 64)
			unit := strings.IndexByte(units, s[end])
			if err != nil || n > maxPart || unit <= last || dense && last >= 0 && unit != last+1 {
				return 0, false
			}
			sum += n * sizes[unit]
			last, s = unit, s[end+1:]
		}
		return sum, true
	}
	whole, ok := read(date, "WD", false, 7, 1)
	if !ok {
		return 0, 0, false
	}
	if seconds, ok = read(clock, "HMS", true, 3600, 60, 1); !ok || whole > maxPart/86400 || seconds > maxPart/86400*3600 {
		return 0, 0, false
	}
	return sign * int(whole), time.Duration(sign) * time.Duration(seconds) * time.Second, true
}

// isDuration is for a duration that cannot have a sign.
func isDuration(s string) bool {
	_, _, ok := Duration(s).Parts()
	return ok && s[0] == 'P'
}

func isOffset(s string) bool {
	_, _, ok := Duration(s).Parts()
	return ok
}

// add adds a duration to a moment, in the time zone that t has.
func add(t time.Time, d Duration) time.Time {
	days, exact, _ := d.Parts()
	if exact < 0 {
		t = t.Add(exact)
	}
	if days != 0 {
		t = inZone(clockOf(t).AddDate(0, 0, days), t.Location())
	}
	if exact > 0 {
		t = t.Add(exact)
	}
	return t
}

// between is the duration from start to end, which must not be earlier.
func between(start, end time.Time) Duration {
	seconds := int64(end.Sub(start) / time.Second)
	var b strings.Builder
	b.WriteString("PT")
	h, m, s := seconds/3600, seconds/60%60, seconds%60
	if h > 0 {
		b.WriteString(strconv.FormatInt(h, 10) + "H")
	}
	if m > 0 || h > 0 && s > 0 {
		b.WriteString(strconv.FormatInt(m, 10) + "M")
	}
	if s > 0 || seconds == 0 {
		b.WriteString(strconv.FormatInt(s, 10) + "S")
	}
	return Duration(b.String())
}

var (
	zones    sync.Map // by name
	zoneLock sync.Mutex
	zoneSize int
)

// Zone returns a time zone of the IANA database, or nil if this computer does
// not know it. Import time/tzdata if the server can run without the database of
// the operating system.
func Zone(name string) *time.Location {
	if z, ok := zones.Load(name); ok {
		return z.(*time.Location)
	}
	if name == "Local" || !jsobject.IsTimeZone(name) {
		return nil
	}
	z, err := time.LoadLocation(name)
	if err != nil {
		return nil
	}
	zoneLock.Lock()
	defer zoneLock.Unlock()
	if zoneSize < 2000 { // on some systems capitals do not matter, so there are many names
		if _, known := zones.LoadOrStore(name, z); !known {
			zoneSize++
		}
	}
	return z
}
