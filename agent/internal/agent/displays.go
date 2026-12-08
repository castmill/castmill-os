package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/castmill/castmill-os/agent/internal/api"
	"github.com/castmill/castmill-os/agent/internal/config"
	"github.com/castmill/castmill-os/agent/internal/playerlink"
	"github.com/castmill/castmill-os/agent/internal/session"
	"github.com/castmill/castmill-os/agent/internal/telemetry"
)

// Video walls set up from Castmill (ADR-0013). Castmill's device app hands
// the layout it received on the device channel to the kiosk shell, which
// forwards it here (set_displays). A new layout runs on trial: every player
// it starts has to load the device app, which asks for "displays" when it
// starts. If one doesn't in time, the last confirmed layout comes back.

const (
	sessionUnit = "castmill-session.service"
	// How long the players of a new layout have to load the device app.
	displayTrialTime = 90 * time.Second
	identifySeconds  = 30
)

// displayLayout is the "displays" message of the device channel.
type displayLayout struct {
	Host     string     `json:"host"`
	Revision int64      `json:"revision"`
	Walls    []api.Wall `json:"walls"`
}

// DisplayOutput describes one connector in a displays report.
type DisplayOutput struct {
	Name      string `json:"name"`
	Connected bool   `json:"connected"`
	Mode      string `json:"mode,omitempty"`
	// Device: the output runs its own player, a Castmill device. False for
	// the outputs a wall takes, except its first.
	Device bool `json:"device"`
}

// DisplaysReport is what the device app reports to Castmill.
type DisplaysReport struct {
	Host     string          `json:"host"`
	Revision int64           `json:"revision"` // of the layout that runs
	Outputs  []DisplayOutput `json:"outputs"`
	Walls    []api.Wall      `json:"walls"`
	Errors   []string        `json:"errors"`
	// Trial: the layout is not confirmed yet.
	Trial bool `json:"trial,omitempty"`
}

// displayRevisions is kept in the state directory.
type displayRevisions struct {
	// Accepted is the highest revision ever accepted. It never goes down,
	// so a message that arrives late can't undo a newer change.
	Accepted int64 `json:"accepted"`
	// Running is the revision of the layout in display.json.
	Running int64 `json:"running"`
	// Error is why the last change was undone.
	Error string `json:"error,omitempty"`
}

// displayTrial exists while a layout is on trial. It holds what to go back to.
type displayTrial struct {
	Revision         int64           `json:"revision"`
	Previous         session.Display `json:"previous"`
	PreviousRevision int64           `json:"previous_revision"`

	// Not saved: a restart during a trial restores Previous.
	started time.Time
	pending map[string]bool // players that haven't loaded the device app yet
}

func (a *Agent) displayRevisionsPath() string {
	return filepath.Join(a.Cfg.StateDir(), "display-revisions.json")
}

func (a *Agent) displayTrialPath() string {
	return filepath.Join(a.Cfg.StateDir(), "display-trial.json")
}

func (a *Agent) loadDisplayRevisions() displayRevisions {
	var r displayRevisions
	_ = config.ReadJSON(a.displayRevisionsPath(), &r)
	return r
}

// restoreDisplayTrial runs when the agent starts: a trial that was never
// confirmed (the agent restarted or the device rebooted during it) goes
// back to the last confirmed layout before the display session starts.
func (a *Agent) restoreDisplayTrial(ctx context.Context) {
	var t displayTrial
	if config.ReadJSON(a.displayTrialPath(), &t) != nil {
		return
	}
	a.Log.Warn("display layout was on trial when the agent stopped; restoring the last confirmed one", "revision", t.Revision)
	a.revertDisplays(ctx, &t, "the device restarted before the layout was confirmed")
}

// revertDisplays restores the layout a trial replaced and restarts the
// display session if it runs.
func (a *Agent) revertDisplays(ctx context.Context, t *displayTrial, why string) {
	if err := session.SaveDisplay(a.Cfg.DisplayConfigPath(), t.Previous); err != nil {
		a.Log.Error("restore display layout", "err", err)
		return // keep the trial file: tried again at the next start
	}
	r := a.loadDisplayRevisions()
	r.Running = t.PreviousRevision
	r.Error = fmt.Sprintf("layout %d undone: %s", t.Revision, why)
	if err := config.WriteJSONAtomic(a.displayRevisionsPath(), r, 0o644); err != nil {
		a.Log.Error("display revisions", "err", err)
	}
	if err := os.Remove(a.displayTrialPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		a.Log.Error("display trial", "err", err)
	}
	a.restartSession(ctx, true)
}

// restartSession restarts the display session. It is a deliberate restart:
// it must not count towards the start limits that reboot the device or
// restart the session on crash loops. onlyIfRunning leaves a session that
// hasn't started yet (boot) alone.
func (a *Agent) restartSession(ctx context.Context, onlyIfRunning bool) {
	if a.Systemd == nil {
		return
	}
	if onlyIfRunning {
		st, err := a.Systemd.UnitActive(ctx, sessionUnit)
		if err != nil {
			a.Log.Warn("display session state unknown; restarting it", "err", err)
		} else if st != "active" && st != "activating" {
			a.Log.Info("display session not running; it starts with the restored layout", "state", st)
			return
		}
	}
	_ = a.Systemd.ResetFailedUnit(ctx, sessionUnit)
	for _, c := range session.Connectors(a.SysRoot) {
		_ = a.Systemd.ResetFailedUnit(ctx, "castmill-player@"+c+".service") // fails if never started
	}
	if err := a.Systemd.RestartUnit(ctx, sessionUnit); err != nil {
		a.Log.Error("restart display session", "err", err)
	}
}

// setDisplays applies a layout from Castmill.
func (a *Agent) setDisplays(ctx context.Context, args json.RawMessage) error {
	var in displayLayout
	if err := json.Unmarshal(args, &in); err != nil {
		return fmt.Errorf("set_displays: %w", err)
	}
	if in.Host != a.machineID {
		return errors.New("set_displays: the layout is for another device")
	}
	a.displayMu.Lock()
	defer a.displayMu.Unlock()
	r := a.loadDisplayRevisions()
	if in.Revision <= r.Accepted {
		return fmt.Errorf("set_displays: revision %d is not newer than %d", in.Revision, r.Accepted)
	}

	path := a.Cfg.DisplayConfigPath()
	current := session.LoadDisplay(path)
	next := session.LoadDisplay(path) // a second copy: the outputs map is shared otherwise
	next.Walls = in.Walls
	for _, w := range next.Walls {
		session.FixModes(a.SysRoot, &next, w)
	}
	connectors := session.Connectors(a.SysRoot)
	l := session.Plan(a.SysRoot, connectors, next)
	if len(l.Errors) > 0 {
		return errors.New("set_displays: " + strings.Join(l.Errors, "; "))
	}

	// What to go back to: the last confirmed layout, also when this change
	// replaces one that is still on trial.
	t := &displayTrial{Revision: in.Revision, Previous: current, PreviousRevision: r.Running}
	if a.displayTrial != nil {
		t.Previous, t.PreviousRevision = a.displayTrial.Previous, a.displayTrial.PreviousRevision
	}
	t.started = time.Now()
	t.pending = map[string]bool{}
	for player, connected := range l.PlayerConnected(telemetry.ConnectedOutputs(a.SysRoot)) {
		if connected {
			t.pending[player] = true
		}
	}
	// The trial and the revision are on disk before the layout changes.
	if err := config.WriteJSONAtomic(a.displayTrialPath(), t, 0o644); err != nil {
		return fmt.Errorf("set_displays: %w", err)
	}
	r.Accepted, r.Running, r.Error = in.Revision, in.Revision, ""
	if err := config.WriteJSONAtomic(a.displayRevisionsPath(), r, 0o644); err != nil {
		return fmt.Errorf("set_displays: %w", err)
	}
	if err := session.SaveDisplay(path, next); err != nil {
		return fmt.Errorf("set_displays: %w", err)
	}
	a.displayTrial = t
	a.Log.Info("display layout on trial", "revision", in.Revision, "walls", len(in.Walls))
	// After the reply has reached the player: the restart stops it.
	time.AfterFunc(time.Second, func() { a.restartSession(context.WithoutCancel(ctx), false) })
	return nil
}

// displaysReport answers "displays". A call from a player that started
// after a trial began shows that it loaded the device app.
func (a *Agent) displaysReport(output string) DisplaysReport {
	a.displayMu.Lock()
	defer a.displayMu.Unlock()
	if t := a.displayTrial; t != nil && t.pending[output] && a.player.Since(output).After(t.started) {
		delete(t.pending, output)
		if len(t.pending) == 0 {
			a.confirmDisplays(t)
		}
	}

	d := session.LoadDisplay(a.Cfg.DisplayConfigPath())
	l := a.layout()
	connected := telemetry.ConnectedOutputs(a.SysRoot)
	r := a.loadDisplayRevisions()
	rep := DisplaysReport{Host: a.machineID, Revision: r.Running, Walls: []api.Wall{},
		Errors: append([]string{}, l.Errors...), Trial: a.displayTrial != nil}
	if r.Error != "" {
		rep.Errors = append(rep.Errors, r.Error)
	}
	for _, w := range l.Walls {
		rep.Walls = append(rep.Walls, w.Wall)
	}
	for _, name := range session.Connectors(a.SysRoot) {
		o := DisplayOutput{Name: name, Connected: connected[name], Device: l.Owner[name] == name}
		if mode := d.Outputs[name].Mode; mode != "" && mode != "preferred" && mode != "current" {
			o.Mode = mode
		} else if o.Connected {
			o.Mode = session.PreferredMode(a.SysRoot, name)
		}
		rep.Outputs = append(rep.Outputs, o)
	}
	return rep
}

func (a *Agent) confirmDisplays(t *displayTrial) {
	if err := os.Remove(a.displayTrialPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		a.Log.Error("display trial", "err", err)
	}
	a.displayTrial = nil
	a.Log.Info("display layout confirmed", "revision", t.Revision)
}

// displayTrialLoop undoes a layout whose players didn't load the device app
// in time.
func (a *Agent) displayTrialLoop(ctx context.Context) {
	tick := time.NewTicker(a.displayTrialTime / 30)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		a.displayMu.Lock()
		t := a.displayTrial
		if t != nil && len(t.pending) == 0 {
			a.confirmDisplays(t) // no screen connected: nothing to wait for
		} else if t != nil && time.Since(t.started) > a.displayTrialTime {
			var missing []string
			for p := range t.pending {
				missing = append(missing, p)
			}
			sort.Strings(missing)
			a.Log.Warn("display layout not confirmed; restoring the last confirmed one", "revision", t.Revision, "missing", missing)
			a.displayTrial = nil
			a.revertDisplays(ctx, t, fmt.Sprintf("no player on %s within %s",
				strings.Join(missing, ", "), a.displayTrialTime.Round(time.Second)))
		}
		a.displayMu.Unlock()
	}
}

// identifyDisplays has players draw numbers on the given outputs for a
// while: {"outputs": {"HDMI-A-1": 1, "HDMI-A-2": 2}}. Outputs of a wall are
// drawn by the wall's player, one number per screen.
func (a *Agent) identifyDisplays(args json.RawMessage) error {
	var in struct {
		Outputs map[string]int `json:"outputs"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return fmt.Errorf("identify: %w", err)
	}
	l := a.layout()
	marks := map[string][]playerlink.Mark{}
	for output, n := range in.Outputs {
		owner, ok := l.Owner[output]
		if !ok || n < 1 || n > 99 {
			continue
		}
		m := playerlink.Mark{N: n}
		for _, w := range l.Walls {
			if w.Outputs[0] != owner {
				continue
			}
			pos := l.Position[output]
			m.X, m.Y, m.W, m.H = pos[0]-w.Area.X, pos[1]-w.Area.Y, w.CellW, w.CellH
		}
		marks[owner] = append(marks[owner], m)
	}
	for player, ms := range marks {
		sort.Slice(ms, func(i, j int) bool { return ms[i].N < ms[j].N })
		if err := a.player.Identify(player, ms); err != nil {
			a.Log.Debug("identify", "err", err)
		}
	}
	return nil
}
