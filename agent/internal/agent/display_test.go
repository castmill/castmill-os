package agent

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/castmill/castmill-os/agent/internal/config"
	"github.com/castmill/castmill-os/agent/internal/display"
	"github.com/castmill/castmill-os/agent/internal/session"
	"github.com/castmill/castmill-os/agent/internal/state"
)

func (p *fakePlayer) callArgs(method string, args map[string]any) map[string]any {
	p.t.Helper()
	p.mu.Lock()
	p.seq++
	id := fmt.Sprint(p.seq)
	p.mu.Unlock()
	p.send(map[string]any{"type": "call", "id": id, "method": method, "args": args})
	var r map[string]any
	eventually(p.t, "reply to "+method, 5*time.Second, func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		r = p.replies[id]
		return r != nil
	})
	return r
}

func TestDeviceSchedule(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	defer backend.Close()
	cfg, sys := setup(t, backend.URL)
	// The schedule only runs on a trusted clock.
	if err := os.WriteFile(filepath.Join(cfg.Paths.RunDir, "time-from-backend"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	start(t, &Agent{Cfg: cfg, SysRoot: sys})
	p := dialPlayer(t, cfg.PlayerSocketPath(), "Virtual-1")

	display := func() (state.DisplayState, bool) {
		rt, err := state.LoadRuntime(cfg.RuntimeStatePath())
		if err != nil {
			return state.DisplayState{}, false
		}
		d, ok := rt.Display["Virtual-1"]
		return d, ok
	}

	// Off every day at midnight, never on: the display is off now. The test
	// system has no CEC or DDC/CI, so only the state changes.
	off := `{"on":[],"off":[{"hours":0,"minutes":0,"weekDays":["ALL"]}]}`
	if r := p.callArgs("set_timers", map[string]any{"timers": off}); r["ok"] != true {
		t.Fatalf("set_timers: %v", r)
	}
	eventually(t, "display off", 10*time.Second, func() bool {
		d, ok := display()
		return ok && d.Power == state.PowerOff && d.Method == "none" && d.Error != ""
	})
	var saved displaySchedules
	if err := config.ReadJSON(filepath.Join(cfg.StateDir(), "display-schedule.json"), &saved); err != nil ||
		len(saved.Outputs["Virtual-1"].Off) != 1 {
		t.Fatalf("schedule not saved: %+v, %v", saved, err)
	}

	// Bad input is rejected.
	if r := p.callArgs("set_timers", map[string]any{"timers": `{"on":[{"hours":25}]}`}); r["ok"] == true {
		t.Fatal("invalid timers accepted")
	}

	// Removing the schedule switches the display back on, then leaves it alone.
	if r := p.callArgs("set_timers", map[string]any{"timers": ""}); r["ok"] != true {
		t.Fatalf("set_timers: %v", r)
	}
	eventually(t, "schedule removed", 10*time.Second, func() bool {
		d, ok := display()
		return !ok || d.Power == state.PowerOn
	})
}

func TestSetPowerWall(t *testing.T) {
	dir := t.TempDir()
	a := &Agent{display: &display.Controller{SysRoot: dir, DevRoot: dir}}
	// No display on the wall can be switched: the same as a single display
	// without CEC or DDC/CI, retried rarely.
	if _, err := a.setPower([]string{"HDMI-A-1", "HDMI-A-2"}, false); !errors.Is(err, display.ErrUnsupported) {
		t.Fatalf("got %v", err)
	}
	if _, err := a.setPower([]string{"HDMI-A-1"}, false); !errors.Is(err, display.ErrUnsupported) {
		t.Fatalf("got %v", err)
	}
	// One display unsupported, the other failing: retried sooner.
	unsupported := fmt.Errorf("HDMI-A-1: %w", display.ErrUnsupported)
	failed := errors.New("HDMI-A-2: cec: no reply")
	if err := wallPowerError(2, []error{unsupported, failed}); err == nil || errors.Is(err, display.ErrUnsupported) {
		t.Fatalf("mixed: got %v", err)
	}
	if err := wallPowerError(2, []error{unsupported}); err == nil || errors.Is(err, display.ErrUnsupported) {
		t.Fatalf("in part: got %v", err)
	}
	if err := wallPowerError(2, nil); err != nil {
		t.Fatal(err)
	}
}

func TestScheduleWall(t *testing.T) {
	cfg, sys := setup(t, "http://127.0.0.1:1")
	if err := os.WriteFile(filepath.Join(cfg.Paths.RunDir, "time-from-backend"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(sys, "sys/class/drm/card0-Virtual-2")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "status"), []byte("connected\n"), 0o644)
	off, err := display.ParseTimers(`{"on":[],"off":[{"hours":0,"minutes":0,"weekDays":["ALL"]}]}`)
	if err != nil {
		t.Fatal(err)
	}
	a := &Agent{Cfg: cfg, SysRoot: sys, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		display:      &display.Controller{SysRoot: sys, DevRoot: sys},
		schedules:    map[string]display.Timers{"Virtual-1": off, "Virtual-2": off},
		displayPower: map[string]*state.DisplayState{}}

	// The session runs a 2x1 wall: Virtual-2 follows Virtual-1's schedule.
	layout := filepath.Join(sys, session.LayoutFile)
	os.MkdirAll(filepath.Dir(layout), 0o755)
	wall := session.Layout{Owner: map[string]string{"Virtual-1": "Virtual-1", "Virtual-2": "Virtual-1"}}
	if err := session.SaveLayout(layout, wall); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	a.applySchedules(now)
	if p := a.displayPower["Virtual-1"]; p == nil || p.Power != state.PowerOff {
		t.Fatalf("wall: %+v", p)
	}
	if p := a.displayPower["Virtual-2"]; p != nil {
		t.Fatalf("the wall's second display ran its own schedule: %+v", p)
	}

	// Wall cleared: Virtual-2's own schedule applies, and Virtual-1 is
	// switched again although its cached state hasn't changed.
	os.Remove(layout)
	later := now.Add(time.Minute)
	a.applySchedules(later)
	if p := a.displayPower["Virtual-2"]; p == nil || p.Power != state.PowerOff {
		t.Fatalf("cleared: %+v", p)
	}
	if p := a.displayPower["Virtual-1"]; !p.Since.Equal(later.UTC()) {
		t.Fatalf("Virtual-1 not switched again: %+v", p)
	}
}
