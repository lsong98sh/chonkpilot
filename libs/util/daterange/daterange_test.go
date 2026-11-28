package daterange_test

import (
	"testing"
	"time"

	"github.com/lsong98sh/chonkpilot-util/daterange"
)

func TestParse(t *testing.T) {
	cases := []struct {
		name             string
		from, to         string
		wantFrom, wantTo time.Time
	}{
		{"both empty", "", "", time.Time{}, time.Time{}},
		{"both set", "2026-01-01", "2026-01-31",
			time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
			time.Date(2026, 1, 31, 23, 59, 59, 999999999, time.UTC)},
		{"only from", "2026-03-05", "", time.Date(2026, 3, 5, 0, 0, 0, 0, time.UTC), time.Time{}},
		{"only to", "", "2026-03-05", time.Time{}, time.Date(2026, 3, 5, 23, 59, 59, 999999999, time.UTC)},
		{"trim spaces", " 2026-01-01 ", "\t2026-01-02 ", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
			time.Date(2026, 1, 2, 23, 59, 59, 999999999, time.UTC)},
	}
	for _, c := range cases {
		got, err := daterange.Parse(c.from, c.to)
		if err != nil {
			t.Errorf("%s: Parse(%q, %q) unexpected error: %v", c.name, c.from, c.to, err)
			continue
		}
		if !got.From.Equal(c.wantFrom) {
			t.Errorf("%s: From = %v, want %v", c.name, got.From, c.wantFrom)
		}
		if !got.To.Equal(c.wantTo) {
			t.Errorf("%s: To = %v, want %v", c.name, got.To, c.wantTo)
		}
	}
}

func TestParseInvalid(t *testing.T) {
	cases := [][2]string{
		{"2026/01/01", ""},
		{"", "2026-13-01"},
		{"2026-01-01T00:00:00Z", ""},
		{"bad", "bad"},
	}
	for _, c := range cases {
		if _, err := daterange.Parse(c[0], c[1]); err == nil {
			t.Errorf("Parse(%q, %q) want error", c[0], c[1])
		}
	}
}

func TestRangeContains(t *testing.T) {
	r, err := daterange.Parse("2026-01-01", "2026-01-31")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	cases := []struct {
		name string
		t    time.Time
		want bool
	}{
		{"at from", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), true},
		{"at to bound", time.Date(2026, 1, 31, 23, 59, 59, 999999999, time.UTC), true},
		{"before from", time.Date(2025, 12, 31, 23, 59, 59, 0, time.UTC), false},
		{"after to", time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC), false},
		{"middle", time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC), true},
	}
	for _, c := range cases {
		if got := r.Contains(c.t); got != c.want {
			t.Errorf("%s: Contains(%v) = %v, want %v", c.name, c.t, got, c.want)
		}
	}
}

func TestRangeContainsUnbounded(t *testing.T) {
	var zero daterange.Range
	if !zero.Contains(time.Date(1900, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Error("zero Range should contain any time in the past")
	}
	if !zero.Contains(time.Date(2999, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Error("zero Range should contain any time in the future")
	}
	from, err := daterange.Parse("2026-01-01", "")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if from.Contains(time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Error("from-only range should reject earlier time")
	}
	if !from.Contains(time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Error("from-only range should accept later time")
	}
	to, err := daterange.Parse("", "2026-01-01")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if to.Contains(time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)) {
		t.Error("to-only range should reject later time")
	}
}
