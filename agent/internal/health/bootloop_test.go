package health

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/castmill/castmill-os/agent/internal/api"
	"github.com/castmill/castmill-os/agent/internal/rauc"
	"github.com/castmill/castmill-os/agent/internal/state"
)

// boot simulates a new boot: a new boot ID and the given uptime.
func (e *env) boot(n int, uptime string) {
	write(e.t, filepath.Join(e.root, "proc/sys/kernel/random/boot_id"), fmt.Sprintf("boot-%d\n", n))
	write(e.t, filepath.Join(e.root, "proc/uptime"), uptime+" 10.0\n")
}

func TestBootLoopFallsBack(t *testing.T) {
	e := newEnv(t)
	for i := 1; i <= loopBoots; i++ {
		e.boot(i, "40.0")
		e.rauc.marks = nil
		out, err := e.check.Run(context.Background(), false)
		if err != nil {
			t.Fatal(err)
		}
		if i < loopBoots {
			if out.NeedReboot || len(e.rauc.marks) != 1 || e.rauc.marks[0] != "good:booted" {
				t.Fatalf("boot %d: %+v, marks %v", i, out, e.rauc.marks)
			}
			continue
		}
		if !out.NeedReboot || out.Report.Result != "fail" || len(e.rauc.marks) != 1 || e.rauc.marks[0] != "bad:booted" {
			t.Fatalf("last boot: %+v, marks %v", out, e.rauc.marks)
		}
	}
}

func TestBootLoopSameBootCountsOnce(t *testing.T) {
	e := newEnv(t)
	e.boot(1, "40.0")
	for i := 0; i < 5; i++ { // health restarted by systemd
		if out, err := e.check.Run(context.Background(), false); err != nil || out.NeedReboot {
			t.Fatalf("run %d: %+v %v", i, out, err)
		}
	}
}

func TestBootLoopSettledBootsDontCount(t *testing.T) {
	e := newEnv(t)
	for i := 1; i <= 2*loopBoots; i++ {
		e.boot(i, "40.0")
		if out, err := e.check.Run(context.Background(), false); err != nil || out.NeedReboot {
			t.Fatalf("boot %d: %+v %v", i, out, err)
		}
		// The periodic report, once the system has settled.
		e.boot(i, "1000.0")
		if _, err := e.check.Run(context.Background(), true); err != nil {
			t.Fatal(err)
		}
	}
}

func TestBootLoopNeedsAUsableOtherSlot(t *testing.T) {
	for name, mod := range map[string]func(e *env){
		"other bad": func(e *env) { e.rauc.status.Slots[0].BootStatus = "bad" },
		// Factory state: slot A booted, slot B never installed.
		"other empty": func(e *env) {
			e.rauc.status.BootSlot = "A"
			e.rauc.status.Slots[0].State, e.rauc.status.Slots[1].State = "booted", "inactive"
			e.rauc.status.Slots[1].BundleVersion = ""
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			mod(e)
			for i := 1; i <= loopBoots+1; i++ {
				e.boot(i, "40.0")
				if out, err := e.check.Run(context.Background(), false); err != nil || out.NeedReboot {
					t.Fatalf("boot %d: %+v %v", i, out, err)
				}
			}
		})
	}
}

func TestBootLoopFactorySlotAIsUsable(t *testing.T) {
	e := newEnv(t)
	e.rauc.status.Slots[0].BundleVersion = "" // written by the disk image, not RAUC
	for i := 1; i <= loopBoots; i++ {
		e.boot(i, "40.0")
		out, err := e.check.Run(context.Background(), false)
		if err != nil {
			t.Fatal(err)
		}
		if i == loopBoots && !out.NeedReboot {
			t.Fatal("didn't fall back to slot A")
		}
	}
}

// Short boots of B, then an update to A that fails before the health
// check and GRUB falls back: B is the working slot, A (still "good" until the
// cleanup marks it bad) isn't a fallback. The agent starts before the health
// check and usually records the rollback first.
func TestBootLoopIgnoresAFailedUpdateTarget(t *testing.T) {
	for _, st := range []string{api.UpdateActivating, api.UpdateRolledBack} {
		t.Run(st, func(t *testing.T) {
			e := newEnv(t)
			for i := 1; i < loopBoots; i++ {
				e.boot(i, "40.0")
				if _, err := e.check.Run(context.Background(), false); err != nil {
					t.Fatal(err)
				}
			}
			if err := state.SaveUpdate(filepath.Join(e.cfg.StateDir(), "update.json"),
				state.Update{State: st, Version: "0.3.0", TargetSlot: "A"}); err != nil {
				t.Fatal(err)
			}
			e.rauc.status.Slots[0].BundleVersion = "0.3.0" // installed into A
			e.boot(loopBoots, "40.0")
			e.rauc.marks = nil
			out, err := e.check.Run(context.Background(), false)
			if err != nil {
				t.Fatal(err)
			}
			if out.NeedReboot || len(e.rauc.marks) != 2 || e.rauc.marks[0] != "good:booted" || e.rauc.marks[1] != "bad:other" {
				t.Fatalf("%+v, marks %v", out, e.rauc.marks)
			}
		})
	}
}

// loop runs loopBoots short boots of slot B; before runs before the last one.
func loop(t *testing.T, e *env, before func()) (*Outcome, error) {
	t.Helper()
	for i := 1; i < loopBoots; i++ {
		e.boot(i, "40.0")
		if _, err := e.check.Run(context.Background(), false); err != nil {
			t.Fatal(err)
		}
	}
	e.boot(loopBoots, "40.0")
	before()
	e.rauc.marks = nil
	return e.check.Run(context.Background(), false)
}

func held(e *env) bool {
	_, err := os.Stat(e.cfg.UpdateHoldPath())
	return err == nil
}

// The updater is held from before the slots are read until the reboot.
func TestBootLoopHoldsUpdates(t *testing.T) {
	e := newEnv(t)
	if out, err := loop(t, e, func() {}); err != nil || !out.NeedReboot || !held(e) {
		t.Fatalf("%+v, %v, held %v", out, err, held(e))
	}
}

// An installation into the other slot is in flight: rejecting the booted one
// would leave no bootable slot.
func TestBootLoopKeepsTheSlotDuringAnInstall(t *testing.T) {
	e := newEnv(t)
	out, err := loop(t, e, func() { e.rauc.status.Operation = "installing" })
	if err != nil || out.NeedReboot || len(e.rauc.marks) != 1 || e.rauc.marks[0] != "good:booted" || held(e) {
		t.Fatalf("%+v, %v, marks %v, held %v", out, err, e.rauc.marks, held(e))
	}
}

// Marking the slot bad fails: systemd runs the health check again, which
// completes the rejection.
func TestBootLoopRejectionIsRetried(t *testing.T) {
	e := newEnv(t)
	out, err := loop(t, e, func() { e.rauc.markErr = errors.New("boot partition is read-only") })
	if err == nil || out.NeedReboot || !held(e) {
		t.Fatalf("%+v, %v, held %v", out, err, held(e))
	}
	e.rauc.markErr = nil
	if out, err = e.check.Run(context.Background(), false); err != nil || !out.NeedReboot ||
		!slices.Equal(e.rauc.marks, []string{"bad:booted"}) {
		t.Fatalf("retry: %+v, %v, marks %v", out, err, e.rauc.marks)
	}
}

// The rejection (or the reboot) keeps failing until the boot has settled:
// the slot is kept, marked good again, and updates are released.
func TestBootLoopRejectionGivenUp(t *testing.T) {
	e := newEnv(t)
	if out, err := loop(t, e, func() {}); err != nil || !out.NeedReboot {
		t.Fatalf("%+v, %v", out, err)
	}
	e.boot(loopBoots, "400.0") // the reboot never happened
	e.rauc.marks = nil
	out, err := e.check.Run(context.Background(), false)
	if err != nil || out.NeedReboot || !slices.Equal(e.rauc.marks, []string{"good:booted"}) || held(e) {
		t.Fatalf("%+v, %v, marks %v, held %v", out, err, e.rauc.marks, held(e))
	}
	if b := e.check.loadBootLoop(); b.Boots != 0 {
		t.Fatalf("count %+v", b)
	}
}

// RAUC stops answering: an error at the deadline, not a health check that
// waits for ever.
func TestBootLoopRAUCDoesNotAnswer(t *testing.T) {
	old := raucTimeout
	raucTimeout = 50 * time.Millisecond
	defer func() { raucTimeout = old }()
	e := newEnv(t)
	done := make(chan error, 1)
	go func() {
		_, err := loop(t, e, func() { e.rauc.hang = true })
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("no error")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the health check waits for RAUC forever")
	}
}

// RAUC is down when the periodic report runs: the boot has settled anyway,
// so the count is reset.
func TestBootLoopSettlesWithoutRAUC(t *testing.T) {
	e := newEnv(t)
	for i := 1; i < loopBoots; i++ {
		e.boot(i, "40.0")
		if _, err := e.check.Run(context.Background(), false); err != nil {
			t.Fatal(err)
		}
	}
	e.boot(loopBoots-1, "1000.0")
	e.rauc.statusErr = errors.New("rauc is down")
	if _, err := e.check.Run(context.Background(), true); err == nil {
		t.Fatal("no error from the report")
	}
	e.rauc.statusErr = nil
	if b := e.check.loadBootLoop(); b.Boots != 0 {
		t.Fatalf("count not reset: %+v", b)
	}
	// Likewise when RAUC can't even be reached (the health command then
	// runs without it).
	e.boot(100, "40.0")
	if n := e.check.countBoot("B", "0.2.0"); n != 1 {
		t.Fatalf("count %d", n)
	}
	e.boot(100, "1000.0")
	e.check.RAUC = nil
	if _, err := e.check.Run(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	e.check.RAUC = e.rauc
	if b := e.check.loadBootLoop(); b.Boots != 0 {
		t.Fatalf("count not reset without RAUC: %+v", b)
	}
	e.boot(loopBoots, "40.0")
	if out, err := e.check.Run(context.Background(), false); err != nil || out.NeedReboot {
		t.Fatalf("a settled slot was rejected: %+v, %v", out, err)
	}
}

// The count is about one image: another version in the slot, or a trial
// boot that commits a new image, starts it again.
func TestBootLoopCountIsPerImage(t *testing.T) {
	e := newEnv(t)
	short := func(i int) *Outcome {
		t.Helper()
		e.boot(i, "40.0")
		out, err := e.check.Run(context.Background(), false)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	for i := 1; i < loopBoots; i++ {
		short(i)
	}
	// An update replaced B's image (seen as another version).
	e.rauc.status.Slots[1].BundleVersion = "0.3.0"
	if out := short(10); out.NeedReboot {
		t.Fatal("the new image inherited the old one's count")
	}
	if b := e.check.loadBootLoop(); b.Boots != 1 || b.Version != "0.3.0" {
		t.Fatalf("count %+v", b)
	}
	// The same version installed again: its trial boot commits and resets.
	for i := 11; i < 10+loopBoots-1; i++ {
		short(i)
	}
	e.trial("B")
	e.rauc.status.Slots[1].BundleVersion = "0.2.0" // what trial() activates
	e.boot(20, "40.0")
	if out, err := e.check.Run(context.Background(), false); err != nil || !out.Report.Committed {
		t.Fatalf("trial: %+v, %v", out, err)
	}
	if b := e.check.loadBootLoop(); b.Boots != 0 {
		t.Fatalf("count after the trial %+v", b)
	}
}

// A saved rejection and RAUC can't be reached (the health command then runs
// without it): an error, so systemd runs the check again, until RAUC is back.
// The flag was saved but not the update state (the second write failed):
// keeping the slot clears it and leaves the update state alone.
// The periodic report (another service) resets the count while a rejection
// is pending: the rejection isn't lost. Once the device has left the slot,
// it's cleared.
// The agent can't be started again after a rejection was given up: an
// error, and later runs (also in a settled boot) keep trying.
func TestUpdateTarget(t *testing.T) {
	a := &rauc.Slot{Bootname: "A"}
	for st, want := range map[string]bool{
		api.UpdateInstalling: true, api.UpdateFailed: true, api.UpdateInstalled: true,
		api.UpdateActivating: true, api.UpdateRolledBack: true,
		api.UpdateRunning: false, api.UpdateIdle: false,
	} {
		if got := updateTarget(state.Update{State: st, TargetSlot: "A"}, a); got != want {
			t.Errorf("%s: %v", st, got)
		}
	}
	if updateTarget(state.Update{State: api.UpdateFailed, TargetSlot: "B"}, a) {
		t.Error("another slot's update")
	}
}

// Restarting the agent only queues a job: the mark stays until it runs.
// The cleanup after a failed update marks its slot bad once, and not when
// another version was installed there since.
func TestFailedUpdateCleanupChecksTheSlot(t *testing.T) {
	e := newEnv(t)
	e.trial("A") // version 0.2.0 was activated into A, B is booted
	e.rauc.status.Slots[0].BundleVersion = "0.2.0"
	e.boot(1, "40.0")
	if _, err := e.check.Run(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if len(e.rauc.marks) != 2 || e.rauc.marks[1] != "bad:other" {
		t.Fatalf("marks %v", e.rauc.marks)
	}
	// Already bad: not marked again.
	e.rauc.marks, e.rauc.status.Slots[0].BootStatus = nil, "bad"
	if _, err := e.check.Run(context.Background(), false); err != nil || len(e.rauc.marks) != 1 {
		t.Fatalf("marks %v, %v", e.rauc.marks, err)
	}
	// The slot holds another version by now.
	e.rauc.marks, e.rauc.status.Slots[0].BootStatus = nil, "good"
	e.rauc.status.Slots[0].BundleVersion = "0.4.0"
	if _, err := e.check.Run(context.Background(), false); err != nil || len(e.rauc.marks) != 1 {
		t.Fatalf("marks %v, %v", e.rauc.marks, err)
	}
}

// A normal boot whose slot can't be marked good isn't reported as committed,
// and the error makes systemd run the check again.
func TestNormalBootNotCommittedIsAnError(t *testing.T) {
	e := newEnv(t)
	e.boot(1, "40.0")
	e.rauc.markGoodErr = errors.New("rauc is busy")
	out, err := e.check.Run(context.Background(), false)
	if err == nil || out == nil || out.Report.Committed || out.NeedReboot {
		t.Fatalf("%+v, %v", out, err)
	}
	e.rauc.markGoodErr = nil
	if out, err := e.check.Run(context.Background(), false); err != nil || !out.Report.Committed {
		t.Fatalf("%+v, %v", out, err)
	}
}

// Updates can't be held: the updater could write the other slot, so the
// booted one is kept.
func TestBootLoopKeepsTheSlotWithoutTheHold(t *testing.T) {
	e := newEnv(t)
	out, err := loop(t, e, func() {
		write(t, filepath.Join(e.root, "norun"), "")
		e.cfg.Paths.RunDir = filepath.Join(e.root, "norun", "x")
	})
	if err != nil || out.NeedReboot || !slices.Equal(e.rauc.marks, []string{"good:booted"}) {
		t.Fatalf("%+v, %v, marks %v", out, err, e.rauc.marks)
	}
}

// A rejection failed and RAUC can't be reached since: the health check keeps
// failing (systemd runs it again), it doesn't end with the updates held.
func TestBootLoopPendingRejectionWithoutRAUC(t *testing.T) {
	e := newEnv(t)
	if _, err := loop(t, e, func() { e.rauc.markErr = errors.New("no answer") }); err == nil {
		t.Fatal("no error")
	}
	e.check.RAUC = nil
	if _, err := e.check.Run(context.Background(), false); err == nil {
		t.Fatal("the retries would end with the updates held")
	}
	if _, err := e.check.Run(context.Background(), true); err != nil {
		t.Fatal(err) // never an error for the periodic report
	}
	// RAUC is back after the boot has settled: the slot is kept.
	e.check.RAUC, e.rauc.markErr = e.rauc, nil
	e.boot(loopBoots, "400.0")
	if out, err := e.check.Run(context.Background(), false); err != nil || out.NeedReboot || held(e) {
		t.Fatalf("%+v, %v, held %v", out, err, held(e))
	}
}

// The update state can't be read: the other slot may hold a failed update,
// so the booted one is kept.
func TestBootLoopKeepsTheSlotWithoutTheUpdateState(t *testing.T) {
	e := newEnv(t)
	out, err := loop(t, e, func() { write(t, filepath.Join(e.cfg.StateDir(), "update.json"), "{") })
	if err != nil || out.NeedReboot || !slices.Equal(e.rauc.marks, []string{"good:booted"}) {
		t.Fatalf("%+v, %v, marks %v", out, err, e.rauc.marks)
	}
}

// The hold replaces whatever is at its path: the directory belongs to the
// agent's user, and a symbolic link there mustn't be written through.
func TestBootLoopHoldDoesNotFollowLinks(t *testing.T) {
	e := newEnv(t)
	target := filepath.Join(e.root, "target")
	write(t, target, "keep")
	out, err := loop(t, e, func() {
		if err := os.Symlink(target, e.cfg.UpdateHoldPath()); err != nil {
			t.Fatal(err)
		}
	})
	if b, _ := os.ReadFile(target); err != nil || !out.NeedReboot || string(b) != "keep" {
		t.Fatalf("%+v, %v, target %q", out, err, b)
	}
}

// RAUC took so long to answer the rejection that the boot settled meanwhile:
// the slot is kept.
func TestBootLoopSettledWhileRejecting(t *testing.T) {
	e := newEnv(t)
	calls := 0
	out, err := loop(t, e, func() {
		e.rauc.onStatus = func() {
			if calls++; calls == 2 { // the rejection's
				e.boot(loopBoots, "301.0")
			}
		}
	})
	if err != nil || out.NeedReboot || !slices.Equal(e.rauc.marks, []string{"good:booted"}) || held(e) {
		t.Fatalf("%+v, %v, marks %v, held %v", out, err, e.rauc.marks, held(e))
	}
	if b := e.check.loadBootLoop(); b.Boots != 0 {
		t.Fatalf("count %+v", b)
	}
}
