package updater

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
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
	lateMark   bool            // mark-active is applied but not answered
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

func (f *fakeDevice) Mark(ctx context.Context, st, slot string) error {
	f.marks = append(f.marks, st+":"+slot)
	if f.lateMark && st == "active" {
		// Applied, but the answer never arrives.
		f.primary = f.other()
		<-ctx.Done()
		return ctx.Err()
	}
	if st == "active" && slot == "other" {
		f.primary = f.other()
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

func (f *fakeDevice) Reboot(context.Context) error { f.reboots++; return nil }

type harness struct {
	t   *testing.T
	dir string
	dev *fakeDevice
	now time.Time
	pol maintenance.Policy
}

func newHarness(t *testing.T) *harness {
	return &harness{t: t, dir: t.TempDir(),
		dev: &fakeDevice{booted: "A", primary: "A", versions: map[string]string{"A": "v-old"}},
		now: time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC), // noon: outside the default window
		pol: maintenance.Policy{Location: time.UTC, TimeTrusted: true}}
}

// boot creates a fresh Updater, as after a (re)boot of the agent.
func (h *harness) boot() *Updater {
	u := &Updater{RAUC: h.dev, Rebooter: h.dev, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		StatePath: filepath.Join(h.dir, "update.json"), HealthPath: filepath.Join(h.dir, "health.json"),
		Policy: func() maintenance.Policy { return h.pol }, Now: func() time.Time { return h.now }}
	if err := u.Resume(context.Background()); err != nil {
		h.t.Fatal(err)
	}
	return u
}

func (h *harness) health(slot string, committed bool, result string) {
	if err := config.WriteJSONAtomic(filepath.Join(h.dir, "health.json"), api.HealthReport{Slot: slot,
		Committed: committed, Result: result, Checks: []api.HealthCheck{{Name: "frames", OK: result == "pass", Detail: "x"}}}, 0o644); err != nil {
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

// A rolled-back version stays rejected after other versions were installed
// and the agent restarted.
func TestRejectedVersionRemembered(t *testing.T) {
	h := newHarness(t)
	h.pol.Windows = []api.Window{{Start: "00:00", End: "00:00"}} // always
	u := h.boot()
	bad := &api.Desired{Version: "v-from-bad", BundleURL: "bad"}
	u.SetDesired(bad)
	step(t, u)
	step(t, u)
	h.health("B", false, "fail")
	h.dev.booted = "A"
	u = h.boot()
	// Another version installs (and waits for activation), then the backend
	// offers the bad one again.
	u.SetDesired(&api.Desired{Version: "v-from-other", BundleURL: "other"})
	h.pol.Windows = nil
	step(t, u)
	if u.Status().State != api.UpdateInstalled {
		t.Fatalf("other version: %+v", u.Status())
	}
	u = h.boot()
	u.SetDesired(bad)
	step(t, u)
	if h.dev.installs != 2 {
		t.Fatalf("a rejected version was installed again (%d installs)", h.dev.installs)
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
	u.set(func(s *state.Update) { s.Rejected = []string{"v-bad"} })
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

// RAUC switched slots but the agent never recorded the activation (its
// answer came late, then a power cut): the update is still on trial.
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

// lateActivation activates the installed update without RAUC answering.
func lateActivation(t *testing.T, h *harness, u *Updater) {
	t.Helper()
	h.now = time.Date(2026, 11, 24, 3, 15, 0, 0, time.UTC)
	h.dev.lateMark = true
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := u.Step(ctx); err == nil || u.Status().State != api.UpdateInstalled || h.dev.primary != "B" {
		t.Fatalf("unanswered activation: err=%v state=%s primary=%s", err, u.Status().State, h.dev.primary)
	}
	h.dev.lateMark = false
}

func installed(t *testing.T, h *harness) *Updater {
	t.Helper()
	u := h.boot()
	u.SetDesired(&api.Desired{Version: "v-from-url1", BundleURL: "url1"})
	step(t, u)
	return u
}

// The trial of an unrecorded activation failed while the agent wasn't
// running: the old slot boots, the health report tells.
func TestUnrecordedActivationFailedItsTrial(t *testing.T) {
	h := newHarness(t)
	lateActivation(t, h, installed(t, h))
	h.health("B", false, "fail")
	h.dev.primary = "A"
	u := h.boot()
	if s := u.Status(); s.State != api.UpdateRolledBack {
		t.Fatalf("state = %s", s.State)
	}
	step(t, u)
	if h.dev.installs != 1 || h.dev.reboots != 0 {
		t.Fatalf("tried again: installs=%d reboots=%d", h.dev.installs, h.dev.reboots)
	}
}

// It never got as far as the health check: activated again, but not forever.
func TestUnrecordedActivationThatNeverBoots(t *testing.T) {
	h := newHarness(t)
	u := installed(t, h)
	for i := 1; i <= maxFailedBoots; i++ {
		lateActivation(t, h, u)
		h.dev.primary = "A" // bootloader fallback
		u = h.boot()
		want := api.UpdateInstalled
		if i == maxFailedBoots {
			want = api.UpdateRolledBack
		}
		if s := u.Status().State; s != want {
			t.Fatalf("boot %d: %s", i, s)
		}
	}
}
