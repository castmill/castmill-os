package maintenance

import (
	"testing"
	"time"

	"github.com/castmill/castmill-os/agent/internal/api"
)

func at(day time.Weekday, hh, mm int) time.Time {
	// 2026-11-22 is a Sunday.
	base := time.Date(2026, 11, 22, hh, mm, 0, 0, time.UTC)
	return base.AddDate(0, 0, int(day))
}

func TestIn(t *testing.T) {
	tests := []struct {
		name string
		ws   []api.Window
		t    time.Time
		want bool
	}{
		{"default inside", nil, at(time.Monday, 3, 30), true},
		{"default before", nil, at(time.Monday, 2, 59), false},
		{"default end exclusive", nil, at(time.Monday, 5, 0), false},
		{"midnight cross late", []api.Window{{Start: "23:00", End: "02:00"}}, at(time.Tuesday, 23, 30), true},
		{"midnight cross early", []api.Window{{Start: "23:00", End: "02:00"}}, at(time.Wednesday, 1, 59), true},
		{"midnight cross outside", []api.Window{{Start: "23:00", End: "02:00"}}, at(time.Wednesday, 2, 0), false},
		{"day filter match", []api.Window{{Days: []string{"sun"}, Start: "10:00", End: "11:00"}}, at(time.Sunday, 10, 15), true},
		{"day filter miss", []api.Window{{Days: []string{"sun"}, Start: "10:00", End: "11:00"}}, at(time.Monday, 10, 15), false},
		// Saturday 23:00 -> Sunday 02:00: Sunday 01:00 belongs to Saturday's window.
		{"day filter cross midnight", []api.Window{{Days: []string{"sat"}, Start: "23:00", End: "02:00"}}, at(time.Sunday, 1, 0), true},
		{"day filter cross midnight wrong day", []api.Window{{Days: []string{"sat"}, Start: "23:00", End: "02:00"}}, at(time.Saturday, 1, 0), false},
		{"whole day", []api.Window{{Start: "00:00", End: "00:00"}}, at(time.Friday, 13, 0), true},
		{"invalid ignored", []api.Window{{Start: "25:00", End: "02:00"}}, at(time.Friday, 1, 0), false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := In(tc.ws, tc.t); got != tc.want {
				t.Fatalf("In(%v, %v) = %v, want %v", tc.ws, tc.t, got, tc.want)
			}
		})
	}
}

func TestValidate(t *testing.T) {
	if err := Validate([]api.Window{{Start: "03:00", End: "05:00", Days: []string{"Mon"}}}); err != nil {
		t.Fatal(err)
	}
	for _, w := range []api.Window{{Start: "3", End: "05:00"}, {Start: "03:00", End: "05:60"}, {Start: "01:00", End: "02:00", Days: []string{"monday"}}} {
		if Validate([]api.Window{w}) == nil {
			t.Fatalf("expected error for %+v", w)
		}
	}
}

func TestShouldActivate(t *testing.T) {
	madrid, err := time.LoadLocation("Europe/Madrid")
	if err != nil {
		t.Skip("no tzdata:", err)
	}
	// 02:30 UTC = 03:30 in Madrid (CET, winter).
	now := time.Date(2026, 11, 23, 2, 30, 0, 0, time.UTC)
	p := Policy{Location: madrid, TimeTrusted: true}
	if d := ShouldActivate(p, now); !d.Activate {
		t.Fatalf("expected activation inside local window: %+v", d)
	}
	p.Location = time.UTC
	if d := ShouldActivate(p, now); d.Activate {
		t.Fatalf("02:30 UTC is outside the UTC window: %+v", d)
	}
	p.TimeTrusted = false
	p.Location = madrid
	if d := ShouldActivate(p, now); d.Activate {
		t.Fatal("must not activate with untrusted time")
	}
	p.ActivatePolicy = api.ActivateNow
	if d := ShouldActivate(p, now); !d.Activate {
		t.Fatal("apply-now must win even with untrusted time")
	}
	noon := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)
	p = Policy{Location: time.UTC, TimeTrusted: true, ActivatePolicy: api.ActivateSecurity, SecurityPolicy: "24h",
		InstalledAt: noon.Add(-25 * time.Hour)}
	if d := ShouldActivate(p, noon); !d.Activate {
		t.Fatalf("security release past deadline should activate: %+v", d)
	}
	p.InstalledAt = noon.Add(-time.Hour)
	if d := ShouldActivate(p, noon); d.Activate {
		t.Fatal("security release within deadline waits for the window")
	}
}

func TestNextStart(t *testing.T) {
	madrid, err := time.LoadLocation("Europe/Madrid")
	if err != nil {
		t.Skip("no tzdata")
	}
	at := func(s string) time.Time {
		v, err := time.ParseInLocation("2006-01-02 15:04", s, madrid)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, c := range []struct {
		ws          []api.Window
		after, want string
	}{
		// Activated at 03:10 in the default window: the first start 12 h later
		// is the next night's.
		{nil, "2026-12-10 15:10", "2026-12-11 03:00"},
		// "Update now" at 23:00: 12 h later is 11:00, so the night after.
		{nil, "2026-12-11 11:00", "2026-12-12 03:00"},
		// Exactly at a start.
		{nil, "2026-12-11 03:00", "2026-12-11 03:00"},
		// Only on Sundays (2026-12-13 is a Sunday).
		{[]api.Window{{Days: []string{"sun"}, Start: "02:00", End: "04:00"}}, "2026-12-10 15:00", "2026-12-13 02:00"},
		// Two windows: the earlier start wins.
		{[]api.Window{{Start: "22:00", End: "23:00"}, {Start: "03:00", End: "04:00"}}, "2026-12-10 15:00", "2026-12-10 22:00"},
	} {
		if got := NextStart(c.ws, madrid, at(c.after)); !got.Equal(at(c.want)) {
			t.Errorf("NextStart(%v, %s) = %s, want %s", c.ws, c.after, got, c.want)
		}
	}
	// "24:00" on Sundays is Monday 00:00 (2026-12-13 is a Sunday), not Sunday's.
	sun24 := []api.Window{{Days: []string{"sun"}, Start: "24:00", End: "02:00"}}
	if got := NextStart(sun24, madrid, at("2026-12-13 00:00")); !got.Equal(at("2026-12-14 00:00")) {
		t.Errorf("Sunday 24:00 from Sunday midnight: %s", got)
	}
	if got := NextStart(sun24, madrid, at("2026-12-14 00:00")); !got.Equal(at("2026-12-14 00:00")) {
		t.Errorf("Sunday 24:00 from Monday midnight: %s", got)
	}
	if got := NextStart([]api.Window{{Start: "bad", End: "x"}}, madrid, at("2026-12-10 15:00")); !got.IsZero() {
		t.Errorf("invalid windows: %s", got)
	}
}

// A window with Start == End is the whole day for In, so NextStart has it
// begin at midnight, not at the Start written: a retry or a trial's end
// isn't put off to later in a day whose window is already open.
func TestNextStartOfAWholeDayWindow(t *testing.T) {
	ws := []api.Window{{Days: []string{"mon"}, Start: "15:00", End: "15:00"}}
	sun := time.Date(2026, 11, 22, 20, 0, 0, 0, time.UTC) // a Sunday
	got := NextStart(ws, time.UTC, sun)
	if want := time.Date(2026, 11, 23, 0, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Fatalf("got %s, want %s", got, want)
	}
	if !In(ws, got) || In(ws, got.Add(-time.Minute)) {
		t.Fatal("NextStart and In disagree on where the window begins")
	}
	// Inside that window: the next one is a week later.
	if got := NextStart(ws, time.UTC, got.Add(16*time.Hour)); !got.Equal(time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("next after the open window: %s", got)
	}
}

// Wherever NextStart says a window begins, In says it is open.
func TestNextStartIsInAWindow(t *testing.T) {
	sets := [][]api.Window{
		{{Start: "03:00", End: "05:00"}},
		{{Start: "22:00", End: "02:00", Days: []string{"fri"}}},
		{{Start: "24:00", End: "01:00", Days: []string{"sat"}}},
		{{Start: "09:30", End: "09:30", Days: []string{"tue", "thu"}}},
		{{Start: "00:00", End: "00:00"}},
		{{Start: "24:00", End: "24:00", Days: []string{"sun"}}},
	}
	start := time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC)
	for _, ws := range sets {
		for h := 0; h < 24*8; h += 5 {
			from := start.Add(time.Duration(h) * time.Hour)
			n := NextStart(ws, time.UTC, from)
			if n.IsZero() || n.Before(from) || !In(ws, n) {
				t.Fatalf("%+v from %s: NextStart %s (In %v)", ws, from, n, In(ws, n))
			}
		}
	}
}

// Spring forward (Madrid, 2026-03-29, and New York, 2026-03-08, both
// 02:00 -> 03:00; Go moves a time in the gap forward in one and backward
// in the other): a window inside the skipped hour doesn't happen that day;
// one that the gap cuts opens when the clock jumps. NextStart and In agree.
func TestNextStartOverASpringForward(t *testing.T) {
	for _, z := range []struct {
		zone string
		day  int // of March 2026
	}{{"Europe/Madrid", 29}, {"America/New_York", 8}} {
		t.Run(z.zone, func(t *testing.T) { springForward(t, z.zone, z.day) })
	}
}

func springForward(t *testing.T, zone string, day int) {
	loc, err := time.LoadLocation(zone)
	if err != nil {
		t.Skip("no tzdata")
	}
	before := time.Date(2026, 3, day-1, 12, 0, 0, 0, loc)
	in := []api.Window{{Start: "02:00", End: "03:00"}}
	if got, want := NextStart(in, loc, before), time.Date(2026, 3, day+1, 2, 0, 0, 0, loc); !got.Equal(want) {
		t.Fatalf("window in the skipped hour: got %s, want %s", got, want)
	}
	cut := []api.Window{{Start: "02:30", End: "04:00"}}
	got := NextStart(cut, loc, before)
	if want := time.Date(2026, 3, day, 3, 0, 0, 0, loc); !got.Equal(want) || !In(cut, got) {
		t.Fatalf("window cut by the gap: got %s, want %s", got, want)
	}
	for _, ws := range [][]api.Window{in, cut, {{Start: "01:00", End: "05:00"}}, {{Start: "02:15", End: "02:15"}}} {
		for h := 0; h < 72; h++ {
			from := before.Add(time.Duration(h) * time.Hour)
			if n := NextStart(ws, loc, from); n.IsZero() || n.Before(from) || !In(ws, n.In(loc)) {
				t.Fatalf("%+v from %s: NextStart %s", ws, from, n)
			}
		}
	}
}

// Fall back (New York 2026-11-01 and Madrid 2026-10-25): a start in the
// repeated hour happens twice; the window opens at the first (Go's
// time.Date picks the second in some zones).
func TestNextStartOverAFallBack(t *testing.T) {
	for _, z := range []struct {
		zone        string
		month       time.Month
		day         int
		start       string
		wantUTCHour int
	}{
		{"America/New_York", time.November, 1, "01:30", 5}, // 01:30 EDT
		{"Europe/Madrid", time.October, 25, "02:30", 0},    // 02:30 CEST
	} {
		loc, err := time.LoadLocation(z.zone)
		if err != nil {
			t.Skip("no tzdata")
		}
		ws := []api.Window{{Start: z.start, End: "04:00"}}
		got := NextStart(ws, loc, time.Date(2026, z.month, z.day-1, 12, 0, 0, 0, loc))
		if want := time.Date(2026, z.month, z.day, z.wantUTCHour, 30, 0, 0, time.UTC); !got.Equal(want) {
			t.Errorf("%s: got %s (%s), want %s", z.zone, got, got.UTC(), want)
		}
		if !In(ws, got.In(loc)) || In(ws, got.Add(-time.Minute).In(loc)) {
			t.Errorf("%s: NextStart and In disagree at %s", z.zone, got)
		}
	}
}
