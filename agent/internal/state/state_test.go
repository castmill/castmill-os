package state

import (
	"testing"
	"time"
)

// How long ago Castmill answered is measured in uptime when it is known: a
// clock moved back can't make an old answer recent, nor an answer from the
// clock's future count.
func TestAnsweredWithin(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	max := 10 * time.Minute
	cases := []struct {
		name string
		rt   *Runtime
		up   float64
		want bool
	}{
		{"recent, by uptime", &Runtime{BackendSeen: now.Add(-time.Minute), BackendSeenUptime: 1000}, 1060, true},
		// The clock was corrected back an hour since: the wall clock says a
		// minute ago, uptime says 70 minutes.
		{"old, the clock moved back", &Runtime{BackendSeen: now.Add(-time.Minute), BackendSeenUptime: 1000}, 5200, false},
		{"uptime unreadable", &Runtime{BackendSeen: now, BackendSeenUptime: 1000}, 0, false},
		{"no uptime recorded: wall clock", &Runtime{BackendOK: now.Add(-time.Minute)}, 5000, true},
		{"no uptime recorded: from the future", &Runtime{BackendSeen: now.Add(time.Hour)}, 5000, false},
		{"never answered", &Runtime{}, 5000, false},
		{"no runtime", nil, 5000, false},
	}
	for _, c := range cases {
		if got := AnsweredWithin(c.rt, c.up, now, max); got != c.want {
			t.Errorf("%s: got %v", c.name, got)
		}
	}
}
