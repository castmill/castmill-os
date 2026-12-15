package health

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/castmill/castmill-os/agent/internal/api"
	"github.com/castmill/castmill-os/agent/internal/config"
	"github.com/castmill/castmill-os/agent/internal/rauc"
	"github.com/castmill/castmill-os/agent/internal/state"
)

type fakeRAUC struct {
	status  *rauc.Status
	marks   []string
	markErr error // for mark-bad
	// markGoodErr: for mark-good.
	markGoodErr error
	hang        bool // Status waits for its context
	// statusErr: RAUC is down.
	statusErr error
	onStatus  func()
	// onGood runs when mark-good is asked, onBad when mark-bad is.
	onGood, onBad func()
}

func (f *fakeRAUC) Status(ctx context.Context) (*rauc.Status, error) {
	if f.onStatus != nil {
		f.onStatus()
	}
	if f.statusErr != nil {
		return nil, f.statusErr
	}
	if f.hang {
		<-ctx.Done() // RAUC doesn't answer
		return nil, ctx.Err()
	}
	return f.status, nil
}
func (f *fakeRAUC) Install(context.Context, string, rauc.InstallOptions, func(rauc.Progress)) error {
	return nil
}
func (f *fakeRAUC) Mark(_ context.Context, st, slot string) error {
	if f.markErr != nil && st == "bad" {
		return f.markErr
	}
	if f.markGoodErr != nil && st == "good" {
		return f.markGoodErr
	}
	if st == "good" && f.onGood != nil {
		f.onGood()
	}
	if st == "bad" && f.onBad != nil {
		f.onBad()
	}
	f.marks = append(f.marks, st+":"+slot)
	return nil
}

type fakeSystemd struct{ states map[string]string }

func (f *fakeSystemd) RestartUnit(context.Context, string) error     { return nil }
func (f *fakeSystemd) ResetFailedUnit(context.Context, string) error { return nil }
func (f *fakeSystemd) InvocationID(context.Context, string) (string, error) {
	return "", nil
}
func (f *fakeSystemd) Reboot(context.Context) error { return nil }
func (f *fakeSystemd) UnitActive(_ context.Context, u string) (string, error) {
	if s, ok := f.states[u]; ok {
		return s, nil
	}
	return "active", nil
}
func (f *fakeSystemd) FailedUnits(context.Context) ([]string, error) { return nil, nil }

type env struct {
	t     *testing.T
	root  string
	cfg   *config.Agent
	rauc  *fakeRAUC
	sd    *fakeSystemd
	now   time.Time
	check *Checker
}

func write(t *testing.T, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func newEnv(t *testing.T) *env {
	root := t.TempDir()
	cfg := config.Defaults()
	cfg.Paths.DataRoot = filepath.Join(root, "data")
	cfg.Paths.DataDir = filepath.Join(root, "data/castmill")
	cfg.Paths.RunDir = filepath.Join(root, "run")
	cfg.Paths.LogDir = filepath.Join(root, "data/log")
	cfg.Health.Timeout = config.Duration{Duration: 0} // single attempt
	os.MkdirAll(cfg.Paths.DataRoot, 0o755)
	write(t, filepath.Join(root, "proc/self/mountinfo"), "30 1 254:4 / "+cfg.Paths.DataRoot+" rw,noatime - ext4 /dev/vda4 rw\n")
	write(t, filepath.Join(root, "sys/class/drm/card0-Virtual-1/status"), "connected\n")
	write(t, filepath.Join(root, "sys/class/drm/card0-Virtual-2/status"), "disconnected\n")
	write(t, filepath.Join(root, "sys/class/net/eth0/carrier"), "1\n")
	write(t, filepath.Join(root, "proc/net/route"), "Iface\tDestination\tGateway\neth0\t00000000\t0202000A\n")

	e := &env{t: t, root: root, cfg: cfg, now: time.Date(2026, 11, 22, 3, 30, 0, 0, time.UTC)}
	e.rauc = &fakeRAUC{status: &rauc.Status{BootSlot: "B", Slots: []rauc.Slot{
		{Name: "rootfs.0", Class: "rootfs", Bootname: "A", State: "inactive", BootStatus: "good", BundleVersion: "0.1.0"},
		{Name: "rootfs.1", Class: "rootfs", Bootname: "B", State: "booted", BootStatus: "good", BundleVersion: "0.2.0"},
	}}}
	e.sd = &fakeSystemd{states: map[string]string{}}
	e.check = &Checker{Cfg: cfg, RAUC: e.rauc, Systemd: e.sd, SysRoot: root,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: func() time.Time { return e.now }, Interval: time.Millisecond}
	e.runtime(func(r *state.Runtime) {})
	return e
}

// runtime writes a healthy agent state, then applies mod.
func (e *env) runtime(mod func(r *state.Runtime)) {
	r := &state.Runtime{Updated: e.now, BackendOK: e.now.Add(-time.Minute),
		Outputs: map[string]state.OutputState{"Virtual-1": {Connected: true, LastFrame: e.now.Add(-2 * time.Second)}}}
	mod(r)
	if err := config.WriteJSONAtomic(e.cfg.RuntimeStatePath(), r, 0o644); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) trial(target string) {
	if err := state.SaveUpdate(filepath.Join(e.cfg.StateDir(), "update.json"),
		state.Update{State: api.UpdateActivating, Version: "0.2.0", TargetSlot: target}); err != nil {
		e.t.Fatal(err)
	}
}

func TestTrialPassCommits(t *testing.T) {
	e := newEnv(t)
	e.trial("B")
	out, err := e.check.Run(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if out.NeedReboot || !out.Report.Committed || out.Report.Result != "pass" || !out.Report.Trial {
		t.Fatalf("unexpected outcome: %+v", out)
	}
	if len(e.rauc.marks) != 1 || e.rauc.marks[0] != "good:booted" {
		t.Fatalf("marks = %v", e.rauc.marks)
	}
	var saved api.HealthReport
	if err := config.ReadJSON(e.cfg.HealthReportPath(), &saved); err != nil || !saved.Committed {
		t.Fatalf("report not saved: %v %+v", err, saved)
	}
}

func TestTrialFailRejects(t *testing.T) {
	e := newEnv(t)
	e.trial("B")
	e.runtime(func(r *state.Runtime) { r.Outputs = nil }) // player never rendered
	out, err := e.check.Run(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if !out.NeedReboot || out.Report.Result != "fail" || out.Report.Committed {
		t.Fatalf("unexpected outcome: %+v", out.Report)
	}
	if len(e.rauc.marks) != 1 || e.rauc.marks[0] != "bad:booted" {
		t.Fatalf("marks = %v", e.rauc.marks)
	}
}

// The slot of an update that is only "installed" booted: activated without
// the agent recording it. Still a trial.
func TestUnrecordedActivationIsATrial(t *testing.T) {
	e := newEnv(t)
	if err := state.SaveUpdate(filepath.Join(e.cfg.StateDir(), "update.json"),
		state.Update{State: api.UpdateInstalled, Version: "0.2.0", TargetSlot: "B"}); err != nil {
		t.Fatal(err)
	}
	e.runtime(func(r *state.Runtime) { r.Outputs = nil })
	out, err := e.check.Run(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if !out.Report.Trial || !out.NeedReboot || out.Report.Committed {
		t.Fatalf("unexpected outcome: %+v", out.Report)
	}
}

// trialWith saves an activating update with a baseline and a trial length.
func (e *env) trialWith(target string, b *state.Baseline, trialFor time.Duration) {
	if err := state.SaveUpdate(filepath.Join(e.cfg.StateDir(), "update.json"),
		state.Update{State: api.UpdateActivating, Version: "0.2.0", TargetSlot: target,
			Baseline: b, TrialSeconds: int64(trialFor / time.Second)}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) uptime(d time.Duration) {
	write(e.t, filepath.Join(e.root, "proc/uptime"), fmt.Sprintf("%.2f 1.00\n", d.Seconds()))
}

// waits runs a trial that must still be waiting when ctx ends.
func (e *env) waits(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	out, err := e.check.Run(ctx, false)
	if err == nil || out != nil || len(e.rauc.marks) != 0 {
		t.Fatalf("expected the trial to wait: out %+v, err %v, marks %v", out, err, e.rauc.marks)
	}
}

// ADR-0014, rule 4: Castmill out of reach while the network is up (TLS, DNS,
// the internet) makes the trial wait, and fail only at its end.
func TestTrialBackendUnreachableWaitsThenFails(t *testing.T) {
	e := newEnv(t)
	e.trialWith("B", &state.Baseline{Wired: 1, WiredLink: 1, Cards: 1, Connected: 1}, 12*time.Hour)
	write(t, filepath.Join(e.root, "sys/class/net/eth0/device/uevent"), "")
	e.runtime(func(r *state.Runtime) { r.BackendOK = time.Time{}; r.BackendError = "tls: bad certificate" })
	e.uptime(time.Hour)
	e.waits(t)
	e.uptime(13 * time.Hour)
	out, _ := e.check.Run(context.Background(), false)
	if out == nil || !out.NeedReboot || out.Report.Committed {
		t.Fatalf("undecided at the end of the trial must roll back: %+v", out)
	}
}

// A cable unplugged (no link, no route) is no longer an outage that passes:
// the trial waits, and commits once Castmill answers.
func TestTrialNetworkOutageWaitsAndCommitsWhenCastmillAnswers(t *testing.T) {
	e := newEnv(t)
	e.trialWith("B", &state.Baseline{Wired: 1, WiredLink: 1, Cards: 1, Connected: 1}, 12*time.Hour)
	write(t, filepath.Join(e.root, "sys/class/net/eth0/device/uevent"), "")
	write(t, filepath.Join(e.root, "sys/class/net/eth0/carrier"), "0\n")
	e.runtime(func(r *state.Runtime) { r.BackendOK = time.Time{} })
	e.uptime(time.Hour)
	e.waits(t)
	// Castmill answers with a server error: it counts as reached.
	e.runtime(func(r *state.Runtime) { r.BackendOK = time.Time{}; r.BackendSeen = e.now.Add(-time.Minute) })
	out, err := e.check.Run(context.Background(), false)
	if err != nil || out.NeedReboot || !out.Report.Committed {
		t.Fatalf("expected a commit once Castmill answered: %+v %v", out, err)
	}
}

// ADR-0014, rule 3: an adapter that the device had before is missing and
// Castmill isn't reached: the release dropped its driver.
func TestTrialMissingWiFiAdapterRollsBack(t *testing.T) {
	e := newEnv(t)
	e.trialWith("B", &state.Baseline{Wired: 1, WiFi: 1, WiFiLink: 1, Cards: 1, Connected: 1}, 12*time.Hour)
	write(t, filepath.Join(e.root, "sys/class/net/eth0/device/uevent"), "") // only the wired one is left
	e.runtime(func(r *state.Runtime) { r.BackendOK = time.Time{} })
	e.uptime(time.Hour)
	out, _ := e.check.Run(context.Background(), false)
	if out == nil || !out.NeedReboot || !failed(out.Report.Checks, "hardware") {
		t.Fatalf("a missing Wi-Fi adapter must roll back: %+v", out)
	}
	// Reached through the remaining adapter: nothing to blame on the release.
	e = newEnv(t)
	e.trialWith("B", &state.Baseline{Wired: 1, WiFi: 1, WiFiLink: 1, Cards: 1, Connected: 1}, 12*time.Hour)
	write(t, filepath.Join(e.root, "sys/class/net/eth0/device/uevent"), "")
	out, err := e.check.Run(context.Background(), false)
	if err != nil || out.NeedReboot || !out.Report.Committed {
		t.Fatalf("online through another adapter: %+v %v", out, err)
	}
}

func TestTrialMissingGraphicsCardRollsBack(t *testing.T) {
	e := newEnv(t)
	e.trialWith("B", &state.Baseline{Wired: 1, WiredLink: 1, Cards: 2, Connected: 1}, 12*time.Hour)
	write(t, filepath.Join(e.root, "sys/class/net/eth0/device/uevent"), "")
	out, _ := e.check.Run(context.Background(), false)
	if out == nil || !out.NeedReboot || !failed(out.Report.Checks, "hardware") {
		t.Fatalf("a missing graphics card must roll back: %+v", out)
	}
}

// Fewer screens than before (a TV off at the wall) waits; at the end of the
// trial it's kept when Castmill was reached.
func TestTrialFewerScreensWaitsThenCommits(t *testing.T) {
	e := newEnv(t)
	e.trialWith("B", &state.Baseline{Wired: 1, WiredLink: 1, Cards: 1, Connected: 2}, 12*time.Hour)
	write(t, filepath.Join(e.root, "sys/class/net/eth0/device/uevent"), "")
	e.uptime(time.Hour)
	e.waits(t)
	e.uptime(13 * time.Hour)
	out, err := e.check.Run(context.Background(), false)
	if err != nil || out.NeedReboot || !out.Report.Committed {
		t.Fatalf("screens in doubt with Castmill reached must be kept: %+v %v", out, err)
	}
	// No screen at all before the update: none is required.
	e = newEnv(t)
	e.trialWith("B", &state.Baseline{Wired: 1, WiredLink: 1, Cards: 1, Connected: 0}, 12*time.Hour)
	write(t, filepath.Join(e.root, "sys/class/drm/card0-Virtual-1/status"), "disconnected\n")
	e.runtime(func(r *state.Runtime) { r.Outputs = nil })
	out, err = e.check.Run(context.Background(), false)
	if err != nil || !out.Report.Committed {
		t.Fatalf("no screen before, none now: %+v %v", out, err)
	}
}

// A proof check must fail for the whole timeout, counted in uptime from its
// first failure in this boot; a restart of the health check doesn't start
// the 10 minutes again (ADR-0014, rule 3).
func TestTrialProofSurvivesARestartOfTheCheck(t *testing.T) {
	e := newEnv(t)
	e.cfg.Health.Timeout = config.Duration{Duration: 10 * time.Minute}
	e.check.FailingPath = filepath.Join(e.root, "run/castmill-health/failing.json")
	e.trialWith("B", &state.Baseline{Wired: 1, WiredLink: 1, Cards: 1, Connected: 1}, 12*time.Hour)
	write(t, filepath.Join(e.root, "sys/class/net/eth0/device/uevent"), "")
	e.sd.states["castmill-session.service"] = "activating"
	var mu sync.Mutex
	up := 100 * time.Second
	e.check.Now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		up += time.Second
		e.uptime(up)
		return e.now
	}
	uptime := func() time.Duration { mu.Lock(); defer mu.Unlock(); return up }
	// The first run stops (a restart) 5 minutes in.
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for uptime() < 400*time.Second {
			time.Sleep(time.Millisecond)
		}
		cancel()
	}()
	e.check.Run(ctx, false)
	if len(e.rauc.marks) != 0 {
		t.Fatalf("rolled back before 10 minutes: %v", e.rauc.marks)
	}
	e.check.Run(context.Background(), false)
	if len(e.rauc.marks) == 0 || e.rauc.marks[0] != "bad:booted" {
		t.Fatalf("marks %v", e.rauc.marks)
	}
	// First failure at about 101 s: rolled back at about 701 s, not 10
	// minutes after the restart (about 1000 s).
	if got := uptime(); got < 700*time.Second || got > 760*time.Second {
		t.Fatalf("rolled back at %s of uptime", got)
	}
}

// At the end of the trial a release is kept only when the screens are the
// only thing failing, not while a proof check fails.
func TestTrialEndKeepsOnlyWhenScreensAloneAreInDoubt(t *testing.T) {
	e := newEnv(t)
	e.cfg.Health.Timeout = config.Duration{Duration: 10 * time.Minute}
	e.trialWith("B", &state.Baseline{Wired: 1, WiredLink: 1, Cards: 1, Connected: 2}, 12*time.Hour)
	write(t, filepath.Join(e.root, "sys/class/net/eth0/device/uevent"), "")
	e.uptime(13 * time.Hour)
	e.sd.states["castmill-session.service"] = "activating" // failing, not for 10 minutes yet
	out, _ := e.check.Run(context.Background(), false)
	if out == nil || !out.NeedReboot || out.Report.Committed {
		t.Fatalf("a failing check at the end of the trial must roll back: %+v", out)
	}
}

// require_output = false: no screen check, with a baseline too.
func TestTrialWithoutRequiredOutputs(t *testing.T) {
	e := newEnv(t)
	e.cfg.Health.RequireOutput = false
	e.trialWith("B", &state.Baseline{Wired: 1, WiredLink: 1, Cards: 1, Connected: 2}, 12*time.Hour)
	write(t, filepath.Join(e.root, "sys/class/net/eth0/device/uevent"), "")
	out, err := e.check.Run(context.Background(), false)
	if err != nil || !out.Report.Committed {
		t.Fatalf("%+v %v", out, err)
	}
}

// The heartbeat (the uptime) is there while the trial is decided, and
// gone once it is committed: no trial any more for castmill-trial-guard.
func TestTrialWritesAHeartbeat(t *testing.T) {
	e := newEnv(t)
	e.trial("B")
	e.uptime(90 * time.Second)
	e.check.HeartbeatPath = filepath.Join(e.root, "run/castmill-health/alive")
	var during string
	e.check.commitSaving = func() {
		b, _ := os.ReadFile(e.check.HeartbeatPath)
		during = string(b)
	}
	if _, err := e.check.Run(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if during != "90\n" {
		t.Fatalf("heartbeat during the trial %q", during)
	}
	if _, err := os.Stat(e.check.HeartbeatPath); !os.IsNotExist(err) {
		t.Fatalf("heartbeat left after the commit: %v", err)
	}
}

// The heartbeat comes before the first sample: castmill-trial-guard tells a
// trial by it when /data stalls, and the first Check may be what stalls.
func TestTrialHeartbeatBeforeTheFirstCheck(t *testing.T) {
	e := newEnv(t)
	e.trial("B")
	e.uptime(90 * time.Second)
	e.check.HeartbeatPath = filepath.Join(e.root, "run/castmill-health/alive")
	sd := &heartbeatSeen{fakeSystemd: e.sd, path: e.check.HeartbeatPath}
	e.check.Systemd = sd
	if _, err := e.check.Run(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if sd.first != 1 {
		t.Fatal("no heartbeat when the first check ran")
	}
}

// heartbeatSeen records whether the heartbeat existed at the first unit check.
type heartbeatSeen struct {
	*fakeSystemd
	path  string
	first int // 0: no check yet, 1: heartbeat there, -1: missing
}

func (h *heartbeatSeen) UnitActive(ctx context.Context, u string) (string, error) {
	if h.first == 0 {
		h.first = -1
		if _, err := os.Stat(h.path); err == nil {
			h.first = 1
		}
	}
	return h.fakeSystemd.UnitActive(ctx, u)
}

func failed(cs []api.HealthCheck, name string) bool {
	for _, c := range cs {
		if c.Name == name {
			return !c.OK
		}
	}
	return false
}

func TestCommittedSlotNeverRejected(t *testing.T) {
	e := newEnv(t)
	e.runtime(func(r *state.Runtime) { r.Outputs = nil })
	e.sd.states["castmill-session.service"] = "failed"
	out, err := e.check.Run(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if out.NeedReboot || out.Report.Trial || out.Report.Result != "fail" {
		t.Fatalf("unexpected: %+v", out.Report)
	}
	if len(e.rauc.marks) != 1 || e.rauc.marks[0] != "good:booted" {
		t.Fatalf("normal boot must only mark-good: %v", e.rauc.marks)
	}
}

func TestFallbackAfterFailedBootMarksOtherBad(t *testing.T) {
	e := newEnv(t)
	e.trial("A")                                   // A was activated, but the bootloader fell back to B
	e.rauc.status.Slots[0].BundleVersion = "0.2.0" // what trial() installed there
	out, _ := e.check.Run(context.Background(), false)
	if out.Report.Trial || out.NeedReboot {
		t.Fatalf("unexpected: %+v", out.Report)
	}
	if len(e.rauc.marks) != 2 || e.rauc.marks[1] != "bad:other" {
		t.Fatalf("marks = %v", e.rauc.marks)
	}
}

func TestReportOnlyNeverMarks(t *testing.T) {
	e := newEnv(t)
	e.trial("B")
	if _, err := e.check.Run(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if len(e.rauc.marks) != 0 {
		t.Fatalf("report-only marked slots: %v", e.rauc.marks)
	}
}

func TestNoRAUCIsReportOnly(t *testing.T) {
	e := newEnv(t)
	e.check.RAUC = nil
	out, err := e.check.Run(context.Background(), false)
	if err != nil || out.NeedReboot || out.Report.Committed || out.Report.Result != "pass" {
		t.Fatalf("unexpected: %v %+v", err, out)
	}
}

func TestTrialWithDisplaysInScheduledStandby(t *testing.T) {
	// A night-time update: the only TV is in scheduled standby and dropped
	// its HDMI hotplug line, so no output is connected.
	e := newEnv(t)
	e.trial("B")
	write(t, filepath.Join(e.root, "sys/class/drm/card0-Virtual-1/status"), "disconnected\n")
	e.runtime(func(r *state.Runtime) {
		r.Outputs = nil
		r.Display = map[string]state.DisplayState{"Virtual-1": {Power: state.PowerOff, Method: "cec"}}
	})
	out, _ := e.check.Run(context.Background(), false)
	if out.NeedReboot || !out.Report.Committed {
		t.Fatalf("scheduled standby must not cause a rollback: %+v", out.Report.Checks)
	}

	// Without the schedule, no output at all makes the trial wait (ADR-0014,
	// rule 4); at its end it's kept, since Castmill was reached and only the
	// screens were in doubt.
	e = newEnv(t)
	e.trial("B")
	write(t, filepath.Join(e.root, "sys/class/drm/card0-Virtual-1/status"), "disconnected\n")
	e.runtime(func(r *state.Runtime) { r.Outputs = nil })
	e.uptime(time.Hour)
	e.waits(t)
	e.uptime(25 * time.Hour)
	if out, err := e.check.Run(context.Background(), false); err != nil || !out.Report.Committed {
		t.Fatalf("screens in doubt at the end of the trial: %+v %v", out, err)
	}
}

// Two cards with a connector of the same name: two screens, not one.
func TestTrialCountsScreensPerConnector(t *testing.T) {
	e := newEnv(t)
	write(t, filepath.Join(e.root, "sys/class/drm/card1-Virtual-1/status"), "connected\n")
	if b := MeasureBaseline(e.root); b.Connected != 2 || b.Cards != 2 {
		t.Fatalf("baseline %+v", b)
	}
	e.trialWith("B", &state.Baseline{Wired: 1, WiredLink: 1, Cards: 2, Connected: 2}, 12*time.Hour)
	write(t, filepath.Join(e.root, "sys/class/net/eth0/device/uevent"), "")
	write(t, filepath.Join(e.root, "sys/class/drm/card1-Virtual-1/status"), "disconnected\n")
	e.uptime(time.Hour)
	e.waits(t) // one of the two screens is gone: wait, don't commit
}

// A commit whose report can't be saved isn't over: the check keeps trying
// and commits once the report is written. The marked-good note for
// castmill-trial-guard exists from the mark-good until the report is saved
// (the slot is good in the bootloader meanwhile), also when a save failed.
func TestTrialCommitNeedsTheReport(t *testing.T) {
	e := newEnv(t)
	e.trial("B")
	marked := filepath.Join(e.root, "run/castmill-health/marked-good")
	e.check.MarkedGoodPath = marked
	sawMarked := false
	e.check.commitSaving = func() {
		if _, err := os.Stat(marked); err == nil {
			sawMarked = true
		}
	}
	logDir := filepath.Dir(e.cfg.HealthReportPath())
	os.RemoveAll(logDir)
	os.WriteFile(logDir, nil, 0o644) // a file where the directory should be
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if out, err := e.check.Run(ctx, false); err == nil || out != nil {
		t.Fatalf("committed without a report: %+v %v", out, err)
	}
	if _, err := os.Stat(marked); err != nil {
		t.Fatalf("no marked-good note after the report failed: %v", err)
	}
	os.Remove(logDir)
	out, err := e.check.Run(context.Background(), false)
	if err != nil || !out.Report.Committed {
		t.Fatalf("%+v %v", out, err)
	}
	if !sawMarked {
		t.Fatal("no marked-good note while the commit's report was saved")
	}
	if _, err := os.Stat(marked); !os.IsNotExist(err) {
		t.Fatalf("marked-good note left after the commit finished: %v", err)
	}
	var saved api.HealthReport
	if err := config.ReadJSON(e.cfg.HealthReportPath(), &saved); err != nil || !saved.Committed {
		t.Fatalf("report %+v %v", saved, err)
	}
}

// A connector name on two cards, connected on one: its screen still needs
// frames (a disconnected one of the same name doesn't hide it).
func TestTrialFramesWithAConnectorNameOnTwoCards(t *testing.T) {
	e := newEnv(t)
	e.cfg.Health.Timeout = config.Duration{Duration: 10 * time.Minute}
	e.check.FailingPath = filepath.Join(e.root, "run/castmill-health/failing.json")
	write(t, filepath.Join(e.root, "sys/class/drm/card1-Virtual-1/status"), "disconnected\n")
	e.trialWith("B", &state.Baseline{Wired: 1, WiredLink: 1, Cards: 2, Connected: 1}, 12*time.Hour)
	write(t, filepath.Join(e.root, "sys/class/net/eth0/device/uevent"), "")
	e.runtime(func(r *state.Runtime) { r.Outputs = nil }) // the player shows nothing
	e.uptime(time.Hour)
	e.waits(t)
	e.uptime(time.Hour + 11*time.Minute) // no frames for the whole timeout
	out, _ := e.check.Run(context.Background(), false)
	if out == nil || !out.NeedReboot || out.Report.Committed {
		t.Fatalf("a screen without frames wasn't rolled back: %+v", out)
	}
}

// The guard's rejection is final for the health check: it never marks the
// slot good again in that boot (a restarted check neither), it stops.
func TestGuardRejectionIsFinal(t *testing.T) {
	e := newEnv(t)
	e.trial("B")
	e.check.RejectedPath = filepath.Join(e.root, "run/castmill-health/rejected")
	write(t, e.check.RejectedPath, "")
	out, err := e.check.Run(context.Background(), false)
	if err != nil || out == nil || !out.NeedReboot || out.Report.Committed {
		t.Fatalf("expected to stop for the guard's reboot: %+v %v", out, err)
	}
	if slices.Contains(e.rauc.marks, "good:booted") {
		t.Fatalf("marked good after the guard's rejection: %v", e.rauc.marks)
	}
}

// A rejection that comes while RAUC marks the slot good (the guard didn't
// wait for the lock) wins: the commit marks it bad again and gives up.
func TestRejectionDuringMarkGoodWins(t *testing.T) {
	e := newEnv(t)
	e.trial("B")
	e.check.RejectedPath = filepath.Join(e.root, "run/castmill-health/rejected")
	e.rauc.onGood = func() { write(t, e.check.RejectedPath, "") }
	out, err := e.check.Run(context.Background(), false)
	if err != nil || out == nil || !out.NeedReboot || out.Report.Committed {
		t.Fatalf("expected the rejection to win: %+v %v", out, err)
	}
	if n := len(e.rauc.marks); n == 0 || e.rauc.marks[n-1] != "bad:booted" {
		t.Fatalf("the slot wasn't left bad: %v", e.rauc.marks)
	}
}

// The check's own rejection is final for the boot too: run again (its
// mark-bad or reboot failed) it doesn't commit the slot, it finishes the
// rejection.
func TestOwnRejectionIsFinal(t *testing.T) {
	e := newEnv(t)
	e.trial("B")
	e.check.RejectedPath = filepath.Join(e.root, "run/castmill-health/rejected")
	e.runtime(func(r *state.Runtime) { r.Outputs = nil }) // no frames: rejected
	if out, err := e.check.Run(context.Background(), false); err != nil || !out.NeedReboot {
		t.Fatalf("%+v %v", out, err)
	}
	if _, err := os.Stat(e.check.RejectedPath); err != nil {
		t.Fatalf("the rejection wasn't recorded: %v", err)
	}
	e.runtime(func(r *state.Runtime) {}) // the player recovers
	e.rauc.marks = nil
	out, err := e.check.Run(context.Background(), false)
	if err != nil || !out.NeedReboot || out.Report.Committed || slices.Contains(e.rauc.marks, "good:booted") {
		t.Fatalf("committed a slot rejected in this boot: %+v %v %v", out, err, e.rauc.marks)
	}
}

// A trial committed in an earlier boot (power was cut before the agent
// recorded it) isn't judged again: its commit report stays.
func TestTrialCommittedInAnEarlierBoot(t *testing.T) {
	e := newEnv(t)
	e.trial("B")
	if err := config.WriteJSONAtomic(e.cfg.HealthReportPath(), api.HealthReport{Slot: "B", Version: "0.2.0",
		Trial: true, Committed: true, Result: "pass"}, 0o644); err != nil {
		t.Fatal(err)
	}
	e.runtime(func(r *state.Runtime) { r.BackendOK = time.Time{}; r.BackendError = "no network yet" })
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second) // a trial would wait
	defer cancel()
	out, err := e.check.Run(ctx, false)
	if err != nil || out == nil || out.NeedReboot || out.Report.Trial {
		t.Fatalf("judged again: %+v %v", out, err)
	}
	var saved api.HealthReport
	if err := config.ReadJSON(e.cfg.HealthReportPath(), &saved); err != nil || !saved.Committed {
		t.Fatalf("the commit report was overwritten: %+v %v", saved, err)
	}
}

// ...unless the slot was rejected in this boot: a commit report saved late
// next to the rejection doesn't make a restarted check mark the slot good.
func TestEarlierCommitDoesntOverrideARejection(t *testing.T) {
	e := newEnv(t)
	e.trial("B")
	e.check.RejectedPath = filepath.Join(e.root, "run/castmill-health/rejected")
	write(t, e.check.RejectedPath, "")
	if err := config.WriteJSONAtomic(e.cfg.HealthReportPath(), api.HealthReport{Slot: "B", Version: "0.2.0",
		Trial: true, Committed: true, Result: "pass"}, 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := e.check.Run(context.Background(), false)
	if err != nil || out == nil || !out.NeedReboot || slices.Contains(e.rauc.marks, "good:booted") {
		t.Fatalf("a late commit report overrode the rejection: %+v %v %v", out, err, e.rauc.marks)
	}
}

// A commit that died after saving its report, before clearing its trial's
// notes: the next run (not a trial any more) clears them, so a later stall
// of /data isn't taken for a hung commit. Not when the slot was rejected in
// this boot: then it isn't marked good.
func TestCommittedBootClearsLeftTrialNotes(t *testing.T) {
	e := newEnv(t)
	e.check.MarkedGoodPath = filepath.Join(e.root, "run/castmill-health/marked-good")
	e.check.HeartbeatPath = filepath.Join(e.root, "run/castmill-health/alive")
	e.check.RejectedPath = filepath.Join(e.root, "run/castmill-health/rejected")
	e.check.CommittedPath = filepath.Join(e.root, "run/castmill-health/committed")
	write(t, e.check.MarkedGoodPath, "")
	write(t, e.check.HeartbeatPath, "100\n")
	if out, err := e.check.Run(context.Background(), false); err != nil || !out.Report.Committed {
		t.Fatalf("%+v %v", out, err)
	}
	for _, p := range []string{e.check.MarkedGoodPath, e.check.HeartbeatPath} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("%s left after the commit: %v", p, err)
		}
	}
	if _, err := os.Stat(e.check.CommittedPath); err != nil {
		t.Fatalf("no committed note: %v", err)
	}
	write(t, e.check.RejectedPath, "")
	e.rauc.marks = nil
	if out, err := e.check.Run(context.Background(), false); err == nil || out.Report.Committed || len(e.rauc.marks) != 0 {
		t.Fatalf("marked a slot rejected in this boot good: %+v %v %v", out, err, e.rauc.marks)
	}
}

// Castmill's last answer is judged in uptime: after the clock was corrected
// back, an answer from an hour ago doesn't pass for a recent one.
func TestBackendAgeSurvivesAClockCorrection(t *testing.T) {
	e := newEnv(t)
	e.uptime(2 * time.Hour)
	e.runtime(func(r *state.Runtime) {
		r.BackendOK, r.BackendSeen = e.now, e.now // "just now" by the corrected clock
		r.BackendSeenUptime = time.Hour.Seconds() // an hour ago by uptime
	})
	if !failed(e.check.Check(context.Background()), "backend") {
		t.Fatal("an answer from an hour ago passed after a clock correction")
	}
	e.runtime(func(r *state.Runtime) { r.BackendSeenUptime = (2*time.Hour - time.Minute).Seconds() })
	if failed(e.check.Check(context.Background()), "backend") {
		t.Fatal("a recent answer failed")
	}
}

// Two cards with a connector of the same name: the one on the first card is
// connected, the one on the second is in scheduled standby (disconnected).
// Both screens count, the trial doesn't wait for it.
func TestStandbyCountsPerConnector(t *testing.T) {
	e := newEnv(t)
	write(t, filepath.Join(e.root, "sys/class/drm/card1-Virtual-1/status"), "disconnected\n")
	// What a trial judges against (Run sets it from the update state).
	e.check.Baseline = &state.Baseline{Wired: 1, WiredLink: 1, Cards: 2, Connected: 2}
	write(t, filepath.Join(e.root, "sys/class/net/eth0/device/uevent"), "")
	e.runtime(func(r *state.Runtime) {
		r.Display = map[string]state.DisplayState{"Virtual-1": {Power: state.PowerOff, Method: "cec"}}
	})
	if failed(e.check.Check(context.Background()), "outputs") {
		t.Fatal("a screen in standby on the second card wasn't counted")
	}
}

// ...and two screens of the same name, both in scheduled standby on two
// cards, count as two.
func TestStandbyOfTheSameNameOnTwoCards(t *testing.T) {
	e := newEnv(t)
	write(t, filepath.Join(e.root, "sys/class/drm/card0-Virtual-1/status"), "disconnected\n")
	write(t, filepath.Join(e.root, "sys/class/drm/card1-Virtual-1/status"), "disconnected\n")
	e.check.Baseline = &state.Baseline{Wired: 1, WiredLink: 1, Cards: 2, Connected: 2}
	write(t, filepath.Join(e.root, "sys/class/net/eth0/device/uevent"), "")
	e.runtime(func(r *state.Runtime) {
		r.Outputs = nil
		r.Display = map[string]state.DisplayState{"Virtual-1": {Power: state.PowerOff, Method: "cec"}}
	})
	if failed(e.check.Check(context.Background()), "outputs") {
		t.Fatal("two screens in standby counted as one")
	}
}

// A normal boot of the update's target slot labels its report with the
// installation it runs, so the same version installed there again (after
// GRUB skipped the slot, ADR-0015) is a trial, not committed by it.
func TestNormalBootReportDoesntEndALaterTrial(t *testing.T) {
	e := newEnv(t)
	upd := filepath.Join(e.cfg.StateDir(), "update.json")
	if err := state.SaveUpdate(upd, state.Update{State: api.UpdateRunning, Version: "0.2.0", TargetSlot: "B", Attempt: 1}); err != nil {
		t.Fatal(err)
	}
	e.check.SysRoot = e.root
	write(t, filepath.Join(e.root, "proc/uptime"), "400.0 1.0\n")
	out, err := e.check.Run(context.Background(), false)
	if err != nil || !out.Report.Committed || out.Report.Attempt != 1 {
		t.Fatalf("normal boot: %+v %v", out, err)
	}
	e.rauc.marks = nil
	if err := state.SaveUpdate(upd, state.Update{State: api.UpdateActivating, Version: "0.2.0", TargetSlot: "B", Attempt: 2}); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(e.root, "proc/uptime"), "30.0 1.0\n")
	e.runtime(func(r *state.Runtime) { r.BackendOK = time.Time{}; r.BackendError = "no network yet" })
	ctx, cancel := context.WithTimeout(context.Background(), time.Second) // a trial waits
	defer cancel()
	out, err = e.check.Run(ctx, false)
	if out != nil && !out.Report.Trial || slices.Contains(e.rauc.marks, "good:booted") {
		t.Fatalf("not a trial: %+v %v marks %v", out, err, e.rauc.marks)
	}
}

// The update's slot labels only its own report: another slot's is 0.
func TestNormalBootReportOfAnotherSlotHasNoAttempt(t *testing.T) {
	e := newEnv(t)
	if err := state.SaveUpdate(filepath.Join(e.cfg.StateDir(), "update.json"),
		state.Update{State: api.UpdateRunning, Version: "0.2.0", TargetSlot: "A", Attempt: 1}); err != nil {
		t.Fatal(err)
	}
	e.check.SysRoot = e.root
	write(t, filepath.Join(e.root, "proc/uptime"), "400.0 1.0\n")
	if out, err := e.check.Run(context.Background(), false); err != nil || out.Report.Attempt != 0 {
		t.Fatalf("%+v %v", out, err)
	}
}

// A grubenv rewrite killed before it released its hold (the check then runs
// again): the trial's commit releases it, or no update could start before
// the next reboot.
func TestTrialCommitReleasesALeftoverHold(t *testing.T) {
	e := newEnv(t)
	e.trial("B")
	if err := config.WriteFileAtomic(e.cfg.UpdateHoldPath(), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := e.check.Run(context.Background(), false); err != nil || !out.Report.Committed {
		t.Fatalf("%+v %v", out, err)
	}
	if held(e) {
		t.Fatal("updates still held after the commit")
	}
}

func TestOnTrial(t *testing.T) {
	for _, c := range []struct {
		state, target, booted string
		want                  bool
	}{
		{api.UpdateActivating, "B", "B", true},
		{api.UpdateInstalled, "B", "B", true},
		{api.UpdateActivating, "B", "A", false},
		{api.UpdateRunning, "B", "B", false},
		{api.UpdateIdle, "", "A", false},
		{api.UpdateRolledBack, "B", "A", false},
	} {
		if got := OnTrial(state.Update{State: c.state, TargetSlot: c.target}, c.booted); got != c.want {
			t.Errorf("%+v: %v", c, got)
		}
	}
}
