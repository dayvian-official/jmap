package calendars

import (
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// dates returns the first dates of a rule, without the time if that is 9:00. The
// first 9 characters of start are the date, as in iCalendar.
func dates(t *testing.T, rule, start, from string, most int) string {
	t.Helper()
	r := &RecurrenceRule{}
	if err := json.Unmarshal([]byte("{"+rule+"}"), r); err != nil {
		t.Fatal(rule, err)
	}
	if name, text := r.more(); text != "" {
		t.Fatal(rule, name, text)
	}
	var out []string
	for d, err := range r.Dates(LocalTime(start), LocalTime(from)) {
		if err != nil {
			out = append(out, err.Error())
			break
		}
		out = append(out, strings.TrimSuffix(string(d), "T09:00:00"))
		if len(out) == most {
			break
		}
	}
	return strings.Join(out, " ")
}

// TestRules has the examples of RFC 5545, section 3.8.5.3, and of RFC 7529.
func TestRules(t *testing.T) {
	for _, x := range []struct{ rule, start, want string }{
		{`"frequency": "daily", "count": 3`, "1997-09-02", "1997-09-02 1997-09-03 1997-09-04"},
		{`"frequency": "daily", "interval": 10, "count": 5`, "1997-09-02", "1997-09-02 1997-09-12 1997-09-22 1997-10-02 1997-10-12"},
		{`"frequency": "daily", "until": "1997-09-04T00:00:00"`, "1997-09-02", "1997-09-02 1997-09-03"},
		{`"frequency": "daily", "until": "1997-09-04T09:00:00"`, "1997-09-02", "1997-09-02 1997-09-03 1997-09-04"},
		{`"frequency": "yearly", "until": "2000-01-31T14:00:00", "byMonth": ["1"], "byDay": [{"day": "su"}, {"day": "sa"}]`, "1998-01-03", "1998-01-03 1998-01-04 1998-01-10 1998-01-11 1998-01-17 1998-01-18"},
		{`"frequency": "weekly", "interval": 2, "firstDayOfWeek": "su"`, "1997-09-02", "1997-09-02 1997-09-16 1997-09-30 1997-10-14 1997-10-28 1997-11-11"},
		{`"frequency": "weekly", "interval": 2, "count": 8, "firstDayOfWeek": "su", "byDay": [{"day": "tu"}, {"day": "th"}]`, "1997-09-02", "1997-09-02 1997-09-04 1997-09-16 1997-09-18 1997-09-30 1997-10-02"},
		{`"frequency": "monthly", "count": 10, "byDay": [{"day": "fr", "nthOfPeriod": 1}]`, "1997-09-05", "1997-09-05 1997-10-03 1997-11-07 1997-12-05 1998-01-02 1998-02-06"},
		{`"frequency": "monthly", "interval": 2, "count": 10, "byDay": [{"day": "su", "nthOfPeriod": 1}, {"day": "su", "nthOfPeriod": -1}]`, "1997-09-07", "1997-09-07 1997-09-28 1997-11-02 1997-11-30 1998-01-04 1998-01-25"},
		{`"frequency": "monthly", "count": 6, "byDay": [{"day": "mo", "nthOfPeriod": -2}]`, "1997-09-22", "1997-09-22 1997-10-20 1997-11-17 1997-12-22 1998-01-19 1998-02-16"},
		{`"frequency": "monthly", "byMonthDay": [-3]`, "1997-09-28", "1997-09-28 1997-10-29 1997-11-28 1997-12-29 1998-01-29 1998-02-26"},
		{`"frequency": "monthly", "count": 10, "byMonthDay": [1, -1]`, "1997-09-30", "1997-09-30 1997-10-01 1997-10-31 1997-11-01 1997-11-30 1997-12-01"},
		{`"frequency": "monthly", "interval": 18, "count": 10, "byMonthDay": [10, 11, 12, 13, 14, 15]`, "1997-09-10", "1997-09-10 1997-09-11 1997-09-12 1997-09-13 1997-09-14 1997-09-15"},
		{`"frequency": "yearly", "count": 10, "byMonth": ["6", "7"]`, "1997-06-10", "1997-06-10 1997-07-10 1998-06-10 1998-07-10 1999-06-10 1999-07-10"},
		{`"frequency": "yearly", "interval": 3, "count": 10, "byYearDay": [1, 100, 200]`, "1997-01-01", "1997-01-01 1997-04-10 1997-07-19 2000-01-01 2000-04-09 2000-07-18"},
		{`"frequency": "yearly", "byDay": [{"day": "mo", "nthOfPeriod": 20}]`, "1997-05-19", "1997-05-19 1998-05-18 1999-05-17 2000-05-15 2001-05-14 2002-05-20"},
		{`"frequency": "yearly", "byWeekNo": [20], "byDay": [{"day": "mo"}]`, "1997-05-12", "1997-05-12 1998-05-11 1999-05-17 2000-05-15 2001-05-14 2002-05-13"},
		{`"frequency": "yearly", "byMonth": ["3"], "byDay": [{"day": "th"}]`, "1997-03-13", "1997-03-13 1997-03-20 1997-03-27 1998-03-05 1998-03-12 1998-03-19"},
		{`"frequency": "monthly", "byMonthDay": [13], "byDay": [{"day": "fr"}]`, "1997-09-02", "1997-09-02 1998-02-13 1998-03-13 1998-11-13 1999-08-13 2000-10-13"}, // the start is always there
		{`"frequency": "yearly", "interval": 4, "byMonth": ["11"], "byDay": [{"day": "tu"}], "byMonthDay": [2, 3, 4, 5, 6, 7, 8]`, "1996-11-05", "1996-11-05 2000-11-07 2004-11-02 2008-11-04 2012-11-06 2016-11-08"},
		{`"frequency": "monthly", "count": 3, "byDay": [{"day": "tu"}, {"day": "we"}, {"day": "th"}], "bySetPosition": [3]`, "1997-09-04", "1997-09-04 1997-10-07 1997-11-06"},
		{`"frequency": "monthly", "byDay": [{"day": "mo"}, {"day": "tu"}, {"day": "we"}, {"day": "th"}, {"day": "fr"}], "bySetPosition": [-2]`, "1997-09-29", "1997-09-29 1997-10-30 1997-11-27 1997-12-30 1998-01-29 1998-02-26"},
		{`"frequency": "hourly", "interval": 3, "until": "1997-09-02T17:00:00"`, "1997-09-02", "1997-09-02 1997-09-02T12:00:00 1997-09-02T15:00:00"},
		{`"frequency": "minutely", "interval": 90, "count": 4`, "1997-09-02", "1997-09-02 1997-09-02T10:30:00 1997-09-02T12:00:00 1997-09-02T13:30:00"},
		{`"frequency": "daily", "byHour": [16, 9], "byMinute": [0, 40]`, "1997-09-02", "1997-09-02 1997-09-02T09:40:00 1997-09-02T16:00:00 1997-09-02T16:40:00 1997-09-03 1997-09-03T09:40:00"},
		{`"frequency": "weekly", "interval": 2, "count": 4, "byDay": [{"day": "tu"}, {"day": "su"}], "firstDayOfWeek": "mo"`, "1997-08-05", "1997-08-05 1997-08-10 1997-08-19 1997-08-24"},
		{`"frequency": "weekly", "interval": 2, "count": 4, "byDay": [{"day": "tu"}, {"day": "su"}], "firstDayOfWeek": "su"`, "1997-08-05", "1997-08-05 1997-08-17 1997-08-19 1997-08-31"},
		{`"frequency": "monthly", "byMonthDay": [15, 30], "count": 5`, "2007-01-15", "2007-01-15 2007-01-30 2007-02-15 2007-03-15 2007-03-30"},

		// Dates that do not exist.
		{`"frequency": "monthly", "count": 4`, "2014-01-31", "2014-01-31 2014-03-31 2014-05-31 2014-07-31"},
		{`"frequency": "monthly", "skip": "backward", "count": 4`, "2014-01-31", "2014-01-31 2014-02-28 2014-03-31 2014-04-30"},
		{`"frequency": "monthly", "skip": "forward", "count": 4`, "2014-01-31", "2014-01-31 2014-03-01 2014-03-31 2014-05-01"},
		{`"frequency": "monthly", "skip": "forward", "byMonthDay": [1, 30, 31], "count": 6`, "2014-01-31", "2014-01-31 2014-02-01 2014-03-01 2014-03-30 2014-03-31 2014-04-01"},
		{`"frequency": "monthly", "skip": "backward", "byMonthDay": [-31], "count": 4`, "2014-03-01", "2014-03-01 2014-03-31 2014-05-01 2014-05-31"},
		{`"frequency": "yearly", "skip": "forward", "count": 5`, "2016-02-29", "2016-02-29 2017-03-01 2018-03-01 2019-03-01 2020-02-29"},
		{`"frequency": "yearly", "skip": "backward", "count": 5`, "2016-02-29", "2016-02-29 2017-02-28 2018-02-28 2019-02-28 2020-02-29"},
		{`"frequency": "yearly", "count": 4`, "2016-02-29", "2016-02-29 2020-02-29 2024-02-29 2028-02-29"},
		{`"frequency": "yearly", "byYearDay": [366], "skip": "forward", "count": 3`, "2016-12-31", "2016-12-31 2020-12-31 2024-12-31"},

		// The example of the draft: 1 January 2027 is in the last week of 2026.
		{`"frequency": "yearly", "byWeekNo": [-1], "byDay": [{"day": "fr"}], "count": 3`, "2027-01-01", "2027-01-01 2027-12-31 2028-12-29"},
	} {
		if got := dates(t, x.rule, x.start+"T09:00:00", "", 6); got != x.want {
			t.Errorf("%s from %s\n got %s\nwant %s", x.rule, x.start, got, x.want)
		}
	}
}

// TestRuleLimits has rules that give nothing, or far too much.
func TestRuleLimits(t *testing.T) {
	begin := time.Now()
	for rule, want := range map[string]string{
		`"frequency": "yearly", "byMonth": ["2"], "byMonthDay": [30]`:                  "2026-01-01T00:00:00",
		`"frequency": "yearly", "byMonth": ["2"], "byMonthDay": [30], "count": 2`:      "2026-01-01T00:00:00",
		`"frequency": "secondly", "byMonth": ["2"], "byMonthDay": [30]`:                "2026-01-01T00:00:00",
		`"frequency": "secondly", "interval": 60, "bySecond": [1]`:                     "2026-01-01T00:00:00",
		`"frequency": "yearly", "interval": 9007199254740991`:                          "2026-01-01T00:00:00",
		`"frequency": "secondly", "interval": 9007199254740991`:                        "2026-01-01T00:00:00",
		`"frequency": "yearly", "interval": 7000`:                                      "2026-01-01T00:00:00 9026-01-01T00:00:00",
		`"frequency": "daily", "bySetPosition": [9007199254740991, -9007199254740991]`: "2026-01-01T00:00:00",
		`"frequency": "monthly", "rscale": "hebrew"`:                                   ErrCannotExpand.Error(),
		`"frequency": "minutely", "bySecond": [60], "count": 2`:                        "2026-01-01T00:00:00",
		`"frequency": "hourly", "interval": 25, "byMonth": ["2"], "byMonthDay": [30]`:  "2026-01-01T00:00:00 " + ErrCannotExpand.Error(),
		`"frequency": "secondly", "count": 9007199254740991, "bySetPosition": [2]`:     "2026-01-01T00:00:00",
		`"frequency": "yearly", "byMonth": ["5L"], "count": 2`:                         "2026-01-01T00:00:00",
	} {
		if got := dates(t, rule, "2026-01-01T00:00:00", "", 3); got != want {
			t.Errorf("%s\n got %s\nwant %s", rule, got, want)
		}
	}
	// A search far from the start does not go through all dates before it.
	for _, rule := range []string{`"frequency": "secondly"`, `"frequency": "minutely", "interval": 7`, `"frequency": "daily"`} {
		if got := dates(t, rule, "0001-01-01T00:00:00", "2026-01-01T00:00:00", 1); !strings.HasPrefix(got, "2026-01-01") {
			t.Errorf("%s: %s", rule, got)
		}
	}
	if d := time.Since(begin); d > 5*time.Second {
		t.Errorf("it took %v", d)
	}
}

// slow follows the text of the standard, for rules with whole hours only.
func slow(r *RecurrenceRule, start time.Time, until time.Time) (out []LocalTime) {
	w := newWalker(r, start) // for the implied parts
	in := func(set map[int]bool, n, end int) bool { return set == nil || set[n] || set[n-end-1] }
	var period time.Time
	next := func(t time.Time) time.Time {
		switch n := int(w.interval); r.Frequency {
		case "yearly":
			return t.AddDate(n, 0, 0)
		case "monthly":
			return t.AddDate(0, n, 0)
		case "weekly":
			return t.AddDate(0, 0, 7*n)
		case "daily":
			return t.AddDate(0, 0, n)
		default:
			return t.Add(time.Duration(n) * time.Hour)
		}
	}
	out = append(out, LocalTimeOf(start))
	for period = w.first; !period.After(until); period = next(period) {
		one := *w
		one.interval = 1
		end := map[string]time.Time{"yearly": period.AddDate(1, 0, 0), "monthly": period.AddDate(0, 1, 0), "weekly": period.AddDate(0, 0, 7), "daily": period.AddDate(0, 0, 1), "hourly": period.Add(time.Hour)}[r.Frequency]
		var found []time.Time
		for t := period; t.Before(end); t = t.Add(time.Hour) {
			week, weeks := weekOf(t, w.weekStart)
			if (w.byMonth == nil || w.byMonth[int(t.Month())]) && in(w.byWeek, week, weeks) && in(w.byYearDay, t.YearDay(), yearLength(t.Year())) &&
				in(w.byMonthDay, t.Day(), monthLength(t.Year(), t.Month())) && w.onWeekday(t) && (w.hours == nil || slices.Contains(w.hours, t.Hour())) {
				found = append(found, t)
			}
		}
		for i, t := range found {
			if (r.BySetPosition == nil || slices.Contains(r.BySetPosition, int64(i+1)) || slices.Contains(r.BySetPosition, int64(i-len(found)))) && t.After(start) {
				out = append(out, LocalTimeOf(t))
			}
		}
	}
	return out
}

func FuzzRule(f *testing.F) {
	f.Add(uint8(0), uint8(1), uint16(3), int8(2), int8(-1), int8(20), int8(5), uint8(9), int8(1), uint32(1000))
	f.Fuzz(func(t *testing.T, frequency, interval uint8, parts uint16, day, nth, week, month int8, hour uint8, position int8, from uint32) {
		r := &RecurrenceRule{Frequency: frequencies[frequency%5], Interval: int64(interval%5) + 1}
		has := func(bit int) bool { return parts>>bit&1 == 1 }
		in := func(n int8, most int) int64 { // not 0
			v := int64(n) % int64(most)
			if v == 0 {
				return 1
			}
			return v
		}
		if has(0) {
			r.ByDay = []NDay{{Day: weekdays[in(day, 7)&3]}, {Day: weekdays[4]}}
			if has(1) {
				r.ByDay[0].NthOfPeriod = in(nth, 6)
			}
		}
		if has(2) {
			r.ByMonthDay = []int64{in(day, 32), in(nth, 32)}
		}
		if has(3) {
			r.ByMonth = []string{fmt.Sprint((int(month)&15)%12 + 1), "2"}
		}
		if has(4) {
			r.ByWeekNo = []int64{in(week, 54)}
		}
		if has(5) {
			r.ByYearDay = []int64{in(week, 100), in(day, 100)}
		}
		if has(6) {
			r.ByHour = []int64{int64(hour % 24), 7}
		}
		if has(7) {
			r.BySetPosition = []int64{in(position, 5), in(nth, 5)}
		}
		if has(8) {
			r.FirstDayOfWeek = "su"
		}
		start := time.Date(2023, 1, 31, 9, 0, 0, 0, time.UTC).AddDate(0, 0, int(from>>16)%800)
		until := start.AddDate(3, 0, 0)
		want := slow(r, start, until)
		after := LocalTimeOf(start.AddDate(0, 0, int(from&0xffff)%900))
		want = slices.DeleteFunc(want, func(l LocalTime) bool { return l < after || l > LocalTimeOf(until) })
		var got []LocalTime
		for d, err := range r.Dates(LocalTimeOf(start), after) {
			if err != nil {
				raw, _ := json.Marshal(r)
				t.Fatal(string(raw), start, after, err)
			}
			if d > LocalTimeOf(until) {
				break
			}
			got = append(got, d)
		}
		if !slices.Equal(got, want) {
			raw, _ := json.Marshal(r)
			t.Fatalf("%s from %v\n got %v\nwant %v", raw, start, got[:min(len(got), 20)], want[:min(len(want), 20)])
		}
	})
}
