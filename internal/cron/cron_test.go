package cron

import (
	"testing"
	"time"
	_ "time/tzdata"
)

func TestNext(t *testing.T) {
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	const f = "2006-01-02 15:04"
	for _, c := range []struct{ expr, from, want string }{
		{"*/5 * * * *", "2026-12-23 10:02", "2026-12-23 10:05"},
		{"*/5 * * * *", "2026-12-23 10:05", "2026-12-23 10:10"}, // after, not at
		{"26 10 23 12 *", "2026-12-23 10:00", "2026-12-23 10:26"},
		{"0 9 * * 1-5", "2026-12-25 09:00", "2026-12-28 09:00"}, // Friday to Monday
		{"0 9 * * mon-fri", "2026-12-26 00:00", "2026-12-28 09:00"},
		{"0 0 * * 7", "2026-12-23 10:00", "2026-12-27 00:00"},
		{"0 8 1 * 1", "2026-12-23 10:00", "2026-12-28 08:00"}, // either day will do
		{"0 8 1 * *", "2026-12-23 10:00", "2027-01-01 08:00"},
		{"0 8 29 2 *", "2026-12-23 10:00", "2028-02-29 08:00"},
		{"15,45 6-8/2 * * *", "2026-12-23 06:50", "2026-12-23 08:15"},
		// The clocks go forward on 28 March 2027 at 2:00, and back on 31
		// October 2027 at 3:00.
		{"0 9 * * *", "2027-03-27 10:00", "2027-03-28 09:00"},
		{"30 2 * * *", "2027-03-27 10:00", "2027-03-29 02:30"},
		{"0 9 * * *", "2027-10-30 10:00", "2027-10-31 09:00"},
	} {
		s, err := Parse(c.expr)
		if err != nil {
			t.Errorf("%s: %v", c.expr, err)
			continue
		}
		from, _ := time.ParseInLocation(f, c.from, berlin)
		if got := s.Next(from).Format(f); got != c.want {
			t.Errorf("%s after %s: %s, want %s", c.expr, c.from, got, c.want)
		}
	}
	for _, bad := range []string{"", "* * * *", "60 * * * *", "* * 0 * *", "*/0 * * * *", "5-1 * * * *", "x * * * *"} {
		if _, err := Parse(bad); err == nil {
			t.Errorf("%q parses", bad)
		}
	}
	s, _ := Parse("0 0 31 2 *")
	if got := s.Next(time.Now()); !got.IsZero() {
		t.Errorf("31 February is %v", got)
	}
}
