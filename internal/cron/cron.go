// Package cron finds when a cron expression next matches, in local time.
package cron

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Schedule is a parsed five-field expression: minute, hour, day of the month,
// month, day of the week.
type Schedule struct {
	minute, hour, dom, month, dow uint64 // bit n: value n matches
	anyDom, anyDow                bool
}

var names = map[string]int{
	"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6, "jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12,
	"sun": 0, "mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6,
}

func Parse(expr string) (Schedule, error) {
	f := strings.Fields(expr)
	if len(f) != 5 {
		return Schedule{}, fmt.Errorf("%q has %d fields, want 5", expr, len(f))
	}
	var s Schedule
	for i, p := range []struct {
		to       *uint64
		min, max int
	}{{&s.minute, 0, 59}, {&s.hour, 0, 23}, {&s.dom, 1, 31}, {&s.month, 1, 12}, {&s.dow, 0, 7}} {
		m, err := field(f[i], p.min, p.max)
		if err != nil {
			return Schedule{}, fmt.Errorf("%q: %w", expr, err)
		}
		*p.to = m
	}
	if s.dow&(1<<7) != 0 {
		s.dow |= 1 // 7 is Sunday too
	}
	s.anyDom, s.anyDow = strings.HasPrefix(f[2], "*"), strings.HasPrefix(f[4], "*")
	return s, nil
}

func field(text string, lo, hi int) (mask uint64, err error) {
	for _, part := range strings.Split(text, ",") {
		span, stepText, stepped := strings.Cut(part, "/")
		step := 1
		if stepped {
			if step, err = strconv.Atoi(stepText); err != nil || step < 1 {
				return 0, fmt.Errorf("bad step in %q", part)
			}
		}
		from, to := lo, hi
		if span != "*" {
			a, b, ranged := strings.Cut(span, "-")
			if from, err = value(a); err != nil {
				return 0, err
			}
			to = from
			if ranged {
				if to, err = value(b); err != nil {
					return 0, err
				}
			} else if stepped {
				to = hi
			}
		}
		if from < lo || to > hi || from > to {
			return 0, fmt.Errorf("%q is outside %d-%d", part, lo, hi)
		}
		for n := from; n <= to; n += step {
			mask |= 1 << n
		}
	}
	return mask, nil
}

func value(s string) (int, error) {
	if n, ok := names[strings.ToLower(s)]; ok {
		return n, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("bad value %q", s)
	}
	return n, nil
}

// Next is the first match after t, in t's location. A time the clocks skip
// doesn't match. It is zero when there is none within five years.
func (s Schedule) Next(t time.Time) time.Time {
	has := func(mask uint64, n int) bool { return mask&(1<<n) != 0 }
	for i := range 5 * 366 {
		day := time.Date(t.Year(), t.Month(), t.Day()+i, 12, 0, 0, 0, t.Location())
		dom, dow := has(s.dom, day.Day()), has(s.dow, int(day.Weekday()))
		if ok := dom && dow || !s.anyDom && !s.anyDow && (dom || dow); !ok || !has(s.month, int(day.Month())) {
			continue
		}
		for h := range 24 {
			if !has(s.hour, h) {
				continue
			}
			for m := range 60 {
				if !has(s.minute, m) {
					continue
				}
				at := time.Date(day.Year(), day.Month(), day.Day(), h, m, 0, 0, t.Location())
				if at.Hour() == h && at.Minute() == m && at.After(t) {
					return at
				}
			}
		}
	}
	return time.Time{}
}
