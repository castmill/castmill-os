package updater

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/castmill/castmill-os/agent/internal/api"
	"github.com/castmill/castmill-os/agent/internal/config"
	"github.com/castmill/castmill-os/agent/internal/maintenance"
	"github.com/castmill/castmill-os/agent/internal/rauc"
	"github.com/castmill/castmill-os/agent/internal/state"
)

// fakeDevice simulates RAUC + bootloader for two slots.
type fakeDevice struct {
	booted     string            // bootname
	versions   map[string]string // bootname -> bundle version
	primary    string            // slot the bootloader tries next
	installErr error
	installs   int
	reboots    int
	marks      []string
	bad        map[string]bool // bootname -> marked bad
	markErr    error           // returned by Mark("active", "booted")
	otherErr   error           // returned by Mark("active", "other")
	otherLost  bool            // Mark("active", "other") switches, then errs (lost reply)
	badErr     error           // returned by Mark("bad", "other")
	rebootErr  error           // returned by Reboot
}

func (f *fakeDevice) other() string {
	if f.booted == "A" {
		return "B"
	}
	return "A"
}

func (f *fakeDevice) Status(context.Context) (*rauc.Status, error) {
	st := &rauc.Status{BootSlot: f.booted}
	for i, b := range []string{"A", "B"} {
		s := rauc.Slot{Name: "rootfs." + string(rune('0'+i)), Class: "rootfs", Bootname: b, State: "inactive", BundleVersion: f.versions[b]}
		if b == f.booted {
			s.State = "booted"
		}
		s.BootStatus = "good"
		if f.bad[b] {
			s.BootStatus = "bad"
		}
		st.Slots = append(st.Slots, s)
	}
	return st, nil
}

func (f *fakeDevice) Install(_ context.Context, src string, _ rauc.InstallOptions, p func(rauc.Progress)) error {
	f.installs++
	if f.installErr != nil {
		return f.installErr
	}
	if p != nil {
		p(rauc.Progress{Percent: 50})
	}
	f.versions[f.other()] = "v-from-" + src
	return nil
}

func (f *fakeDevice) Mark(_ context.Context, st, slot string) error {
	f.marks = append(f.marks, st+":"+slot)
	if st == "active" && slot == "other" {
		if f.otherErr != nil {
			return f.otherErr
		}
		f.primary = f.other()
		if f.otherLost {
			return errors.New("dbus: reply lost")
		}
	}
	if st == "active" && slot == "booted" {
		if f.markErr != nil {
			return f.markErr
		}
		f.primary = f.booted
	}
	if st == "bad" && slot == "other" {
		if f.badErr != nil {
			return f.badErr
		}
		if f.bad == nil {
			f.bad = map[string]bool{}
		}
		f.bad[f.other()] = true
	}
	if st == "bad" && slot == "booted" {
		if f.bad == nil {
			f.bad = map[string]bool{}
		}
		f.bad[f.booted] = true
	}
	if st == "good" && slot == "booted" {
		delete(f.bad, f.booted)
	}
	return nil
}

func (f *fakeDevice) Reboot(context.Context) error { f.reboots++; return f.rebootErr }

type harness struct {
	t   *testing.T
	dir string
	dev *fakeDevice
	now time.Time
	pol maintenance.Policy
	// bootID is the kernel's boot ID: boot() starts a new one, restart()
	// keeps it.
	bootID int
}

func newHarness(t *testing.T) *harness {
	return &harness{t: t, dir: t.TempDir(),
		dev: &fakeDevice{booted: "A", primary: "A", versions: map[string]string{"A": "v-old"}},
		now: time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC), // noon: outside the default window
		pol: maintenance.Policy{Location: time.UTC, TimeTrusted: true}}
}

// boot creates a fresh Updater, as after a reboot of the device.
func (h *harness) boot() *Updater {
	h.bootID++
	return h.restart()
}

// restart creates a fresh Updater in the same boot (the agent restarted).
func (h *harness) restart() *Updater {
	u := &Updater{RAUC: h.dev, Rebooter: h.dev, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		StatePath: filepath.Join(h.dir, "update.json"), HealthPath: filepath.Join(h.dir, "health.json"),
		Policy: func() maintenance.Policy { return h.pol }, Now: func() time.Time { return h.now },
		BootID:       func() string { return fmt.Sprintf("boot-%d", h.bootID) },
		RejectedPath: filepath.Join(h.dir, "rejected")}
	if err := u.Resume(context.Background()); err != nil {
		h.t.Fatal(err)
	}
	return u
}

// health writes the health check's report on the trial of the saved update,
// as castmill-health does (slot, version and attempt).
func (h *harness) health(slot string, committed bool, result string) {
	cur := state.LoadUpdate(filepath.Join(h.dir, "update.json"))
	if err := config.WriteJSONAtomic(filepath.Join(h.dir, "health.json"), api.HealthReport{Slot: slot,
		Version: cur.Version, Attempt: cur.Attempt, Trial: true,
		Committed: committed, Result: result, Checks: []api.HealthCheck{{Name: "frames", OK: result == "pass", Detail: "x"}}}, 0o644); err != nil {
		h.t.Fatal(err)
	}
}

// guardNote writes castmill-trial-guard's note on the saved update's trial.
func (h *harness) guardNote(reason string) {
	cur := state.LoadUpdate(filepath.Join(h.dir, "update.json"))
	if err := os.WriteFile(filepath.Join(h.dir, "trial-guard"), []byte(fmt.Sprintf("attempt %d\n%s\n", cur.Attempt, reason)), 0o644); err != nil {
		h.t.Fatal(err)
	}
}

// loopRejection writes the health check's record of a boot-loop rejection.
func (h *harness) loopRejection(slot, version string) {
	if err := config.WriteJSONAtomic(filepath.Join(h.dir, state.LoopRejectionFile),
		state.LoopRejection{Slot: slot, Version: version, BootID: "boot-x"}, 0o644); err != nil {
		h.t.Fatal(err)
	}
}

func step(t *testing.T, u *Updater) {
	t.Helper()
	if err := u.Step(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestHappyPath(t *testing.T) {
	h := newHarness(t)
	u := h.boot()
	u.SetDesired(&api.Desired{Version: "v-from-url1", BundleURL: "url1"})
	step(t, u)
	if s := u.Status(); s.State != api.UpdateInstalled || s.Progress != 100 {
		t.Fatalf("after install: %+v", s)
	}
	step(t, u) // noon: outside window
	if h.dev.reboots != 0 {
		t.Fatal("rebooted outside the maintenance window")
	}

	// Power cut before the window: the bootloader must still boot the old slot.
	h.dev.booted = h.dev.primary
	u = h.boot()
	if h.dev.booted != "A" || u.Status().State != api.UpdateInstalled {
		t.Fatalf("power cut activated the update: booted=%s state=%s", h.dev.booted, u.Status().State)
	}

	h.now = time.Date(2026, 11, 24, 3, 15, 0, 0, time.UTC)
	step(t, u)
	if h.dev.reboots != 1 || u.Status().State != api.UpdateActivating || h.dev.primary != "B" {
		t.Fatalf("activation: reboots=%d state=%s primary=%s", h.dev.reboots, u.Status().State, h.dev.primary)
	}

	// Reboot into B; health still pending.
	h.dev.booted = "B"
	u = h.boot()
	if s := u.Status().State; s != api.UpdateActivating {
		t.Fatalf("before commit: %s", s)
	}
	h.health("B", true, "pass")
	u.RefreshCommit("B")
	if s := u.Status().State; s != api.UpdateRunning {
		t.Fatalf("after commit: %s", s)
	}
	u.MarkReported()
	if s := u.Status().State; s != api.UpdateIdle {
		t.Fatalf("after report: %s", s)
	}
	step(t, u) // desired == booted: nothing to do
	if h.dev.installs != 1 {
		t.Fatalf("reinstalled the running version")
	}
}

func TestRollbackNotRetried(t *testing.T) {
	h := newHarness(t)
	h.pol.Windows = []api.Window{{Start: "00:00", End: "00:00"}} // always
	u := h.boot()
	u.SetDesired(&api.Desired{Version: "v-from-bad", BundleURL: "bad"})
	step(t, u)
	step(t, u)
	if u.Status().State != api.UpdateActivating {
		t.Fatalf("state %s", u.Status().State)
	}
	// B boots, health fails -> mark-bad -> bootloader falls back to A.
	h.health("B", false, "fail")
	h.dev.booted = "A"
	u = h.boot()
	s := u.Status()
	if s.State != api.UpdateRolledBack || s.LastError == "" {
		t.Fatalf("expected rolled_back with reason, got %+v", s)
	}
	u.SetDesired(&api.Desired{Version: "v-from-bad", BundleURL: "bad"})
	step(t, u)
	if h.dev.installs != 1 {
		t.Fatal("a rolled-back version was installed again")
	}
	// A new version is accepted.
	u.SetDesired(&api.Desired{Version: "v-from-good", BundleURL: "good"})
	step(t, u)
	if h.dev.installs != 2 || u.Status().State != api.UpdateInstalled {
		t.Fatalf("new version not installed: %+v", u.Status())
	}
}

// failTrial installs and activates the desired version, then makes its
// trial fail (the health check rejects B, the bootloader boots A).
func (h *harness) failTrial(u *Updater, d *api.Desired) *Updater {
	h.t.Helper()
	h.dev.booted = "A"
	u.SetDesired(d)
	step(h.t, u)
	step(h.t, u)
	if u.Status().State != api.UpdateActivating {
		h.t.Fatalf("not activated: %+v", u.Status())
	}
	h.health("B", false, "fail")
	return h.boot()
}

// ADR-0014, rule 5: a failed trial is retried from the next window; the
// third failure rejects the version, and that is remembered after other
// versions and restarts.
func TestFailedTrialRetriedThenRejected(t *testing.T) {
	h := newHarness(t)
	h.pol.Windows = []api.Window{{Start: "02:00", End: "05:00"}}
	h.now = time.Date(2026, 11, 23, 3, 0, 0, 0, time.UTC)
	bad := &api.Desired{Version: "v-bad", BundleURL: "bad"}
	u := h.failTrial(h.boot(), bad)
	if s := u.Status(); s.State != api.UpdateRolledBack || !strings.Contains(s.LastError, "1 of 3") {
		t.Fatalf("first failure: %+v", s)
	}
	// Not again before the next window, "Update now" included.
	u.SetDesired(&api.Desired{Version: "v-bad", BundleURL: "bad", ActivatePolicy: api.ActivateNow})
	step(t, u)
	if h.dev.installs != 1 {
		t.Fatalf("retried before the next window: %d installs", h.dev.installs)
	}
	for i := 2; i <= 3; i++ {
		h.now = h.now.Add(24 * time.Hour)
		u = h.failTrial(u, bad)
	}
	if s := u.Status(); s.State != api.UpdateRolledBack || !strings.Contains(s.LastError, "3 of 3") {
		t.Fatalf("third failure: %+v", s)
	}
	// Rejected for good: another version installs, the bad one doesn't.
	h.now = h.now.Add(24 * time.Hour)
	u.SetDesired(&api.Desired{Version: "v-other", BundleURL: "other"})
	step(t, u)
	if u.Status().State != api.UpdateInstalled {
		t.Fatalf("other version: %+v", u.Status())
	}
	u = h.boot()
	n := h.dev.installs
	u.SetDesired(bad)
	step(t, u)
	if h.dev.installs != n {
		t.Fatalf("a rejected version was installed again")
	}
}

// ADR-0014, rule 1: no activation while Castmill isn't reached; rule 2 and
// 4: the activation records the baseline and the trial's length.
func TestActivationNeedsCastmillAndRecordsTheBaseline(t *testing.T) {
	h := newHarness(t)
	h.pol.Windows = []api.Window{{Start: "02:00", End: "05:00"}}
	h.now = time.Date(2026, 11, 23, 3, 10, 0, 0, time.UTC)
	reachable := false
	u := h.boot()
	u.Reachable = func() bool { return reachable }
	u.Baseline = func() state.Baseline { return state.Baseline{Wired: 1, WiredLink: 1, Cards: 1, Connected: 2} }
	u.SetDesired(&api.Desired{Version: "v1", BundleURL: "u"})
	step(t, u)
	step(t, u)
	if s := u.Status(); s.State != api.UpdateInstalled || h.dev.reboots != 0 {
		t.Fatalf("activated without Castmill: %+v", s)
	}
	reachable = true
	step(t, u)
	if h.dev.reboots != 1 {
		t.Fatalf("not activated once reached")
	}
	st := state.LoadUpdate(u.StatePath)
	if st.Baseline == nil || st.Baseline.Connected != 2 {
		t.Fatalf("baseline %+v", st.Baseline)
	}
	// Activated at 03:10: the trial lasts until 02:00 the night after next
	// (the first window start at least 12 h later): 22 h 50 min.
	if got := time.Duration(st.TrialSeconds) * time.Second; got != 22*time.Hour+50*time.Minute {
		t.Fatalf("trial for %s", got)
	}
}

// A rollback by castmill-trial-guard is reported with the guard's reason.
func TestTrialGuardReason(t *testing.T) {
	h := newHarness(t)
	h.pol.Windows = []api.Window{{Start: "00:00", End: "00:00"}}
	u := h.boot()
	u.SetDesired(&api.Desired{Version: "v1", BundleURL: "u"})
	step(t, u)
	step(t, u)
	h.guardNote("health check silent for 5 minutes")
	h.dev.booted = "A"
	u = h.boot()
	if s := u.Status(); !strings.Contains(s.LastError, "trial guard: health check silent") {
		t.Fatalf("%+v", s)
	}
	if _, err := os.Stat(filepath.Join(h.dir, "trial-guard")); err == nil {
		t.Fatal("the guard's note was kept")
	}
}

// While the health check is rejecting the booted slot, nothing is installed.
func TestHoldBlocksUpdates(t *testing.T) {
	h := newHarness(t)
	h.pol.Windows = []api.Window{{Start: "00:00", End: "00:00"}} // always
	u := h.boot()
	hold := true
	u.Hold = func() (bool, func()) { return hold, func() {} }
	u.SetDesired(&api.Desired{Version: "v-from-url1", BundleURL: "url1"})
	step(t, u)
	if h.dev.installs != 0 {
		t.Fatal("installed while held")
	}
	hold = false
	step(t, u)
	if h.dev.installs != 1 {
		t.Fatalf("installs %d", h.dev.installs)
	}
}

// A pending update superseded by a version that isn't installed (here one
// that rolled back before) keeps its state: its slot holds an untried update.
func TestSupersededPendingUpdateKeepsItsState(t *testing.T) {
	h := newHarness(t)
	u := h.boot()
	u.SetDesired(&api.Desired{Version: "v-from-url1", BundleURL: "url1"})
	step(t, u)
	u.set(func(s *state.Update) { s.Rejected = []string{state.VersionKey("v-bad")} })
	u.SetDesired(&api.Desired{Version: "v-bad", BundleURL: "bad"})
	step(t, u)
	if s := u.Status(); s.State != api.UpdateInstalled || s.Version != "v-from-url1" || h.dev.installs != 1 {
		t.Fatalf("%+v, installs %d", s, h.dev.installs)
	}
}

// The update passed its trial and was committed, then the health check's
// boot-loop guard rejected its slot and the old one booted.
func TestRejectedAfterCommitNotRetried(t *testing.T) {
	h := newHarness(t)
	h.pol.Windows = []api.Window{{Start: "00:00", End: "00:00"}} // always
	u := h.boot()
	desired := &api.Desired{Version: "v-from-loops", BundleURL: "loops"}
	u.SetDesired(desired)
	step(t, u)
	step(t, u)
	h.dev.booted = "B"
	h.health("B", true, "pass")
	u = h.boot()
	u.MarkReported()
	if s := u.Status().State; s != api.UpdateIdle {
		t.Fatalf("after commit: %s", s)
	}
	// An unrelated reboot of the committed slot changes nothing.
	u = h.boot()
	if s := u.Status().State; s != api.UpdateIdle {
		t.Fatalf("after a reboot: %s", s)
	}

	h.loopRejection("B", "v-from-loops")
	_ = h.dev.Mark(context.Background(), "bad", "booted")
	h.dev.booted = "A"
	u = h.boot()
	if s := u.Status(); s.State != api.UpdateRolledBack || s.LastError == "" {
		t.Fatalf("expected rolled_back with reason, got %+v", s)
	}
	u.SetDesired(desired)
	step(t, u)
	if h.dev.installs != 1 {
		t.Fatal("a rejected version was installed again")
	}
	// Still skipped after another restart of the agent.
	u = h.boot()
	u.SetDesired(desired)
	step(t, u)
	if h.dev.installs != 1 {
		t.Fatal("a rejected version was installed again after a restart")
	}
}

func TestInterruptedInstallRestarts(t *testing.T) {
	h := newHarness(t)
	u := h.boot()
	u.set(func(s *state.Update) { s.State = api.UpdateInstalling; s.Version = "v-x" })
	u = h.boot()
	if s := u.Status(); s.State != api.UpdateIdle {
		t.Fatalf("interrupted install should reset to idle: %+v", s)
	}
}

func TestInstallFailureBacksOff(t *testing.T) {
	h := newHarness(t)
	h.dev.installErr = errors.New("signature verification failed")
	u := h.boot()
	u.SetDesired(&api.Desired{Version: "v1", BundleURL: "u"})
	if err := u.Step(context.Background()); err == nil {
		t.Fatal("expected error")
	}
	if s := u.Status(); s.State != api.UpdateFailed || s.LastError == "" {
		t.Fatalf("%+v", s)
	}
	_ = u.Step(context.Background())
	if h.dev.installs != 1 {
		t.Fatal("retried without back-off")
	}
	h.now = h.now.Add(2 * time.Minute)
	_ = u.Step(context.Background())
	if h.dev.installs != 2 {
		t.Fatal("did not retry after back-off")
	}
}

func TestPinnedAndApplyNow(t *testing.T) {
	h := newHarness(t)
	u := h.boot()
	u.SetDesired(&api.Desired{Version: "v1", BundleURL: "u", Pinned: true})
	step(t, u)
	if h.dev.installs != 0 {
		t.Fatal("installed while pinned")
	}
	u.SetDesired(&api.Desired{Version: "v-from-u", BundleURL: "u"})
	step(t, u)
	if err := u.ForceActivate(); err != nil {
		t.Fatal(err)
	}
	h.pol.TimeTrusted = false
	step(t, u)
	if h.dev.reboots != 1 {
		t.Fatal("apply-now did not reboot")
	}
}

// downRAUC doesn't answer status requests while down is set.
type downRAUC struct {
	rauc.Client
	down bool
}

func (d *downRAUC) Status(ctx context.Context) (*rauc.Status, error) {
	if d.down {
		return nil, errors.New("no answer")
	}
	return d.Client.Status(ctx)
}

// RAUC doesn't answer when the agent starts after a slot was rejected: the
// rejection is recorded once it does, and nothing is installed before that.
func TestRejectionRecordedOnceRAUCAnswers(t *testing.T) {
	h := newHarness(t)
	h.pol.Windows = []api.Window{{Start: "00:00", End: "00:00"}} // always
	u := h.boot()
	desired := &api.Desired{Version: "v-from-loops", BundleURL: "loops"}
	u.SetDesired(desired)
	step(t, u)
	step(t, u)
	h.dev.booted = "B"
	h.health("B", true, "pass")
	u = h.boot()
	u.MarkReported()
	h.loopRejection("B", "v-from-loops")
	_ = h.dev.Mark(context.Background(), "bad", "booted")
	h.dev.booted = "A"

	r := &downRAUC{Client: h.dev, down: true}
	u = &Updater{RAUC: r, Rebooter: h.dev, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		StatePath: filepath.Join(h.dir, "update.json"), HealthPath: filepath.Join(h.dir, "health.json"),
		Policy: func() maintenance.Policy { return h.pol }, Now: func() time.Time { return h.now }}
	if err := u.Resume(context.Background()); err == nil {
		t.Fatal("no error")
	}
	u.SetDesired(desired)
	if err := u.Step(context.Background()); err == nil || h.dev.installs != 1 {
		t.Fatalf("err %v, installs %d", err, h.dev.installs)
	}
	r.down = false
	step(t, u)
	if s := u.Status(); s.State != api.UpdateRolledBack || h.dev.installs != 1 {
		t.Fatalf("%+v, installs %d", s, h.dev.installs)
	}
}

// The "installing" state can't be saved: nothing is installed (the health
// check relies on reading it) and the state stays as it was.
func TestNoInstallWithoutTheSavedState(t *testing.T) {
	h := newHarness(t)
	u := h.boot()
	if err := os.WriteFile(filepath.Join(h.dir, "file"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	u.StatePath = filepath.Join(h.dir, "file", "update.json")
	u.SetDesired(&api.Desired{Version: "v-from-url1", BundleURL: "url1"})
	if err := u.Step(context.Background()); err == nil || h.dev.installs != 0 || u.Status().State != api.UpdateIdle {
		t.Fatalf("err %v, installs %d, state %s", err, h.dev.installs, u.Status().State)
	}
}

// The booted slot is marked bad (rejected, the reboot didn't happen yet):
// nothing is installed into the other one, which boots next.
func TestNoInstallWhileTheBootedSlotIsBad(t *testing.T) {
	h := newHarness(t)
	u := h.boot()
	_ = h.dev.Mark(context.Background(), "bad", "booted")
	u.SetDesired(&api.Desired{Version: "v-from-url1", BundleURL: "url1"})
	step(t, u)
	if h.dev.installs != 0 {
		t.Fatal("installed into the fallback slot")
	}
	_ = h.dev.Mark(context.Background(), "good", "booted")
	step(t, u)
	if h.dev.installs != 1 {
		t.Fatalf("installs %d", h.dev.installs)
	}
}

// RAUC switched slots but the agent never recorded the activation (a power
// cut right then): the update is still on trial.
func TestUnrecordedActivationIsATrial(t *testing.T) {
	h := newHarness(t)
	u := h.boot()
	u.SetDesired(&api.Desired{Version: "v-from-url1", BundleURL: "url1"})
	step(t, u)
	if s := u.Status().State; s != api.UpdateInstalled {
		t.Fatalf("after install: %s", s)
	}
	h.dev.primary, h.dev.booted = "B", "B"
	u = h.boot()
	if s := u.Status().State; s != api.UpdateActivating {
		t.Fatalf("booted the installed slot: %s", s)
	}
	h.health("B", true, "pass")
	u.RefreshCommit("B")
	if s := u.Status().State; s != api.UpdateRunning {
		t.Fatalf("after commit: %s", s)
	}
}

// When the hold's lock is released, "installing" is already saved and RAUC
// hasn't been asked yet: the health check, which takes the lock before it
// reads the state, can't miss an installation.
func TestInstallingIsSavedUnderTheHoldLock(t *testing.T) {
	h := newHarness(t)
	u := h.boot()
	var saved string
	installs := -1
	u.Hold = func() (bool, func()) {
		return false, func() {
			saved, installs = state.LoadUpdate(u.StatePath).State, h.dev.installs
		}
	}
	u.SetDesired(&api.Desired{Version: "v-from-url1", BundleURL: "url1"})
	step(t, u)
	if saved != api.UpdateInstalling || installs != 0 || h.dev.installs != 1 {
		t.Fatalf("at release: state %q, installs %d; installs after %d", saved, installs, h.dev.installs)
	}
}

// A failed trial waiting for its retry is not turned into a rejection when
// the agent restarts (the migration of old states must leave it alone).
func TestFailedTrialSurvivesAgentRestart(t *testing.T) {
	h := newHarness(t)
	h.pol.Windows = []api.Window{{Start: "02:00", End: "05:00"}}
	h.now = time.Date(2026, 11, 23, 3, 0, 0, 0, time.UTC)
	bad := &api.Desired{Version: "v-bad", BundleURL: "bad"}
	u := h.failTrial(h.boot(), bad)
	u = h.boot() // the agent restarts before the retry
	h.now = h.now.Add(24 * time.Hour)
	u.SetDesired(bad)
	step(t, u)
	if h.dev.installs != 2 {
		t.Fatalf("not retried after an agent restart: %+v, installs %d", u.Status(), h.dev.installs)
	}
}

// The trial never outlasts castmill-trial-guard's 36 hours: 30 hours at most.
func TestTrialLengthIsCapped(t *testing.T) {
	h := newHarness(t)
	// Only on Sundays (2026-11-22 is one): the next start is a week away.
	h.pol.Windows = []api.Window{{Days: []string{"sun"}, Start: "02:00", End: "05:00"}}
	h.now = time.Date(2026, 11, 22, 3, 0, 0, 0, time.UTC)
	u := h.boot()
	u.SetDesired(&api.Desired{Version: "v1", BundleURL: "u"})
	step(t, u)
	step(t, u)
	if st := state.LoadUpdate(u.StatePath); time.Duration(st.TrialSeconds)*time.Second != 30*time.Hour {
		t.Fatalf("trial for %ds", st.TrialSeconds)
	}
}

// A retry waits for a trusted clock, and a retry time far ahead (a wrong
// clock when it was computed) doesn't block the version for good.
func TestRetryNeedsATrustedClock(t *testing.T) {
	h := newHarness(t)
	h.pol.Windows = []api.Window{{Start: "02:00", End: "05:00"}}
	h.now = time.Date(2026, 11, 23, 3, 0, 0, 0, time.UTC)
	bad := &api.Desired{Version: "v-bad", BundleURL: "bad"}
	u := h.failTrial(h.boot(), bad)
	h.now = h.now.Add(24 * time.Hour)
	h.pol.TimeTrusted = false
	u.SetDesired(bad)
	step(t, u)
	if h.dev.installs != 1 {
		t.Fatal("retried on an untrusted clock")
	}
	// A retry time a year ahead: ignored once the clock is trusted.
	h.pol.TimeTrusted = true
	u.set(func(s *state.Update) { s.Retry[state.VersionKey("v-bad")] = h.now.Add(365 * 24 * time.Hour) })
	step(t, u)
	if h.dev.installs != 1 {
		t.Fatal("a retry time from a wrong clock let the version through at once")
	}
	if st := state.LoadUpdate(u.StatePath); st.Retry[state.VersionKey("v-bad")].Sub(h.now) > 24*time.Hour {
		t.Fatalf("retry time not recomputed: %s", st.Retry[state.VersionKey("v-bad")])
	}
}

// A commit while the agent keeps running is picked up, and clears the
// version's failed trials.
func TestCommitPickedUpWhileRunning(t *testing.T) {
	h := newHarness(t)
	h.pol.Windows = []api.Window{{Start: "02:00", End: "05:00"}}
	h.now = time.Date(2026, 11, 23, 3, 0, 0, 0, time.UTC)
	d := &api.Desired{Version: "v1", BundleURL: "u"}
	u := h.failTrial(h.boot(), d) // one failure
	h.now = h.now.Add(24 * time.Hour)
	u.SetDesired(d)
	step(t, u)
	step(t, u)
	if u.Status().State != api.UpdateActivating {
		t.Fatalf("%+v", u.Status())
	}
	h.dev.booted = "B" // the reboot into the new slot; the agent restarts
	u = h.boot()
	h.health("B", true, "pass") // castmill-health commits after the agent started
	step(t, u)
	if s := u.Status(); s.State != api.UpdateRunning {
		t.Fatalf("commit not picked up: %+v", s)
	}
	if st := state.LoadUpdate(u.StatePath); st.Failures[state.VersionKey("v1")] != 0 || len(st.Retry) != 0 {
		t.Fatalf("failures not cleared: %+v", st)
	}
}

// After a committed update the next version is installed, without anything
// acknowledging the first one (nothing calls MarkReported on a device).
func TestNextVersionAfterACommittedOne(t *testing.T) {
	h := newHarness(t)
	h.pol.Windows = []api.Window{{Start: "00:00", End: "00:00"}}
	u := h.boot()
	u.SetDesired(&api.Desired{Version: "v1", BundleURL: "u1"})
	step(t, u)
	step(t, u)
	h.dev.booted, h.dev.versions["B"] = "B", "v1"
	h.health("B", true, "pass")
	u = h.boot()
	if s := u.Status(); s.State != api.UpdateRunning {
		t.Fatalf("%+v", s)
	}
	u.SetDesired(&api.Desired{Version: "v2", BundleURL: "u2"})
	step(t, u)
	if h.dev.installs != 2 || u.Status().State != api.UpdateInstalled {
		t.Fatalf("second version not installed: %+v, installs %d", u.Status(), h.dev.installs)
	}
}

// A trial recorded as "installed" (power cut right after the activation)
// that castmill-trial-guard rolled back counts as a failed trial.
func TestGuardRollbackOfAnInstalledTrial(t *testing.T) {
	h := newHarness(t)
	h.pol.Windows = []api.Window{{Start: "02:00", End: "05:00"}}
	h.now = time.Date(2026, 11, 23, 3, 0, 0, 0, time.UTC)
	u := h.boot()
	u.SetDesired(&api.Desired{Version: "v1", BundleURL: "u"})
	step(t, u) // installed; the activation isn't recorded
	h.guardNote("health check silent for 5 minutes")
	u = h.boot() // booted A again after the guard's rollback
	if s := u.Status(); s.State != api.UpdateRolledBack || !strings.Contains(s.LastError, "trial guard") {
		t.Fatalf("%+v", s)
	}
	step(t, u)
	if h.dev.reboots != 0 {
		t.Fatal("activated again at once")
	}
}

// A trial that fails on an untrusted clock gets its retry time once the
// clock is trusted; another version installed in between doesn't erase it.
func TestRetryTimeSurvivesClockAndOtherVersions(t *testing.T) {
	h := newHarness(t)
	h.pol.Windows = []api.Window{{Start: "02:00", End: "05:00"}}
	h.now = time.Date(2026, 11, 23, 3, 0, 0, 0, time.UTC)
	bad := &api.Desired{Version: "v-bad", BundleURL: "bad"}
	u := h.boot()
	u.SetDesired(bad)
	step(t, u)
	step(t, u)
	h.pol.TimeTrusted = false
	h.health("B", false, "fail")
	u = h.boot()
	if st := state.LoadUpdate(u.StatePath); !st.Retry[state.VersionKey("v-bad")].IsZero() {
		t.Fatalf("retry time from an untrusted clock: %s", st.Retry[state.VersionKey("v-bad")])
	}
	h.pol.TimeTrusted = true
	u.SetDesired(&api.Desired{Version: "v-bad", BundleURL: "bad", ActivatePolicy: api.ActivateNow})
	step(t, u)
	if h.dev.installs != 1 {
		t.Fatal("retried in the same window")
	}
	// Another version starts installing (and fails), then v-bad is offered again.
	h.dev.installErr = errors.New("download failed")
	u.SetDesired(&api.Desired{Version: "v-other", BundleURL: "other"})
	_ = u.Step(context.Background())
	h.dev.installErr = nil
	u.SetDesired(&api.Desired{Version: "v-bad", BundleURL: "bad", ActivatePolicy: api.ActivateNow})
	h.now = h.now.Add(10 * time.Minute)
	step(t, u)
	if h.dev.installs != 2 { // v-other's attempt only
		t.Fatalf("v-bad retried before its window: installs %d", h.dev.installs)
	}
	h.now = h.now.Add(24 * time.Hour)
	step(t, u)
	if h.dev.installs != 3 {
		t.Fatalf("v-bad not retried in the next window: installs %d", h.dev.installs)
	}
}

// The baseline must be saved before the slot is activated: without it the
// new slot's trial would run without its rules.
func TestNoActivationWithoutSavingTheBaseline(t *testing.T) {
	h := newHarness(t)
	h.pol.Windows = []api.Window{{Start: "00:00", End: "00:00"}}
	u := h.boot()
	u.SetDesired(&api.Desired{Version: "v1", BundleURL: "u"})
	step(t, u)
	if u.Status().State != api.UpdateInstalled {
		t.Fatalf("%+v", u.Status())
	}
	blocked := filepath.Join(h.dir, "blocked")
	os.WriteFile(blocked, nil, 0o644) // a file where the directory should be
	u.StatePath = filepath.Join(blocked, "update.json")
	if err := u.Step(context.Background()); err == nil {
		t.Fatal("activated without saving the baseline")
	}
	if h.dev.reboots != 0 || slices.Contains(h.dev.marks, "active:other") {
		t.Fatalf("activated: marks %v, reboots %d", h.dev.marks, h.dev.reboots)
	}
}

// Reports and notes of another attempt don't count: an old failure of the
// same version on the same slot neither fails a new installation nor an old
// commit ends a new trial.
func TestOutcomesMatchTheirAttempt(t *testing.T) {
	h := newHarness(t)
	h.pol.Windows = []api.Window{{Start: "02:00", End: "05:00"}}
	h.now = time.Date(2026, 11, 23, 3, 0, 0, 0, time.UTC)
	d := &api.Desired{Version: "v1", BundleURL: "u"}
	u := h.failTrial(h.boot(), d) // attempt 1 failed; its report stays
	h.now = h.now.Add(24 * time.Hour)
	u.SetDesired(d)
	step(t, u) // attempt 2 installed, not activated yet
	if st := state.LoadUpdate(u.StatePath); st.Attempt != 2 || st.State != api.UpdateInstalled {
		t.Fatalf("%+v", st)
	}
	h.dev.versions["B"] = "v1" // the slot holds the new installation
	u = h.boot()               // restart: attempt 1's failure must not count against attempt 2
	if st := state.LoadUpdate(u.StatePath); st.State != api.UpdateInstalled || st.Failures[state.VersionKey("v1")] != 1 {
		t.Fatalf("an old report failed the new installation: %+v", st)
	}
	// A guard note of attempt 1 doesn't count either.
	os.WriteFile(filepath.Join(h.dir, "trial-guard"), []byte("attempt 1\nold\n"), 0o644)
	u = h.boot()
	if st := state.LoadUpdate(u.StatePath); st.State != api.UpdateInstalled || st.Failures[state.VersionKey("v1")] != 1 {
		t.Fatalf("an old note failed the new installation: %+v", st)
	}
}

// Power cut after the activation started and before it was recorded, then
// the trial failed before anything wrote an outcome: still a failed trial.
func TestUnrecordedActivationThatFailed(t *testing.T) {
	h := newHarness(t)
	h.pol.Windows = []api.Window{{Start: "02:00", End: "05:00"}}
	h.now = time.Date(2026, 11, 23, 3, 0, 0, 0, time.UTC)
	u := h.boot()
	u.SetDesired(&api.Desired{Version: "v1", BundleURL: "u"})
	step(t, u)
	h.dev.versions["B"] = "v1"
	// What the activation saves before RAUC switches slots, without the
	// "activating" that follows it.
	u.set(func(s *state.Update) { s.ActivationIntent = s.Attempt })
	u = h.boot() // A again, no report, no note
	if s := u.Status(); s.State != api.UpdateRolledBack {
		t.Fatalf("%+v", s)
	}
	step(t, u)
	if h.dev.reboots != 0 {
		t.Fatal("activated again at once")
	}
}

// A target written with a leading "v" is the committed version, not a new one.
func TestCommittedTargetWithALeadingV(t *testing.T) {
	h := newHarness(t)
	h.pol.Windows = []api.Window{{Start: "00:00", End: "00:00"}}
	u := h.boot()
	u.SetDesired(&api.Desired{Version: "v0.7.0", BundleURL: "u"})
	step(t, u)
	step(t, u)
	h.dev.booted, h.dev.versions["B"] = "B", "0.7.0"
	h.health("B", true, "pass")
	u = h.boot()
	u.SetDesired(&api.Desired{Version: "v0.7.0", BundleURL: "u"})
	step(t, u)
	if h.dev.installs != 1 {
		t.Fatalf("the committed version was installed again: %d installs", h.dev.installs)
	}
}

// Another spelling of a failed version is the same release: it waits for
// its retry like the first, and its failures add up.
func TestFailedVersionUnderAnotherSpelling(t *testing.T) {
	h := newHarness(t)
	h.pol.Windows = []api.Window{{Start: "02:00", End: "05:00"}}
	h.now = time.Date(2026, 11, 23, 3, 0, 0, 0, time.UTC)
	u := h.failTrial(h.boot(), &api.Desired{Version: "v0.7.0", BundleURL: "u"})
	u.SetDesired(&api.Desired{Version: "0.7.0", BundleURL: "u", ActivatePolicy: api.ActivateNow})
	step(t, u)
	if h.dev.installs != 1 {
		t.Fatal("another spelling skipped the retry wait")
	}
	for i := 0; i < 2; i++ {
		h.now = h.now.Add(24 * time.Hour)
		u = h.failTrial(u, &api.Desired{Version: "0.7.0", BundleURL: "u"})
	}
	if st := state.LoadUpdate(u.StatePath); !slices.Contains(st.Rejected, "0.7.0") {
		t.Fatalf("three failed trials under two spellings didn't reject it: %+v", st)
	}
}

// Entries saved with a leading "v" are read under the canonical key.
func TestSavedSpellingsAreCanonical(t *testing.T) {
	h := newHarness(t)
	p := filepath.Join(h.dir, "update.json")
	state.SaveUpdate(p, state.Update{State: api.UpdateIdle, Rejected: []string{"v1.0.0"},
		Failures: map[string]int{"v2.0.0": 2}, Retry: map[string]time.Time{"v2.0.0": h.now}})
	st := state.LoadUpdate(p)
	if !slices.Contains(st.Rejected, "1.0.0") || st.Failures[state.VersionKey("2.0.0")] != 2 || st.Retry[state.VersionKey("2.0.0")].IsZero() {
		t.Fatalf("%+v", st)
	}
}

func TestBeforeInstallFailureKeepsTheTargetProtected(t *testing.T) {
	h := newHarness(t)
	u := h.boot()
	calls := 0
	u.BeforeInstall = func(context.Context) error {
		calls++
		if calls == 1 {
			return errors.New("RAUC is busy")
		}
		return nil
	}
	u.SetDesired(&api.Desired{Version: "v1", BundleURL: "u"})
	if err := u.Step(context.Background()); err == nil {
		t.Fatal("expected error")
	}
	// Failed keeps the target slot in the update's hands (health.updateTarget).
	if s := u.Status(); s.State != api.UpdateFailed || h.dev.installs != 0 {
		t.Fatalf("%+v, installs %d", s, h.dev.installs)
	}
	h.now = h.now.Add(2 * time.Minute)
	step(t, u)
	if h.dev.installs != 1 {
		t.Fatalf("not retried: installs %d", h.dev.installs)
	}
}

// An agent restart in the boot where the activation started (after RAUC
// switched slots, before "activating" was saved, or with the reboot not
// done): nothing was tried. The new slot is disarmed and the update
// activated again later; not a failed trial.
func TestActivationInterruptedInItsBoot(t *testing.T) {
	for _, saved := range []string{api.UpdateInstalled, api.UpdateActivating} {
		t.Run(saved, func(t *testing.T) {
			h := newHarness(t)
			h.pol.Windows = []api.Window{{Start: "00:00", End: "00:00"}}
			u := h.boot()
			u.SetDesired(&api.Desired{Version: "v1", BundleURL: "u"})
			step(t, u)
			step(t, u) // activated: RAUC switched slots, the reboot was asked
			if h.dev.primary != "B" {
				t.Fatalf("not activated: primary %s", h.dev.primary)
			}
			u.set(func(s *state.Update) { s.State = saved })
			u = h.restart() // the previous version still runs
			st := state.LoadUpdate(u.StatePath)
			if st.State != api.UpdateInstalled || st.Failures[state.VersionKey("v1")] != 0 || st.ActivationIntent != 0 {
				t.Fatalf("an interrupted activation counted as a trial: %+v", st)
			}
			if h.dev.primary != "A" {
				t.Fatal("the new slot is still armed")
			}
			step(t, u) // activated again
			if h.dev.primary != "B" || h.dev.reboots != 2 {
				t.Fatalf("not activated again: primary %s, reboots %d", h.dev.primary, h.dev.reboots)
			}
		})
	}
}

// When RAUC refuses to disarm the new slot, it stays armed as "installed":
// the next boot into it is a trial, never a version taken as committed, and
// a fallback from it still counts as a failed trial.
func TestInterruptedActivationThatCantBeDisarmed(t *testing.T) {
	h := newHarness(t)
	h.pol.Windows = []api.Window{{Start: "00:00", End: "00:00"}}
	u := h.boot()
	u.SetDesired(&api.Desired{Version: "v1", BundleURL: "u"})
	step(t, u)
	step(t, u)
	h.dev.markErr = errors.New("RAUC busy")
	u = h.restart()
	if st := state.LoadUpdate(u.StatePath); st.State != api.UpdateInstalled || st.ActivationIntent == 0 {
		t.Fatalf("%+v", st)
	}
	u = h.restart() // again in the same boot: still not a failed trial
	if st := state.LoadUpdate(u.StatePath); st.State != api.UpdateInstalled || st.Failures[state.VersionKey("v1")] != 0 {
		t.Fatalf("%+v", st)
	}
	h.dev.markErr = nil
	h.dev.versions["B"] = "v1"
	u = h.boot() // rebooted, and the trial fell back to A without a report
	if s := u.Status(); s.State != api.UpdateRolledBack {
		t.Fatalf("a fallback after the interruption didn't count: %+v", s)
	}
}

// A commit report saved after castmill-trial-guard began rejecting the slot
// (a health check that hung saving it) isn't taken as a commit: the trial
// fails, it doesn't become a committed version rejected later.
func TestLateCommitAfterTheGuardRejected(t *testing.T) {
	h := newHarness(t)
	h.pol.Windows = []api.Window{{Start: "00:00", End: "00:00"}}
	u := h.boot()
	u.SetDesired(&api.Desired{Version: "v1", BundleURL: "u"})
	step(t, u)
	step(t, u)
	h.dev.booted, h.dev.versions["B"] = "B", "v1"
	u = h.boot()
	os.WriteFile(filepath.Join(h.dir, "rejected"), nil, 0o644)
	h.health("B", true, "pass")
	u.RefreshCommit("B")
	if s := u.Status(); s.State != api.UpdateActivating {
		t.Fatalf("a commit after the guard's rejection counted: %+v", s)
	}
	u = h.restart()
	if s := u.Status(); s.State != api.UpdateActivating {
		t.Fatalf("a commit after the guard's rejection counted on restart: %+v", s)
	}
	os.Remove(filepath.Join(h.dir, "rejected")) // /run is gone after the reboot
	h.dev.booted = "A"                          // the guard's rollback
	u = h.boot()
	st := state.LoadUpdate(u.StatePath)
	if st.State != api.UpdateRolledBack || st.Failures[state.VersionKey("v1")] != 1 || slices.Contains(st.Rejected, "1") {
		t.Fatalf("expected a failed trial, not a ban: %+v", st)
	}
}

// A reboot request that fails after the activation is asked again; when it
// keeps failing the activation is undone (the slot disarmed), to be done
// again later, instead of staying "activating" for good.
func TestFailedRebootAfterActivation(t *testing.T) {
	h := newHarness(t)
	h.pol.Windows = []api.Window{{Start: "00:00", End: "00:00"}}
	u := h.boot()
	u.SetDesired(&api.Desired{Version: "v1", BundleURL: "u"})
	step(t, u)
	h.dev.rebootErr = errors.New("logind: timeout")
	if err := u.Step(context.Background()); err == nil || u.Status().State != api.UpdateActivating {
		t.Fatalf("%v %+v", err, u.Status())
	}
	_ = u.Step(context.Background())
	if h.dev.reboots != 2 {
		t.Fatalf("reboot not asked again: %d", h.dev.reboots)
	}
	h.now = h.now.Add(11 * time.Minute)
	step(t, u)
	if s := u.Status(); s.State != api.UpdateInstalled || h.dev.primary != "A" {
		t.Fatalf("activation not undone: %+v, primary %s", s, h.dev.primary)
	}
	h.dev.rebootErr = nil
	step(t, u)
	if u.Status().State != api.UpdateActivating || h.dev.primary != "B" {
		t.Fatalf("not activated again: %+v", u.Status())
	}
}

// Castmill clearing the target (version null, ADR-0010: no update) cancels
// an update that is installed and not activated yet.
func TestClearedTargetCancelsAnInstalledUpdate(t *testing.T) {
	h := newHarness(t)
	h.pol.Windows = []api.Window{{Start: "02:00", End: "05:00"}}
	u := h.boot()
	u.SetDesired(&api.Desired{Version: "v1", BundleURL: "u"})
	step(t, u) // installed, waiting for the window
	if u.Status().State != api.UpdateInstalled {
		t.Fatalf("%+v", u.Status())
	}
	u.SetDesired(&api.Desired{})
	step(t, u)
	h.now = time.Date(2026, 11, 24, 3, 0, 0, 0, time.UTC) // in the window
	step(t, u)
	if s := u.Status(); s.State != api.UpdateIdle || h.dev.reboots != 0 || h.dev.primary != "A" {
		t.Fatalf("a cleared target was still activated: %+v, reboots %d", s, h.dev.reboots)
	}
	if !h.dev.bad["B"] {
		t.Fatal("the cancelled image's slot isn't marked bad: a fallback would take it as good")
	}
}

// When its slot can't be marked bad, the cancelled update stays installed
// (protected: the next boot into it is a trial).
func TestCancelKeepsTheUpdateWhenItsSlotCantBeMarkedBad(t *testing.T) {
	h := newHarness(t)
	h.pol.Windows = []api.Window{{Start: "02:00", End: "05:00"}}
	u := h.boot()
	u.SetDesired(&api.Desired{Version: "v1", BundleURL: "u"})
	step(t, u)
	h.dev.badErr = errors.New("RAUC busy")
	u.SetDesired(&api.Desired{})
	step(t, u)
	if s := u.Status(); s.State != api.UpdateInstalled {
		t.Fatalf("cancelled without protecting the slot: %+v", s)
	}
	h.dev.badErr = nil
	step(t, u)
	if s := u.Status(); s.State != api.UpdateIdle || !h.dev.bad["B"] {
		t.Fatalf("not cancelled once RAUC answered: %+v", s)
	}
}

// RAUC refusing to switch slots isn't an activation: a later boot of the
// old slot isn't counted as a failed trial.
func TestMarkActiveErrorIsNotAFallback(t *testing.T) {
	h := newHarness(t)
	h.pol.Windows = []api.Window{{Start: "00:00", End: "00:00"}}
	u := h.boot()
	u.SetDesired(&api.Desired{Version: "v1", BundleURL: "u"})
	step(t, u)
	h.dev.otherErr = errors.New("autoboot.txt: read-only file system")
	if err := u.Step(context.Background()); err == nil {
		t.Fatal("expected the activation to fail")
	}
	h.dev.versions["B"] = "v1"
	u = h.boot() // rebooted for another reason
	st := state.LoadUpdate(u.StatePath)
	if st.State != api.UpdateInstalled || st.Failures[state.VersionKey("v1")] != 0 {
		t.Fatalf("a refused activation counted as a failed trial: %+v", st)
	}
}

// An installed attempt whose slot may still be armed (its disarm failed) is
// not installed over until the disarm works.
func TestNoInstallOverAnArmedSlot(t *testing.T) {
	h := newHarness(t)
	h.pol.Windows = []api.Window{{Start: "00:00", End: "00:00"}}
	u := h.boot()
	u.SetDesired(&api.Desired{Version: "v1", BundleURL: "u"})
	step(t, u)
	step(t, u) // activated, reboot asked
	h.dev.markErr = errors.New("RAUC busy")
	u = h.restart() // interrupted in its boot; the disarm fails
	u.SetDesired(&api.Desired{Version: "v2", BundleURL: "u2"})
	step(t, u)
	if h.dev.installs != 1 {
		t.Fatalf("installed over a slot that may be armed: %d installs", h.dev.installs)
	}
	h.dev.markErr = nil
	step(t, u)
	if h.dev.installs != 2 || h.dev.primary != "A" {
		t.Fatalf("not installed once disarmed: installs %d, primary %s", h.dev.installs, h.dev.primary)
	}
}

// RAUC switched slots but its reply was lost: the slot is disarmed before
// the intent is cleared; if the disarm fails too, the intent stays (a
// later boot of the old slot is a fallback, and nothing is installed over
// the armed slot).
func TestLostActivationReply(t *testing.T) {
	h := newHarness(t)
	h.pol.Windows = []api.Window{{Start: "00:00", End: "00:00"}}
	u := h.boot()
	u.SetDesired(&api.Desired{Version: "v1", BundleURL: "u"})
	step(t, u)
	h.dev.otherLost = true
	if err := u.Step(context.Background()); err == nil {
		t.Fatal("expected the activation to fail")
	}
	if st := state.LoadUpdate(u.StatePath); h.dev.primary != "A" || st.ActivationIntent != 0 {
		t.Fatalf("not disarmed: primary %s, %+v", h.dev.primary, st)
	}
	h.dev.markErr = errors.New("RAUC busy") // the disarm fails as well
	if err := u.Step(context.Background()); err == nil {
		t.Fatal("expected the activation to fail")
	}
	if st := state.LoadUpdate(u.StatePath); h.dev.primary != "B" || st.ActivationIntent == 0 {
		t.Fatalf("intent cleared with the slot still armed: primary %s, %+v", h.dev.primary, st)
	}
	u.SetDesired(&api.Desired{Version: "v2", BundleURL: "u2"})
	step(t, u)
	if h.dev.installs != 1 {
		t.Fatal("installed over a slot that may be armed")
	}
}

// While updates are held (the health check is deciding whether to reject
// the booted slot) a cancel waits: it would mark the other slot bad and
// change the state the check reads.
func TestCancelWaitsWhileHeld(t *testing.T) {
	h := newHarness(t)
	h.pol.Windows = []api.Window{{Start: "02:00", End: "05:00"}}
	u := h.boot()
	u.SetDesired(&api.Desired{Version: "v1", BundleURL: "u"})
	step(t, u)
	held := true
	u.Hold = func() (bool, func()) { return held, func() {} }
	u.SetDesired(&api.Desired{})
	step(t, u)
	if s := u.Status(); s.State != api.UpdateInstalled || h.dev.bad["B"] {
		t.Fatalf("cancelled while held: %+v", s)
	}
	held = false
	step(t, u)
	if s := u.Status(); s.State != api.UpdateIdle || !h.dev.bad["B"] {
		t.Fatalf("not cancelled once released: %+v", s)
	}
}

// commitB installs desired into slot B, activates it and commits its trial.
func (h *harness) commitB(desired *api.Desired) *Updater {
	h.t.Helper()
	h.pol.Windows = []api.Window{{Start: "00:00", End: "00:00"}} // always
	u := h.boot()
	u.SetDesired(desired)
	step(h.t, u)
	step(h.t, u)
	h.dev.booted = "B"
	h.health("B", true, "pass")
	u = h.boot()
	if s := u.Status().State; s != api.UpdateRunning {
		h.t.Fatalf("after commit: %s", s)
	}
	return u
}

// GRUB skipped the committed slot B (its 3 attempts used up by power cuts,
// or its kernel not loaded) and booted A: RAUC calls B bad, but nothing
// rejected it. The version isn't rejected; the device says what runs, and
// installs the version again while Castmill targets it (ADR-0015).
func TestSkippedCommittedSlotNotRejected(t *testing.T) {
	h := newHarness(t)
	desired := &api.Desired{Version: "v-from-b", BundleURL: "b"}
	h.commitB(desired)
	h.dev.bad = map[string]bool{"B": true} // B_TRY=3: "bad" to RAUC
	h.dev.booted = "A"
	u := h.boot()
	s := u.Status()
	if s.State != api.UpdateRunning || s.LastError != "v-from-b (slot B) didn't start; running v-old (slot A)" {
		t.Fatalf("%+v", s)
	}
	if cur := state.LoadUpdate(u.StatePath); slices.Contains(cur.Rejected, "v-from-b") || cur.LastError != s.LastError {
		t.Fatalf("saved %+v", cur)
	}
	// After the health check marked A good, the version goes into B again.
	_ = h.dev.Mark(context.Background(), "good", "booted")
	u.SetDesired(desired)
	step(t, u)
	if h.dev.installs != 2 || u.Status().State != api.UpdateInstalled || h.dev.versions["B"] != "v-from-b" {
		t.Fatalf("installs %d, %+v", h.dev.installs, u.Status())
	}
}

// The skipped slot boots again (the next reboot after a damaged grubenv was
// rewritten, or a kernel that failed to load once): the notice goes.
func TestSkipNoticeClearedWhenSlotBootsAgain(t *testing.T) {
	h := newHarness(t)
	h.commitB(&api.Desired{Version: "v-from-b", BundleURL: "b"})
	h.dev.booted = "A"
	if u := h.boot(); u.Status().LastError == "" {
		t.Fatal("no notice")
	}
	h.dev.booted = "B"
	u := h.boot()
	if s := u.Status(); s.State != api.UpdateRunning || s.LastError != "" {
		t.Fatalf("%+v", s)
	}
	if cur := state.LoadUpdate(u.StatePath); cur.LastError != "" {
		t.Fatalf("saved %+v", cur)
	}
}

// A release without the record rejected the slot (a downgrade to it, or the
// device ran it when the guard fired): its boot count is the evidence.
func TestLoopRejectionOfAnOlderRelease(t *testing.T) {
	h := newHarness(t)
	desired := &api.Desired{Version: "v-from-b", BundleURL: "b"}
	h.commitB(desired)
	if err := config.WriteJSONAtomic(filepath.Join(h.dir, "boot-loop.json"),
		map[string]any{"slot": "B", "version": "v-from-b", "boot_id": "x", "boots": 5}, 0o644); err != nil {
		t.Fatal(err)
	}
	_ = h.dev.Mark(context.Background(), "bad", "booted")
	h.dev.booted = "A"
	u := h.boot()
	if s := u.Status(); s.State != api.UpdateRolledBack || s.LastError != "rejected after it was committed (boot loop)" {
		t.Fatalf("%+v", s)
	}
	u.SetDesired(desired)
	step(t, u)
	if h.dev.installs != 1 {
		t.Fatal("a rejected version was installed again")
	}
}

// The count of another slot, or of fewer boots, rejects nothing.
func TestLoopCountOfAnotherSlotIsNoRejection(t *testing.T) {
	for name, b := range map[string]map[string]any{
		"other slot":  {"slot": "A", "version": "v-from-b", "boots": 5},
		"short count": {"slot": "B", "version": "v-from-b", "boots": 4},
		"other image": {"slot": "B", "version": "v-older", "boots": 5},
		// This release's count: its guard may have kept the slot.
		"count with records": {"slot": "B", "version": "v-from-b", "boots": 5, "records_rejections": true},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.commitB(&api.Desired{Version: "v-from-b", BundleURL: "b"})
			if err := config.WriteJSONAtomic(filepath.Join(h.dir, "boot-loop.json"), b, 0o644); err != nil {
				t.Fatal(err)
			}
			h.loopRejection("A", "v-from-b")
			h.dev.bad = map[string]bool{"B": true}
			h.dev.booted = "A"
			if s := h.boot().Status(); s.State != api.UpdateRunning {
				t.Fatalf("%+v", s)
			}
		})
	}
}

// The health check holds updates while it rejects the booted slot or
// rewrites grubenv: an activation waits, and doesn't change the boot order.
func TestActivationWaitsForHold(t *testing.T) {
	h := newHarness(t)
	h.pol.Windows = []api.Window{{Start: "00:00", End: "00:00"}} // always
	u := h.boot()
	u.SetDesired(&api.Desired{Version: "v1", BundleURL: "u"})
	step(t, u)
	held, released := true, 0
	u.Hold = func() (bool, func()) { return held, func() { released++ } }
	step(t, u)
	if s := u.Status(); s.State != api.UpdateInstalled || h.dev.primary != "A" || h.dev.reboots != 0 || released != 1 {
		t.Fatalf("activated while held: %+v, primary %s, reboots %d, released %d", s, h.dev.primary, h.dev.reboots, released)
	}
	if cur := state.LoadUpdate(u.StatePath); cur.ActivationIntent != 0 {
		t.Fatalf("intent saved while held: %+v", cur)
	}
	held = false
	u.Rebooter = rebootCheck{func() {
		if released != 2 {
			t.Errorf("rebooted with updates held (released %d)", released)
		}
	}}
	step(t, u)
	if s := u.Status(); s.State != api.UpdateActivating || h.dev.primary != "B" {
		t.Fatalf("not activated once released: %+v", s)
	}
}

type rebootCheck struct{ f func() }

func (r rebootCheck) Reboot(context.Context) error { r.f(); return nil }

// The report of a normal boot of committed B is left over (A's check after
// GRUB skipped B didn't save one). The version is installed into B again
// and activated: that installation is on trial, not committed by the
// leftover report.
func TestLeftoverReportDoesntCommitAReinstall(t *testing.T) {
	h := newHarness(t)
	desired := &api.Desired{Version: "v-from-b", BundleURL: "b", ActivatePolicy: api.ActivateNow}
	h.commitB(desired)
	// As the health check saves a normal boot of B (attempt of its install).
	if err := config.WriteJSONAtomic(filepath.Join(h.dir, "health.json"), api.HealthReport{Slot: "B",
		Version: "v-from-b", Committed: true, Result: "pass", Attempt: state.LoadUpdate(filepath.Join(h.dir, "update.json")).Attempt}, 0o644); err != nil {
		t.Fatal(err)
	}
	h.dev.bad = map[string]bool{"B": true}
	h.dev.booted = "A"
	u := h.boot()
	_ = h.dev.Mark(context.Background(), "good", "booted")
	u.SetDesired(desired)
	step(t, u) // installs again
	step(t, u) // activates
	if h.dev.reboots == 0 {
		t.Fatalf("not activated: %+v", u.Status())
	}
	h.dev.booted = "B"
	if s := h.boot().Status(); s.State != api.UpdateActivating {
		t.Fatalf("committed without a trial: %+v", s)
	}
}
