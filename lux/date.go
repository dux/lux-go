package lux

import (
	"database/sql/driver"
	"fmt"
	"strings"
	"time"
)

// Date is a calendar date with no time and no zone: a `date` column, "2006-01-02" in JSON and
// API params. Use it for dates people mean as days (an invoice date, a due date), which a
// time.Time would move across midnight in another zone. The zero Date is "no date": JSON null,
// String "".
type Date struct {
	t time.Time // midnight UTC; the zero time for the zero Date
}

const dateLayout = "2006-01-02"

// NewDate is the date y-m-d; out-of-range values normalize like time.Date (Feb 30 is Mar 2).
func NewDate(y int, m time.Month, d int) Date {
	return Date{time.Date(y, m, d, 0, 0, 0, 0, time.UTC)}
}

// DateOf is the calendar date of t in t's own location: DateOf(t.In(zagreb)) is the Zagreb day.
func DateOf(t time.Time) Date {
	y, m, d := t.Date()
	return NewDate(y, m, d)
}

// ParseDate reads "2006-01-02"; "" is the zero Date.
func ParseDate(s string) (Date, error) {
	if s == "" {
		return Date{}, nil
	}
	t, err := time.Parse(dateLayout, s)
	if err != nil {
		return Date{}, fmt.Errorf("lux: date %q is not YYYY-MM-DD", s)
	}
	return Date{t}, nil
}

func (d Date) IsZero() bool          { return d.t.IsZero() }
func (d Date) Year() int             { return d.t.Year() }
func (d Date) Month() time.Month     { return d.t.Month() }
func (d Date) Day() int              { return d.t.Day() }
func (d Date) YearDay() int          { return d.t.YearDay() }
func (d Date) Weekday() time.Weekday { return d.t.Weekday() }

// String is "2006-01-02", "" for the zero Date.
func (d Date) String() string {
	if d.IsZero() {
		return ""
	}
	return d.t.Format(dateLayout)
}

// Format formats the date's midnight with a time layout ("02.01.2006.").
func (d Date) Format(layout string) string { return d.t.Format(layout) }

// In is the date's midnight in loc: the start of that day there.
func (d Date) In(loc *time.Location) time.Time {
	return time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, loc)
}

func (d Date) Before(u Date) bool { return d.t.Before(u.t) }
func (d Date) After(u Date) bool  { return d.t.After(u.t) }
func (d Date) Equal(u Date) bool  { return d.t.Equal(u.t) }

// Compare is -1, 0 or +1 as d is before, equal to or after u.
func (d Date) Compare(u Date) int { return d.t.Compare(u.t) }

// Sub is the number of days from u to d.
func (d Date) Sub(u Date) int { return int(d.t.Sub(u.t).Hours() / 24) }

func (d Date) AddDays(n int) Date { return Date{d.t.AddDate(0, 0, n)} }

// AddMonths moves n months and clamps to the month's last day, like Ruby's Date#>>: Jan 31 plus
// one month is Feb 28 (29 in a leap year), not Mar 3 as time.AddDate gives.
func (d Date) AddMonths(n int) Date {
	y, m, day := d.t.Date()
	first := time.Date(y, m+time.Month(n), 1, 0, 0, 0, 0, time.UTC)
	if last := first.AddDate(0, 1, -1).Day(); day > last {
		day = last
	}
	return NewDate(first.Year(), first.Month(), day)
}

// AddYears is AddMonths(12*n): Feb 29 plus one year is Feb 28.
func (d Date) AddYears(n int) Date { return d.AddMonths(12 * n) }

// MarshalJSON is "2006-01-02", null for the zero Date.
func (d Date) MarshalJSON() ([]byte, error) {
	if d.IsZero() {
		return []byte("null"), nil
	}
	return []byte(`"` + d.String() + `"`), nil
}

// UnmarshalJSON takes "2006-01-02"; null and "" are the zero Date.
func (d *Date) UnmarshalJSON(b []byte) error {
	s := string(b)
	if s == "null" {
		*d = Date{}
		return nil
	}
	if len(s) < 2 || s[0] != '"' || s[len(s)-1] != '"' {
		return fmt.Errorf("lux: date %s is not a string", s)
	}
	v, err := ParseDate(s[1 : len(s)-1])
	if err != nil {
		return err
	}
	*d = v
	return nil
}

func (d Date) MarshalText() ([]byte, error) { return []byte(d.String()), nil }

func (d *Date) UnmarshalText(b []byte) error {
	v, err := ParseDate(string(b))
	if err != nil {
		return err
	}
	*d = v
	return nil
}

// Value stores "2006-01-02"; the zero Date stores 0001-01-01 like a zero time.Time (a nullable
// column takes *Date).
func (d Date) Value() (driver.Value, error) {
	return d.t.Format(dateLayout), nil
}

// Scan reads a date column (a time.Time from the driver, or its text).
func (d *Date) Scan(src any) error {
	switch v := src.(type) {
	case nil:
		*d = Date{}
		return nil
	case time.Time:
		*d = DateOf(v)
		return nil
	case string:
		return d.scanText(v)
	case []byte:
		return d.scanText(string(v))
	}
	return fmt.Errorf("lux: can't scan %T into a Date", src)
}

func (d *Date) scanText(s string) error {
	if len(s) > len(dateLayout) {
		s = s[:len(dateLayout)] // "2026-01-31 00:00:00" from a timestamp cast
	}
	v, err := ParseDate(strings.TrimSpace(s))
	if err != nil {
		return err
	}
	*d = v
	return nil
}
