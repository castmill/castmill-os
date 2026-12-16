package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/castmill/castmill-os/agent/internal/api"
	"github.com/castmill/castmill-os/agent/internal/config"
	"github.com/castmill/castmill-os/agent/internal/session"
)

// fakeSystemd counts restarts of the display session; every restart is a
// new run of it.
type fakeSystemd struct {
	mu       sync.Mutex
	restarts int
	state    string
	sys      string
	fail     error  // restarts fail with it
	onReset  func() // called once, during the next reset of the session's start counter
}

func (f *fakeSystemd) RestartUnit(_ context.Context, unit string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return f.fail
	}
	if unit == sessionUnit {
		f.restarts++
	}
	return nil
}
func (f *fakeSystemd) InvocationID(context.Context, string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return fmt.Sprintf("run-%d", f.restarts), nil
}
func (f *fakeSystemd) ResetFailedUnit(_ context.Context, unit string) error {
	f.mu.Lock()
	hook := f.onReset
	if unit == sessionUnit {
		f.onReset = nil
	}
	f.mu.Unlock()
	if hook != nil && unit == sessionUnit {
		hook()
	}
	return nil
}
func (f *fakeSystemd) Reboot(context.Context) error { return nil }
func (f *fakeSystemd) UnitActive(context.Context, string) (string, error) {
	return f.state, nil
}
func (f *fakeSystemd) FailedUnits(context.Context) ([]string, error) { return nil, nil }
func (f *fakeSystemd) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.restarts
}

// twoOutputs gives the test system two connected 1080p outputs.
func twoOutputs(t *testing.T, sys string) {
	t.Helper()
	for _, c := range []string{"Virtual-1", "Virtual-2"} {
		dir := filepath.Join(sys, "sys/class/drm/card0-"+c)
		os.MkdirAll(dir, 0o755)
		os.WriteFile(filepath.Join(dir, "status"), []byte("connected\n"), 0o644)
		os.WriteFile(filepath.Join(dir, "modes"), []byte("1920x1080\n"), 0o644)
	}
}

func machineID(t *testing.T, cfg *config.Agent) string {
	t.Helper()
	var id string
	eventually(t, "machine id", 5*time.Second, func() bool {
		// Without an identity service the agent keeps its ID in the fallback file.
		for _, name := range []string{"machine-id", "machine-id.fallback"} {
			if b, err := os.ReadFile(filepath.Join(cfg.StateDir(), name)); err == nil {
				if id = strings.TrimSpace(string(b)); id != "" {
					return true
				}
			}
		}
		return false
	})
	return id
}

func wallFromLayout() []api.Wall {
	return []api.Wall{{Grid: "2x1", Outputs: []string{"Virtual-1", "Virtual-2"}}}
}

func wallLayout(host string, revision int) map[string]any {
	return map[string]any{"host": host, "revision": revision,
		"walls": []any{map[string]any{"grid": "2x1", "outputs": []string{"Virtual-1", "Virtual-2"}, "bezel": []int{40, 0}}}}
}

func TestDisplaysFromCastmill(t *testing.T) {
	cfg, sys := setup(t, "http://127.0.0.1:1")
	twoOutputs(t, sys)
	sd := &fakeSystemd{state: "active", sys: sys}
	start(t, &Agent{Cfg: cfg, SysRoot: sys, Systemd: sd, displayTrialTime: 3 * time.Second})
	p := dialPlayer(t, cfg.PlayerSocketPath(), "Virtual-1")
	host := machineID(t, cfg)

	rep := p.call("displays")["data"].(map[string]any)
	if rep["host"] != host || len(rep["outputs"].([]any)) != 2 || len(rep["walls"].([]any)) != 0 {
		t.Fatalf("report: %v", rep)
	}
	first := rep["outputs"].([]any)[0].(map[string]any)
	if first["name"] != "Virtual-1" || first["connected"] != true || first["mode"] != "1920x1080" || first["device"] != true {
		t.Fatalf("output: %v", first)
	}

	// Refused without changing anything: another PC's layout, an invalid wall.
	if r := p.callArgs("set_displays", wallLayout("someone-else", 1)); r["ok"] == true {
		t.Fatal("a layout for another device was accepted")
	}
	bad := wallLayout(host, 1)
	bad["walls"] = []any{map[string]any{"grid": "2x1", "outputs": []string{"Virtual-1", "HDMI-A-9"}}}
	if r := p.callArgs("set_displays", bad); r["ok"] == true || !strings.Contains(r["error"].(string), "HDMI-A-9") {
		t.Fatalf("invalid wall: %v", r)
	}
	if sd.count() != 0 || len(session.LoadDisplay(cfg.DisplayConfigPath()).Walls) != 0 {
		t.Fatal("a refused layout changed something")
	}

	// A player of the old session connects while the restart is under way:
	// after it was asked for, before the session has a new run.
	var late *fakePlayer
	sd.mu.Lock()
	sd.onReset = func() {
		late = dialPlayer(t, cfg.PlayerSocketPath(), "Virtual-1")
		late.call("timezone") // answered: its hello has been handled
	}
	sd.mu.Unlock()

	// A wall goes on trial: saved with its modes fixed, session restarted.
	if r := p.callArgs("set_displays", wallLayout(host, 1)); r["ok"] != true {
		t.Fatalf("set_displays: %v", r)
	}
	d := session.LoadDisplay(cfg.DisplayConfigPath())
	if len(d.Walls) != 1 || d.Outputs["Virtual-2"].Mode != "1920x1080" {
		t.Fatalf("display.json: %+v", d)
	}
	// A player of the old session doesn't confirm it: not before the restart,
	// not after it, and not with a call that was on its way (a second
	// connection of the old player's, made before the restart).
	stale := dialPlayer(t, cfg.PlayerSocketPath(), "Virtual-1")
	if rep := stale.call("displays")["data"].(map[string]any); rep["trial"] != true || rep["revision"] != float64(1) {
		t.Fatalf("on trial: %v", rep)
	}
	eventually(t, "session restart", 5*time.Second, func() bool { return sd.count() == 1 })
	time.Sleep(20 * time.Millisecond)
	for _, old := range []*fakePlayer{p, stale} {
		if rep := old.call("displays")["data"].(map[string]any); rep["trial"] != true {
			t.Fatalf("a player of the old session confirmed the layout: %v", rep)
		}
	}
	stale.conn.Close()
	p.conn.Close()
	if late != nil {
		if rep := late.call("displays")["data"].(map[string]any); rep["trial"] != true {
			t.Fatalf("a player that connected during the restart confirmed the layout: %v", rep)
		}
		late.conn.Close()
	} else {
		t.Fatal("no player connected during the restart")
	}
	p = dialPlayer(t, cfg.PlayerSocketPath(), "Virtual-1")
	eventually(t, "confirmed", 5*time.Second, func() bool {
		rep = p.call("displays")["data"].(map[string]any)
		return rep["trial"] != true
	})
	second := rep["outputs"].([]any)[1].(map[string]any)
	if len(rep["walls"].([]any)) != 1 || second["device"] != false {
		t.Fatalf("confirmed: %v", rep)
	}
	if _, err := os.Stat(filepath.Join(cfg.StateDir(), "display-trial.json")); !os.IsNotExist(err) {
		t.Fatal("the trial file is still there")
	}

	// A late, older message is ignored.
	if r := p.callArgs("set_displays", map[string]any{"host": host, "revision": 1, "walls": []any{}}); r["ok"] == true {
		t.Fatal("a stale revision was accepted")
	}

	// Identify: the wall's player gets a mark per screen, at its place.
	if r := p.callArgs("identify", map[string]any{"outputs": map[string]int{"Virtual-1": 1, "Virtual-2": 2}}); r["ok"] != true {
		t.Fatalf("identify: %v", r)
	}
	eventually(t, "marks", 5*time.Second, func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return len(p.marks) == 1 && len(p.marks[0]) == 2
	})
	p.mu.Lock()
	m2 := p.marks[0][1].(map[string]any)
	p.mu.Unlock()
	if m2["n"] != float64(2) || m2["x"] != float64(1960) || m2["w"] != float64(1920) || m2["h"] != float64(1080) {
		t.Fatalf("mark: %v", m2)
	}

	// Clearing the wall starts a player on Virtual-2 too. It never loads
	// the device app: the wall comes back, and the revision stays used.
	if r := p.callArgs("set_displays", map[string]any{"host": host, "revision": 2, "walls": []any{}}); r["ok"] != true {
		t.Fatalf("clear: %v", r)
	}
	eventually(t, "restart for the trial", 5*time.Second, func() bool { return sd.count() == 2 })
	p.conn.Close()
	p = dialPlayer(t, cfg.PlayerSocketPath(), "Virtual-1")
	p.call("displays")
	eventually(t, "revert", 10*time.Second, func() bool { return sd.count() == 3 })
	rep = p.call("displays")["data"].(map[string]any)
	errs := rep["errors"].([]any)
	if len(rep["walls"].([]any)) != 1 || rep["revision"] != float64(1) || rep["trial"] == true ||
		rep["undone"] != float64(2) || len(errs) != 1 || !strings.Contains(errs[0].(string), "Virtual-2") {
		t.Fatalf("after the revert: %v", rep)
	}
	if r := p.callArgs("set_displays", map[string]any{"host": host, "revision": 2, "walls": []any{}}); r["ok"] == true {
		t.Fatal("the undone revision was accepted again")
	}
}

func TestDisplayTrialSurvivesRestart(t *testing.T) {
	cfg, sys := setup(t, "http://127.0.0.1:1")
	twoOutputs(t, sys)
	// A wall was on trial when the device lost power: display.json has it,
	// the trial file has the layout before it.
	wall := session.LoadDisplay(cfg.DisplayConfigPath())
	wall.Walls = wallFromLayout()
	if err := session.SaveDisplay(cfg.DisplayConfigPath(), wall); err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(cfg.StateDir(), 0o755)
	trial := displayTrial{Revision: 5, Previous: session.Display{}, PreviousRevision: 4}
	if err := config.WriteJSONAtomic(filepath.Join(cfg.StateDir(), "display-trial.json"), trial, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := config.WriteJSONAtomic(filepath.Join(cfg.StateDir(), "display-revisions.json"),
		displayRevisions{Accepted: 5, Running: 5}, 0o644); err != nil {
		t.Fatal(err)
	}
	// At boot the session hasn't started: it is not restarted.
	sd := &fakeSystemd{state: "inactive"}
	start(t, &Agent{Cfg: cfg, SysRoot: sys, Systemd: sd})
	p := dialPlayer(t, cfg.PlayerSocketPath(), "Virtual-1")
	rep := p.call("displays")["data"].(map[string]any)
	if len(rep["walls"].([]any)) != 0 || rep["revision"] != float64(4) || len(rep["errors"].([]any)) != 1 {
		t.Fatalf("report: %v", rep)
	}
	if len(session.LoadDisplay(cfg.DisplayConfigPath()).Walls) != 0 || sd.count() != 0 {
		t.Fatal("the layout before the trial was not restored quietly")
	}
	var r displayRevisions
	if err := config.ReadJSON(filepath.Join(cfg.StateDir(), "display-revisions.json"), &r); err != nil || r.Accepted != 5 {
		t.Fatalf("revisions: %+v, %v", r, err)
	}
}

func TestDisplayUndoIsRetried(t *testing.T) {
	cfg, sys := setup(t, "http://127.0.0.1:1")
	twoOutputs(t, sys)
	sd := &fakeSystemd{state: "active", sys: sys}
	start(t, &Agent{Cfg: cfg, SysRoot: sys, Systemd: sd, displayTrialTime: 2 * time.Second})
	p := dialPlayer(t, cfg.PlayerSocketPath(), "Virtual-1")
	host := machineID(t, cfg)
	setFail := func(err error) {
		sd.mu.Lock()
		sd.fail = err
		sd.mu.Unlock()
	}
	trialFile := filepath.Join(cfg.StateDir(), "display-trial.json")

	if r := p.callArgs("set_displays", wallLayout(host, 1)); r["ok"] != true {
		t.Fatalf("set_displays: %v", r)
	}
	eventually(t, "session restart", 5*time.Second, func() bool { return sd.count() == 1 })

	// Nobody confirms, and the session can't be restarted for the undo: the
	// trial stays, on disk too, until the restart works.
	setFail(errors.New("systemd is busy"))
	eventually(t, "layout file restored", 10*time.Second, func() bool {
		return len(session.LoadDisplay(cfg.DisplayConfigPath()).Walls) == 0
	})
	time.Sleep(300 * time.Millisecond)
	if rep := p.call("displays")["data"].(map[string]any); rep["trial"] != true {
		t.Fatalf("the trial ended although the session still shows its layout: %v", rep)
	}
	if _, err := os.Stat(trialFile); err != nil {
		t.Fatal("the trial file is gone:", err)
	}
	if r := p.callArgs("set_displays", wallLayout(host, 2)); r["ok"] == true {
		t.Fatal("a new layout was accepted during an undo")
	}
	setFail(nil)
	eventually(t, "undo finished", 5*time.Second, func() bool {
		rep := p.call("displays")["data"].(map[string]any)
		return sd.count() == 2 && rep["trial"] != true && rep["revision"] == float64(0) && len(rep["errors"].([]any)) == 1
	})
	if _, err := os.Stat(trialFile); !os.IsNotExist(err) {
		t.Fatal("the trial file is still there")
	}

	// The session can't be restarted for a new layout: undone at once.
	setFail(errors.New("systemd is busy"))
	if r := p.callArgs("set_displays", wallLayout(host, 3)); r["ok"] != true {
		t.Fatalf("set_displays: %v", r)
	}
	eventually(t, "layout file restored", 5*time.Second, func() bool {
		return len(session.LoadDisplay(cfg.DisplayConfigPath()).Walls) == 0
	})
	setFail(nil)
	eventually(t, "undo finished", 5*time.Second, func() bool {
		rep := p.call("displays")["data"].(map[string]any)
		errs := rep["errors"].([]any)
		return rep["trial"] != true && len(errs) == 1 && strings.Contains(errs[0].(string), "could not be restarted")
	})
}

// Without a connection to systemd the agent can't restart the display
// session: it takes no layout, and a trial found at start stays on disk.
func TestDisplaysWithoutUnitControl(t *testing.T) {
	cfg, sys := setup(t, "http://127.0.0.1:1")
	twoOutputs(t, sys)
	os.MkdirAll(cfg.StateDir(), 0o755)
	trialFile := filepath.Join(cfg.StateDir(), "display-trial.json")
	trial := displayTrial{Revision: 5, Previous: session.Display{}, PreviousRevision: 4}
	if err := config.WriteJSONAtomic(trialFile, trial, 0o644); err != nil {
		t.Fatal(err)
	}
	start(t, &Agent{Cfg: cfg, SysRoot: sys, displayTrialTime: time.Second})
	p := dialPlayer(t, cfg.PlayerSocketPath(), "Virtual-1")
	host := machineID(t, cfg)

	if r := p.callArgs("set_displays", wallLayout(host, 9)); r["ok"] == true {
		t.Fatal("a layout was taken without a way to restart the session")
	}
	// Nor with revisions that can't be read: the counter isn't taken for 0.
	revisions := filepath.Join(cfg.StateDir(), "display-revisions.json")
	if err := os.WriteFile(revisions, []byte("{broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	a := &Agent{Cfg: cfg}
	if _, err := a.loadDisplayRevisions(); err == nil {
		t.Fatal("broken revisions were read as the initial state")
	}
	if rep := p.call("displays")["data"].(map[string]any); len(rep["errors"].([]any)) == 0 {
		t.Fatalf("unreadable revisions not reported: %v", rep)
	}
	os.Remove(revisions)
	time.Sleep(300 * time.Millisecond)
	if rep := p.call("displays")["data"].(map[string]any); rep["trial"] != true {
		t.Fatalf("the trial ended without restarting the session: %v", rep)
	}
	if _, err := os.Stat(trialFile); err != nil {
		t.Fatal("the trial file is gone:", err)
	}
}

// A trial that left the display session failed: the undo restarts it, or
// the screens would stay dark with the restored layout on disk.
func TestDisplayUndoRestartsFailedSession(t *testing.T) {
	cfg, sys := setup(t, "http://127.0.0.1:1")
	twoOutputs(t, sys)
	os.MkdirAll(cfg.StateDir(), 0o755)
	trialFile := filepath.Join(cfg.StateDir(), "display-trial.json")
	trial := displayTrial{Revision: 5, Previous: session.Display{}, PreviousRevision: 4}
	if err := config.WriteJSONAtomic(trialFile, trial, 0o644); err != nil {
		t.Fatal(err)
	}
	sd := &fakeSystemd{state: "failed", sys: sys}
	start(t, &Agent{Cfg: cfg, SysRoot: sys, Systemd: sd})
	eventually(t, "restart of the failed session", 5*time.Second, func() bool { return sd.count() == 1 })
	eventually(t, "trial file removed", 5*time.Second, func() bool {
		_, err := os.Stat(trialFile)
		return os.IsNotExist(err)
	})
}

// A trial file that can't be read: there was a trial, but not what to go
// back to. No layout is taken, and the file stays.
func TestDisplayTrialUnreadable(t *testing.T) {
	cfg, sys := setup(t, "http://127.0.0.1:1")
	twoOutputs(t, sys)
	os.MkdirAll(cfg.StateDir(), 0o755)
	trialFile := filepath.Join(cfg.StateDir(), "display-trial.json")
	if err := os.WriteFile(trialFile, []byte("{broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	sd := &fakeSystemd{state: "active", sys: sys}
	start(t, &Agent{Cfg: cfg, SysRoot: sys, Systemd: sd})
	p := dialPlayer(t, cfg.PlayerSocketPath(), "Virtual-1")
	host := machineID(t, cfg)
	if r := p.callArgs("set_displays", wallLayout(host, 1)); r["ok"] == true || !strings.Contains(r["error"].(string), "unreadable") {
		t.Fatalf("set_displays: %v", r)
	}
	if rep := p.call("displays")["data"].(map[string]any); len(rep["errors"].([]any)) != 1 {
		t.Fatalf("report: %v", rep)
	}
	if _, err := os.Stat(trialFile); err != nil {
		t.Fatal("the trial file is gone:", err)
	}
}
