package calendars

import (
	"cmp"
	"iter"
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/dayvian-official/jmap"
)

// ErrCannotExpand means that the dates of an event that repeats cannot be
// calculated: it uses another calendar than the Gregorian one, or it takes too
// much work.
var ErrCannotExpand = &jmap.Error{Type: "cannotCalculateOccurrences"}

// errTooMuch is about all events in a request together.
var errTooMuch = &jmap.Error{Type: ErrCannotExpand.Type, Description: "the dates of all events together are too much work"}

// maxWork limits how many periods, days and dates are looked at for one rule. A
// day of its own counts twice.
const maxWork = 1_000_000

// cycle is after how many periods the days of the Gregorian calendar repeat. A
// rule that gave nothing for so long never will. For the frequencies that are not
// here it is about days.
var cycle = map[string]int{"yearly": 400, "monthly": 4800, "weekly": 20_871}

const cycleDays = 146_097 // 400 years

var weekdays = []string{"su", "mo", "tu", "we", "th", "fr", "sa"} // as time.Weekday

// Dates returns the dates of a rule for something that starts at start, in
// order. The first one is always start itself. There can be very many, so stop
// in time. With from, dates before it can be left out, which saves work.
//
// It ends with an error if the rule cannot be calculated.
func (r *RecurrenceRule) Dates(start, from LocalTime) iter.Seq2[LocalTime, error] {
	return r.walk(start, from, nil)
}

// walk is Dates, and takes the work from what is left for several rules together.
func (r *RecurrenceRule) walk(start, from LocalTime, budget *int) iter.Seq2[LocalTime, error] {
	return func(yield func(LocalTime, error) bool) {
		first, ok := start.clock()
		if !ok || r.RScale != "" && r.RScale != "gregorian" {
			yield("", ErrCannotExpand)
			return
		}
		left := int64(math.MaxInt64)
		if r.Count != nil {
			left = *r.Count - 1
		}
		if start >= from && !yield(start, nil) {
			return
		}
		w := newWalker(r, first)
		if budget != nil {
			w.work = min(w.work, *budget)
			before := w.work
			defer func() { *budget -= before - w.work }()
		}
		if r.Count == nil {
			if t, ok := from.clock(); ok {
				w.skipTo(t)
			}
		}
		last := first
		for left > 0 {
			end, ok := w.next()
			if !ok {
				if w.work <= 0 {
					yield("", ErrCannotExpand)
				}
				return
			}
			for t := range w.found() {
				w.idle = 0
				if w.work--; w.work <= 0 {
					yield("", ErrCannotExpand)
					return
				}
				if !t.After(last) {
					continue // before the start, or a date that "skip" gave twice
				}
				l := LocalTimeOf(t)
				if r.Until != "" && l > r.Until {
					return
				}
				last = t
				if l >= from && !yield(l, nil) {
					return
				}
				if left--; left == 0 {
					return
				}
			}
			if r.Until != "" && LocalTimeOf(end) > r.Until {
				return
			}
		}
	}
}

// walker goes through the periods of a rule. The dates of a period are all its
// days with all the times on them.
type walker struct {
	frequency string
	interval  int64
	skip      string
	weekStart time.Weekday

	byMonth, byWeek, byYearDay, byMonthDay map[int]bool
	byDay                                  []weekday
	nthInYear                              bool
	hours, minutes, seconds                []int // sorted, or nil for all
	positions                              []int64

	first  time.Time // the start of the first period
	period int64     // the next one to look at, counted from the first
	work   int
	idle   int  // periods or days since the last date
	done   bool // there are no dates after the first

	days  []time.Time // that match in this period
	times clock       // that match on each of the days
}

type weekday struct {
	day time.Weekday
	nth int
}

func toSet(list []int64) map[int]bool {
	if list == nil {
		return nil
	}
	set := map[int]bool{}
	for _, n := range list {
		set[int(n)] = true
	}
	return set
}

func toSorted(list []int64, implied int, always bool) []int {
	if list == nil {
		if always {
			return []int{implied}
		}
		return nil
	}
	out := make([]int, 0, len(list))
	for _, n := range list {
		if n < 60 { // leap seconds do not exist here
			out = append(out, int(n))
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func dayOf(s string) time.Weekday { return time.Weekday(max(0, slices.Index(weekdays, s))) }

func newWalker(r *RecurrenceRule, start time.Time) *walker {
	w := &walker{
		frequency: r.Frequency, interval: min(max(r.Interval, 1), maxPart), skip: r.Skip, weekStart: time.Monday, work: maxWork,
		byWeek: toSet(r.ByWeekNo), byYearDay: toSet(r.ByYearDay), byMonthDay: toSet(r.ByMonthDay),
		positions: r.BySetPosition,
	}
	if r.FirstDayOfWeek != "" {
		w.weekStart = dayOf(r.FirstDayOfWeek)
	}
	if r.ByMonth != nil {
		w.byMonth = map[int]bool{}
		for _, m := range r.ByMonth {
			if n, err := strconv.Atoi(m); err == nil { // leap months do not exist here
				w.byMonth[n] = true
			}
		}
	}
	for _, d := range r.ByDay {
		w.byDay = append(w.byDay, weekday{dayOf(d.Day), int(d.NthOfPeriod)})
	}
	level := slices.Index(frequencies, r.Frequency) // yearly is 0
	w.seconds = toSorted(r.BySecond, start.Second(), level < 6)
	w.minutes = toSorted(r.ByMinute, start.Minute(), level < 5)
	w.hours = toSorted(r.ByHour, start.Hour(), level < 4)

	year, month, day := start.Date()
	switch r.Frequency {
	case "weekly":
		if r.ByDay == nil {
			w.byDay = []weekday{{start.Weekday(), 0}}
		}
	case "monthly":
		if r.ByDay == nil && r.ByMonthDay == nil {
			w.byMonthDay = map[int]bool{day: true}
		}
	case "yearly":
		if r.ByYearDay == nil && r.ByMonth == nil && r.ByWeekNo == nil && (r.ByMonthDay != nil || r.ByDay == nil) {
			w.byMonth = map[int]bool{int(month): true}
		}
		w.nthInYear = w.byMonth == nil
		if r.ByYearDay == nil && r.ByMonthDay == nil && r.ByWeekNo == nil && r.ByDay == nil {
			w.byMonthDay = map[int]bool{day: true}
		}
		if r.ByYearDay == nil && r.ByWeekNo != nil && r.ByMonthDay == nil && r.ByDay == nil {
			w.byDay = []weekday{{start.Weekday(), 0}}
		}
	}

	midnight := time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
	switch r.Frequency {
	case "yearly":
		w.first = time.Date(year, 1, 1, 0, 0, 0, 0, time.UTC)
	case "monthly":
		w.first = time.Date(year, month, 1, 0, 0, 0, 0, time.UTC)
	case "weekly":
		w.first = midnight.AddDate(0, 0, -(int(start.Weekday()-w.weekStart)+7)%7)
	case "daily":
		w.first = midnight
	default:
		w.first = start.Truncate(time.Duration(w.size()) * time.Second)
	}
	w.done = w.never()
	return w
}

// never reports whether the steps of a short frequency always pass over the
// hours, minutes and seconds of the rule.
func (w *walker) never() bool {
	if w.seconds != nil && len(w.seconds) == 0 {
		return true // only a leap second
	}
	level := slices.Index(frequencies, w.frequency)
	if level < 4 {
		return false
	}
	// The dates in one period, for "bySetPosition".
	most := int64([]int{len(w.minutes) * len(w.seconds), len(w.seconds), 1}[level-4])
	if w.positions != nil && !slices.ContainsFunc(w.positions, func(p int64) bool { return p >= -most && p <= most }) {
		return true
	}
	day, step := int64(86400), w.interval*w.size()
	for step != 0 { // the greatest common divisor
		day, step = step, day%step
	}
	begin := int64(w.first.Hour()*3600 + w.first.Minute()*60 + w.first.Second())
	all := func(list []int, count int, used bool) []int {
		if !used {
			return []int{0}
		}
		if list != nil {
			return list
		}
		list = make([]int, count)
		for i := range list {
			list[i] = i
		}
		return list
	}
	for _, h := range all(w.hours, 24, true) {
		for _, m := range all(w.minutes, 60, level >= 5) {
			for _, s := range all(w.seconds, 60, level == 6) {
				if (int64(h*3600+m*60+s)-begin)%day == 0 {
					return false
				}
			}
		}
	}
	return true
}

// size is how many seconds a period takes, if that is always the same.
func (w *walker) size() int64 {
	return map[string]int64{"weekly": 7 * 86400, "daily": 86400, "hourly": 3600, "minutely": 60, "secondly": 1}[w.frequency]
}

// lastYear is the last one that a [LocalTime] can have.
const lastYear = 9999

// at returns when a period starts, or false if that is too far away.
func (w *walker) at(period int64) (time.Time, bool) {
	if period > maxPart/w.interval {
		return time.Time{}, false
	}
	n := period * w.interval
	switch w.frequency {
	case "yearly":
		n += int64(w.first.Year())
		return time.Date(int(min(n, lastYear)), 1, 1, 0, 0, 0, 0, time.UTC), n <= lastYear
	case "monthly":
		n += int64(w.first.Year())*12 + int64(w.first.Month()) - 1
		return time.Date(int(min(n/12, lastYear)), time.Month(n%12+1), 1, 0, 0, 0, 0, time.UTC), n/12 <= lastYear
	}
	seconds := n * w.size()
	if seconds > maxPart {
		return time.Time{}, false
	}
	t := time.Unix(w.first.Unix()+seconds, 0).UTC()
	return t, t.Year() <= lastYear
}

// skipTo passes the periods that end before t.
func (w *walker) skipTo(t time.Time) {
	var periods int64
	switch w.frequency {
	case "yearly":
		periods = int64(t.Year() - w.first.Year())
	case "monthly":
		periods = int64(t.Year()-w.first.Year())*12 + int64(t.Month()) - int64(w.first.Month())
	default:
		periods = (t.Unix() - w.first.Unix()) / w.size()
	}
	// One more, because "skip" can move a date to the next month.
	w.period = max(w.period, periods/w.interval-1)
}

// next goes to the next period and returns its start. It returns false after the
// last one, or when it took too much work.
func (w *walker) next() (time.Time, bool) {
	for {
		start, ok := w.at(w.period)
		if !ok || w.done || w.work <= 0 || w.idle > cmp.Or(cycle[w.frequency], cycleDays) {
			return start, false
		}
		w.period++
		w.work--
		if w.size() == 0 || w.size() >= 86400 {
			w.idle++
		}
		w.days = w.days[:0]
		w.times = clock{w.hours, w.minutes, w.seconds}
		year, month, day := start.Date()
		switch w.frequency {
		case "yearly":
			for m := range 12 {
				w.month(year, time.Month(m+1))
			}
		case "monthly":
			w.month(year, month)
		case "weekly":
			for i := range 7 {
				w.day(start.AddDate(0, 0, i))
			}
		case "daily":
			w.day(start)
		default:
			midnight := time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
			if w.day(midnight); len(w.days) == 0 {
				if w.interval*w.size() <= 86400 {
					w.idle++ // no day is left out
				}
				w.passUntil(midnight.AddDate(0, 0, 1))
				continue
			}
			hour := start.Truncate(time.Hour)
			if w.hours != nil && !slices.Contains(w.hours, start.Hour()) {
				w.passUntil(hour.Add(time.Hour))
				continue
			}
			w.times.hours = []int{start.Hour()}
			if w.frequency == "hourly" {
				break
			}
			if w.minutes != nil && !slices.Contains(w.minutes, start.Minute()) {
				w.passUntil(start.Truncate(time.Minute).Add(time.Minute))
				continue
			}
			w.times.minutes = []int{start.Minute()}
			if w.frequency == "minutely" {
				break
			}
			if w.seconds != nil && !slices.Contains(w.seconds, start.Second()) {
				continue
			}
			w.times.seconds = []int{start.Second()}
		}
		if len(w.days) > 1 {
			slices.SortFunc(w.days, time.Time.Compare)
			w.days = slices.Compact(w.days)
		}
		return start, true
	}
}

// passUntil goes to the first period that starts at t or later.
func (w *walker) passUntil(t time.Time) {
	step := w.interval * w.size()
	w.period = max(w.period, (t.Unix()-w.first.Unix()+step-1)/step)
}

// month adds the days of a month that match.
func (w *walker) month(year int, month time.Month) {
	if w.byMonth != nil && !w.byMonth[int(month)] {
		return
	}
	length := monthLength(year, month)
	for d := range length {
		w.day(time.Date(year, month, d+1, 0, 0, 0, 0, time.UTC))
	}
	if w.skip == "" || w.skip == "omit" || w.byMonthDay == nil || w.byWeek != nil || w.byYearDay != nil {
		return
	}
	for d := range w.byMonthDay {
		var t time.Time
		switch {
		case d > length && w.skip == "forward":
			t = time.Date(year, month+1, 1, 0, 0, 0, 0, time.UTC)
		case d > length:
			t = time.Date(year, month, length, 0, 0, 0, 0, time.UTC)
		case d < -length && w.skip == "forward":
			t = time.Date(year, month, 1, 0, 0, 0, 0, time.UTC)
		case d < -length:
			t = time.Date(year, month, 0, 0, 0, 0, 0, time.UTC)
		default:
			continue
		}
		if t.Year() <= lastYear && w.onWeekday(t) {
			w.days = append(w.days, t)
		}
	}
}

func monthLength(year int, month time.Month) int {
	return time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

func yearLength(year int) int { return time.Date(year, 12, 31, 0, 0, 0, 0, time.UTC).YearDay() }

// day adds a day if it matches.
func (w *walker) day(t time.Time) {
	w.work--
	year, month, day := t.Date()
	if year > lastYear || w.byMonth != nil && !w.byMonth[int(month)] {
		return
	}
	if w.byWeek != nil {
		if week, weeks := weekOf(t, w.weekStart); !w.byWeek[week] && !w.byWeek[week-weeks-1] {
			return
		}
	}
	if w.byYearDay != nil && !w.byYearDay[t.YearDay()] && !w.byYearDay[t.YearDay()-yearLength(year)-1] {
		return
	}
	if w.byMonthDay != nil && !w.byMonthDay[day] && !w.byMonthDay[day-monthLength(year, month)-1] {
		return
	}
	if w.onWeekday(t) {
		w.days = append(w.days, t)
	}
}

func (w *walker) onWeekday(t time.Time) bool {
	if w.byDay == nil {
		return true
	}
	place, length := t.Day(), monthLength(t.Year(), t.Month())
	if w.nthInYear {
		place, length = t.YearDay(), yearLength(t.Year())
	}
	for _, d := range w.byDay {
		if d.day == t.Weekday() && (d.nth == 0 || d.nth == (place-1)/7+1 || d.nth == -((length-place)/7+1)) {
			return true
		}
	}
	return false
}

// weekOf returns the number of the week as in ISO 8601, for weeks that start on
// this day, and how many weeks the year of that week has.
func weekOf(t time.Time, start time.Weekday) (week, weeks int) {
	// A week belongs to the year of its fourth day.
	fourth := t.AddDate(0, 0, 3-(int(t.Weekday()-start)+7)%7)
	end := time.Date(fourth.Year(), 12, 31, 0, 0, 0, 0, time.UTC)
	// The last week is the one with the last day that is a fourth day.
	last := end.YearDay() - (int(end.Weekday()-fourth.Weekday())+7)%7
	return (fourth.YearDay()-1)/7 + 1, (last-1)/7 + 1
}

// clock has every combination of these hours, minutes and seconds.
type clock struct{ hours, minutes, seconds []int }

func (c clock) len() int64 {
	return int64(len(c.hours)) * int64(len(c.minutes)) * int64(len(c.seconds))
}

func (c clock) at(i int64) time.Duration {
	s, m := int64(len(c.seconds)), int64(len(c.minutes))
	return time.Duration(c.hours[i/s/m])*time.Hour + time.Duration(c.minutes[i/s%m])*time.Minute + time.Duration(c.seconds[i%s])*time.Second
}

// found returns the dates of this period in order.
func (w *walker) found() iter.Seq[time.Time] {
	return func(yield func(time.Time) bool) {
		times := w.times.len()
		all := int64(len(w.days)) * times
		at := func(i int64) time.Time { return w.days[i/times].Add(w.times.at(i % times)) }
		if w.positions == nil {
			for i := range all {
				if !yield(at(i)) {
					return
				}
			}
			return
		}
		var chosen []int64
		for _, p := range w.positions {
			if p < 0 {
				p += all + 1
			}
			if p >= 1 && p <= all {
				chosen = append(chosen, p-1)
			}
		}
		slices.Sort(chosen)
		for _, i := range slices.Compact(chosen) {
			if !yield(at(i)) {
				return
			}
		}
	}
}
