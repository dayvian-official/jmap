package jmap

import (
	"encoding/json/v2"
	"fmt"
	"strings"
	"time"
)

// UTCDate is a moment in UTC, such as "2026-12-23T09:30:00Z". Use a pointer
// for one that may be null.
type UTCDate struct{ time.Time }

// MarshalJSON implements [json.Marshaler].
func (d UTCDate) MarshalJSON() ([]byte, error) {
	return json.Marshal(d.UTC().Format(time.RFC3339Nano))
}

// UnmarshalJSON implements [json.Unmarshaler].
func (d *UTCDate) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil || !strings.HasSuffix(s, "Z") {
		return fmt.Errorf("%q is not a date in UTC", s)
	}
	d.Time = t.UTC()
	return nil
}

// Date is a moment with the time zone it was written in, such as
// "2026-12-23T10:30:00+01:00".
type Date struct{ time.Time }

// MarshalJSON implements [json.Marshaler].
func (d Date) MarshalJSON() ([]byte, error) {
	return json.Marshal(d.Format(time.RFC3339Nano))
}

// UnmarshalJSON implements [json.Unmarshaler].
func (d *Date) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil || strings.ToUpper(s) != s {
		return fmt.Errorf("%q is not a date", s)
	}
	d.Time = t
	return nil
}
