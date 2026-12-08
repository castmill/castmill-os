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
	// Undone is the revision of the last layout that was undone, so that
	// Castmill doesn't send that layout again on its own.
	Undone int64 `json:"undone,omitempty"`
}

// displayRevisions is kept in the state directory.
type displayRevisions struct {
	// Accepted is the highest revision ever accepted. It never goes down,
	// so a message that arrives late can't undo a newer change.
	Accepted int64 `json:"accepted"`
	// Running is the revision of the layout in display.json.
	Running int64 `json:"running"`
	// Error is why the last change was undone, and Undone its revision.
	Error  string `json:"error,omitempty"`
	Undone int64  `json:"undone,omitempty"`
}

// displayTrial exists while a layout is on trial. It holds what to go back to.
type displayTrial struct {
	Revision         int64           `json:"revision"`
	Previous         session.Display `json:"previous"`
	PreviousRevision int64           `json:"previous_revision"`

	// Not saved: a restart of the agent during a trial restores Previous.
	restarted time.Time       // when the session was restarted with the layout; zero before
	session   string          // the run of the display session the layout replaced
	logged    time.Time       // the last "can't undo" log line
	pending   map[string]bool // players that haven't loaded the device app yet
	undo      string          // not empty: being undone, for this reason, until it works
}

func (a *Agent) displayRevisionsPath() string {
	return filepath.Join(a.Cfg.StateDir(), "display-revisions.json")
}

func (a *Agent) displayTrialPath() string {
	return filepath.Join(a.Cfg.StateDir(), "display-trial.json")
}

// loadDisplayRevisions reads the revisions. A file that doesn't exist yet is
// the initial state; one that can't be read is an error, so that the
// highest accepted revision is never taken for 0.
func (a *Agent) loadDisplayRevisions() (displayRevisions, error) {
	var r displayRevisions
	if err := config.ReadJSON(a.displayRevisionsPath(), &r); err != nil && !errors.Is(err, os.ErrNotExist) {
		return displayRevisions{}, fmt.Errorf("display revisions: %w", err)
	}
	return r, nil
}

// restoreDisplayTrial runs when the agent starts: a trial that was never
// confirmed (the agent restarted or the device rebooted during it) goes
// back to the last confirmed layout before the display session starts.
func (a *Agent) restoreDisplayTrial(ctx context.Context) {
	t := &displayTrial{}
	if err := config.ReadJSON(a.displayTrialPath(), t); errors.Is(err, os.ErrNotExist) {
		return
	} else if err != nil {
		// There was a trial, but not what to go back to. The file stays for
		// whoever repairs the device, and no layout is taken meanwhile: a
		// new one would make the unconfirmed layout the one to go back to.
		a.displayBroken = fmt.Sprintf("display trial unreadable, layouts can't be changed: %v", err)
		a.Log.Error(a.displayBroken)
		return
	}
	a.Log.Warn("display layout was on trial when the agent stopped; restoring the last confirmed one", "revision", t.Revision)
	t.undo = "the device restarted before the layout was confirmed"
	a.displayMu.Lock()
	defer a.displayMu.Unlock()
	a.displayTrial = t
	a.undoDisplays(ctx)
}

// undoDisplays restores the layout the trial replaced and restarts the
// display session if it runs. The trial and its file stay until that has
// worked, so displayTrialLoop and the next start of the agent try again.
// Called with displayMu held.
func (a *Agent) undoDisplays(ctx context.Context) {
	t := a.displayTrial
	failed := func(what string, err error) {
		if time.Since(t.logged) > time.Minute { // tried again every few seconds
			t.logged = time.Now()
			a.Log.Error("display layout not undone yet: "+what, "revision", t.Revision, "err", err)
		}
	}
	if err := session.SaveDisplay(a.Cfg.DisplayConfigPath(), t.Previous); err != nil {
		failed("restore the layout", err)
		return
	}
	if err := a.restartSession(ctx, true); err != nil {
		failed("restart the display session", err)
		return
	}
	r, err := a.loadDisplayRevisions()
	if err != nil {
		// The trial's revision was accepted: the counter is at least that.
		a.Log.Warn("revisions unreadable; written again from the trial", "err", err)
		r = displayRevisions{}
	}
	r.Accepted = max(r.Accepted, t.Revision)
	r.Running = t.PreviousRevision
	r.Undone = t.Revision
	r.Error = fmt.Sprintf("layout %d undone: %s", t.Revision, t.undo)
	if err := config.WriteJSONAtomic(a.displayRevisionsPath(), r, 0o644); err != nil {
		failed("save the revision", err)
		return
	}
	if err := config.RemoveSync(a.displayTrialPath()); err != nil {
		failed("remove the trial file", err)
		return
	}
	a.displayTrial = nil
}

// restartSession restarts the display session. It is a deliberate restart:
// it must not count towards the start limits that reboot the device or
// restart the session on crash loops. onlyIfRunning leaves a session that
// hasn't started yet (boot) alone: it starts with the layout on disk.
func (a *Agent) restartSession(ctx context.Context, onlyIfRunning bool) error {
	if a.Systemd == nil {
		// Not "done": a layout must not count as applied or undone while
		// the session may still show another one.
		return errNoUnitControl
	}
	if onlyIfRunning {
		st, err := a.Systemd.UnitActive(ctx, sessionUnit)
		if err != nil {
			a.Log.Warn("display session state unknown; restarting it", "err", err)
		} else if st == "inactive" {
			// Boot. A failed or stopping session is restarted like a running
			// one: nothing else would start it with the layout on disk.
			a.Log.Info("display session not started yet; it starts with the layout on disk")
			return nil
		}
	}
	_ = a.Systemd.ResetFailedUnit(ctx, sessionUnit)
	for _, c := range session.Connectors(a.SysRoot) {
		_ = a.Systemd.ResetFailedUnit(ctx, "castmill-player@"+c+".service") // fails if never started
	}
	return a.Systemd.RestartUnit(ctx, sessionUnit)
}

var errNoUnitControl = errors.New("the agent can't control the display session (no connection to systemd)")

// setDisplays applies a layout from Castmill.
func (a *Agent) setDisplays(ctx context.Context, args json.RawMessage) error {
	var in displayLayout
	if err := json.Unmarshal(args, &in); err != nil {
		return fmt.Errorf("set_displays: %w", err)
	}
	if a.Systemd == nil {
		return fmt.Errorf("set_displays: %w", errNoUnitControl)
	}
	if in.Host != a.machineID {
		return errors.New("set_displays: the layout is for another device")
	}
	a.displayMu.Lock()
	defer a.displayMu.Unlock()
	if a.displayBroken != "" {
		return errors.New("set_displays: " + a.displayBroken)
	}
	if a.displayTrial != nil && a.displayTrial.undo != "" {
		return errors.New("set_displays: the last layout is being undone; try again in a moment")
	}
	r, err := a.loadDisplayRevisions()
	if err != nil {
		return fmt.Errorf("set_displays: %w", err)
	}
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
	l := session.Plan(a.SysRoot, session.Connectors(a.SysRoot), next)
	if len(l.Errors) > 0 {
		return errors.New("set_displays: " + strings.Join(l.Errors, "; "))
	}

	// What to go back to: the last confirmed layout, also when this change
	// replaces one that is still on trial.
	old := a.displayTrial
	t := &displayTrial{Revision: in.Revision, Previous: current, PreviousRevision: r.Running, pending: map[string]bool{}}
	if old != nil {
		t.Previous, t.PreviousRevision = old.Previous, old.PreviousRevision
	}
	for player, connected := range l.PlayerConnected(telemetry.ConnectedOutputs(a.SysRoot)) {
		if connected {
			t.pending[player] = true
		}
	}
	// On disk in this order: what to go back to, the revision, the layout.
	// A step that fails puts the earlier ones back; the accepted revision
	// stays, so the refused message isn't taken later either.
	putBack := func(err error) error {
		was := r
		was.Accepted = max(r.Accepted, in.Revision)
		if werr := config.WriteJSONAtomic(a.displayRevisionsPath(), was, 0o644); werr != nil {
			a.Log.Error("display revisions", "err", werr)
		}
		if old != nil {
			werr := config.WriteJSONAtomic(a.displayTrialPath(), old, 0o644)
			if werr != nil {
				a.Log.Error("display trial", "err", werr)
			}
		} else if rerr := config.RemoveSync(a.displayTrialPath()); rerr != nil {
			a.Log.Error("display trial", "err", rerr)
		}
		return fmt.Errorf("set_displays: %w", err)
	}
	if err := config.WriteJSONAtomic(a.displayTrialPath(), t, 0o644); err != nil {
		return putBack(err)
	}
	now := displayRevisions{Accepted: in.Revision, Running: in.Revision, Undone: r.Undone}
	if err := config.WriteJSONAtomic(a.displayRevisionsPath(), now, 0o644); err != nil {
		return putBack(err)
	}
	if err := session.SaveDisplay(path, next); err != nil {
		return putBack(err)
	}
	a.displayTrial = t
	a.Log.Info("display layout on trial", "revision", in.Revision, "walls", len(in.Walls))
	// After the reply has reached the player: the restart stops it. A newer
	// layout replaces a restart that hasn't happened yet.
	a.stopDisplayRestart()
	a.displayRestart = time.AfterFunc(time.Second, func() { a.startDisplayTrial(context.WithoutCancel(ctx), t) })
	return nil
}

func (a *Agent) stopDisplayRestart() {
	if a.displayRestart != nil {
		a.displayRestart.Stop()
	}
}

// startDisplayTrial restarts the display session with the layout on trial.
// The trial's time runs from here; a restart that fails undoes the layout.
func (a *Agent) startDisplayTrial(ctx context.Context, t *displayTrial) {
	a.displayMu.Lock()
	defer a.displayMu.Unlock()
	if a.displayTrial != t {
		return // replaced meanwhile
	}
	// The run of the session the layout replaces, to tell the new one apart.
	// Not by the clock: the time can be stepped back while a trial runs.
	old, err := a.Systemd.InvocationID(ctx, sessionUnit)
	if err == nil {
		t.session = old
		t.restarted = time.Now()
		err = a.restartSession(ctx, false)
	}
	if err != nil {
		a.Log.Error("restart the display session with the new layout", "err", err)
		t.undo = "the display session could not be restarted"
		a.undoDisplays(ctx)
	}
}

// sessionRun is the run of the display session at this moment (systemd's
// invocation ID), or "" if unknown. Every player connection is tagged with
// it when it says hello.
func (a *Agent) sessionRun(ctx context.Context) string {
	if a.Systemd == nil {
		return ""
	}
	run, err := a.Systemd.InvocationID(ctx, sessionUnit)
	if err != nil {
		return ""
	}
	return run
}

// displaysReport answers "displays". The call also shows that the player
// making it loaded the device app. For a layout on trial that counts only
// from a player of the session that runs that layout: when the calling
// player connected (since, on the monotonic clock) the restart had been
// asked for, and the session was in another run (run) than the one the
// layout replaced. A player of the old session that connects while the
// restart is under way has the old run.
func (a *Agent) displaysReport(output string, since time.Time, run string) DisplaysReport {
	a.displayMu.Lock()
	defer a.displayMu.Unlock()
	if t := a.displayTrial; t != nil && t.undo == "" && t.pending[output] && !t.restarted.IsZero() &&
		since.After(t.restarted) && run != "" && run != t.session {
		delete(t.pending, output)
		if len(t.pending) == 0 {
			a.confirmDisplays()
		}
	}

	d := session.LoadDisplay(a.Cfg.DisplayConfigPath())
	l := a.layout()
	connected := telemetry.ConnectedOutputs(a.SysRoot)
	r, err := a.loadDisplayRevisions()
	rep := DisplaysReport{Host: a.machineID, Revision: r.Running, Walls: []api.Wall{},
		Errors: append([]string{}, l.Errors...), Trial: a.displayTrial != nil, Undone: r.Undone}
	if err != nil {
		rep.Errors = append(rep.Errors, err.Error())
	}
	if a.displayBroken != "" {
		rep.Errors = append(rep.Errors, a.displayBroken)
	}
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

// confirmDisplays ends the trial: the layout stays. If its file can't be
// removed the trial goes on (a restart of the agent would undo the layout),
// and displayTrialLoop tries again. Called with displayMu held.
func (a *Agent) confirmDisplays() {
	if err := config.RemoveSync(a.displayTrialPath()); err != nil {
		a.Log.Error("display trial", "err", err)
		return
	}
	a.Log.Info("display layout confirmed", "revision", a.displayTrial.Revision)
	a.displayTrial = nil
}

// displayTrialLoop undoes a layout whose players didn't load the device app
// in time, and finishes what couldn't be done before: an undo or a
// confirmation that failed.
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
		switch t := a.displayTrial; {
		case t == nil:
		case t.undo != "":
			a.undoDisplays(ctx)
		case t.restarted.IsZero(): // the session restart is still to come
		case len(t.pending) == 0:
			a.confirmDisplays() // no screen connected, or a confirmation to finish
		case time.Since(t.restarted) > a.displayTrialTime:
			var missing []string
			for p := range t.pending {
				missing = append(missing, p)
			}
			sort.Strings(missing)
			a.Log.Warn("display layout not confirmed; restoring the last confirmed one", "revision", t.Revision, "missing", missing)
			t.undo = fmt.Sprintf("no player on %s within %s", strings.Join(missing, ", "), a.displayTrialTime.Round(time.Second))
			a.undoDisplays(ctx)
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
