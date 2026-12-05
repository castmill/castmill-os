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
	"github.com/castmill/castmill-os/agent/internal/config"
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

// A committed update loops: the rejection is saved as rolled_back (which
// older agents on the other slot already skip) after stopping the agent.
func TestBootLoopRecordsTheRejectedUpdate(t *testing.T) {
	e := newEnv(t)
	path := filepath.Join(e.cfg.StateDir(), "update.json")
	committed := state.Update{State: api.UpdateIdle, Version: "0.2.0", TargetSlot: "B",
		ActivatedAt: e.now.Add(-time.Hour), Reported: true, Rejected: []string{"0.1.5"}}
	if err := state.SaveUpdate(path, committed); err != nil {
		t.Fatal(err)
	}
	var out *Outcome
	for i := 1; i <= loopBoots; i++ {
		e.boot(i, "40.0")
		var err error
		if out, err = e.check.Run(context.Background(), false); err != nil {
			t.Fatal(err)
		}
	}
	if !out.NeedReboot || len(e.sd.stopped) != 1 || e.sd.stopped[0] != "castmill-agent.service" {
		t.Fatalf("%+v, stopped %v", out, e.sd.stopped)
	}
	u := state.LoadUpdate(path)
	if u.State != api.UpdateRolledBack || u.Version != "0.2.0" || u.Reported || u.LastError == "" ||
		len(u.Rejected) != 2 || u.Rejected[1] != "0.2.0" {
		t.Fatalf("update state %+v", u)
	}
}

// The update state refers to another slot (the booted one runs what it ran
// before): nothing to record.
func TestBootLoopLeavesOtherUpdateStateAlone(t *testing.T) {
	e := newEnv(t)
	path := filepath.Join(e.cfg.StateDir(), "update.json")
	prev := state.Update{State: api.UpdateIdle, Version: "0.1.0", TargetSlot: "A",
		ActivatedAt: e.now.Add(-time.Hour), Reported: true}
	if err := state.SaveUpdate(path, prev); err != nil {
		t.Fatal(err)
	}
	var out *Outcome
	for i := 1; i <= loopBoots; i++ {
		e.boot(i, "40.0")
		var err error
		if out, err = e.check.Run(context.Background(), false); err != nil {
			t.Fatal(err)
		}
	}
	if !out.NeedReboot {
		t.Fatal("didn't fall back")
	}
	if u := state.LoadUpdate(path); u.State != prev.State || u.Version != prev.Version || len(u.Rejected) != 0 {
		t.Fatalf("update state changed: %+v", u)
	}
}

// loopCommitted runs loopBoots short boots of slot B holding a committed
// update; before runs before the last one.
func loopCommitted(t *testing.T, e *env, before func()) (*Outcome, string) {
	t.Helper()
	path := filepath.Join(e.cfg.StateDir(), "update.json")
	if err := state.SaveUpdate(path, state.Update{State: api.UpdateIdle, Version: "0.2.0", TargetSlot: "B",
		ActivatedAt: e.now.Add(-time.Hour), Reported: true}); err != nil {
		t.Fatal(err)
	}
	var out *Outcome
	for i := 1; i <= loopBoots; i++ {
		e.boot(i, "40.0")
		if i == loopBoots {
			before()
			e.rauc.marks = nil
		}
		var err error
		if out, err = e.check.Run(context.Background(), false); err != nil {
			t.Fatal(err)
		}
	}
	return out, path
}

// The rejection can't be saved: the slot is kept (an older agent on the
// other slot would install the version again) and the agent runs again.
func TestBootLoopKeepsTheSlotIfTheRejectionIsNotSaved(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	e := newEnv(t)
	dir := e.cfg.StateDir()
	out, path := loopCommitted(t, e, func() {
		if err := os.Chmod(dir, 0o500); err != nil {
			t.Fatal(err)
		}
	})
	os.Chmod(dir, 0o755)
	if out.NeedReboot || len(e.rauc.marks) != 1 || e.rauc.marks[0] != "good:booted" {
		t.Fatalf("%+v, marks %v", out, e.rauc.marks)
	}
	if len(e.sd.restarted) != 1 || e.sd.restarted[0] != "castmill-agent.service" {
		t.Fatalf("agent not started again: %v", e.sd.restarted)
	}
	if u := state.LoadUpdate(path); u.State != api.UpdateIdle {
		t.Fatalf("update state %+v", u)
	}
}

// The agent can't be stopped: still better to leave the loop.
func TestBootLoopFallsBackIfTheAgentCannotBeStopped(t *testing.T) {
	e := newEnv(t)
	out, path := loopCommitted(t, e, func() { e.sd.stopErr = errors.New("no bus") })
	if !out.NeedReboot || len(e.rauc.marks) != 1 || e.rauc.marks[0] != "bad:booted" {
		t.Fatalf("%+v, marks %v", out, e.rauc.marks)
	}
	if u := state.LoadUpdate(path); u.State != api.UpdateRolledBack {
		t.Fatalf("update state %+v", u)
	}
}

// The updater started installing into the other slot after the health check
// read the slot status: rejecting the booted one would leave no bootable
// slot.
func TestBootLoopRechecksTheFallbackSlot(t *testing.T) {
	for name, change := range map[string]func(st *rauc.Status){
		"install in flight":  func(st *rauc.Status) { st.Operation = "installing" },
		"other slot now bad": func(st *rauc.Status) { st.Slots[0].BootStatus = "bad" },
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			out, path := loopCommitted(t, e, func() {
				e.sd.onStop = func() { change(e.rauc.status) }
			})
			if out.NeedReboot || len(e.rauc.marks) != 1 || e.rauc.marks[0] != "good:booted" {
				t.Fatalf("%+v, marks %v", out, e.rauc.marks)
			}
			if len(e.sd.restarted) != 1 || e.sd.restarted[0] != agentUnit {
				t.Fatalf("agent not started again: %v", e.sd.restarted)
			}
			if u := state.LoadUpdate(path); u.State != api.UpdateIdle {
				t.Fatalf("update state %+v", u)
			}
		})
	}
}

// Marking the slot bad fails (it may have taken effect in part), or the
// reboot isn't answered: the rejection stays saved and the agent stopped, and
// the health check run again by systemd completes it, also after the
// settling time.
func TestBootLoopRejectionIsRetried(t *testing.T) {
	e := newEnv(t)
	e.rauc.markErr = errors.New("boot partition is read-only")
	var path string
	run := func() (*Outcome, error) { return e.check.Run(context.Background(), false) }
	// loopCommitted fails the test on an error: run the last boot here.
	path = filepath.Join(e.cfg.StateDir(), "update.json")
	if err := state.SaveUpdate(path, state.Update{State: api.UpdateIdle, Version: "0.2.0", TargetSlot: "B",
		ActivatedAt: e.now.Add(-time.Hour), Reported: true}); err != nil {
		t.Fatal(err)
	}
	e.rauc.markErr = nil
	for i := 1; i < loopBoots; i++ {
		e.boot(i, "40.0")
		if _, err := run(); err != nil {
			t.Fatal(err)
		}
	}
	e.boot(loopBoots, "40.0")
	e.rauc.markErr = errors.New("boot partition is read-only")
	e.rauc.marks = nil
	out, err := run()
	if err == nil || (out != nil && out.NeedReboot) {
		t.Fatalf("%+v, %v", out, err)
	}
	if len(e.sd.restarted) != 0 || len(e.rauc.marks) != 0 {
		t.Fatalf("restarted %v, marks %v", e.sd.restarted, e.rauc.marks)
	}
	if u := state.LoadUpdate(path); u.State != api.UpdateRolledBack {
		t.Fatalf("the rejection was undone: %+v", u)
	}
	// Run again later in the same boot, past the settling time (and after a
	// periodic report): still completed.
	e.boot(loopBoots, "400.0")
	if _, err := e.check.Run(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	e.rauc.markErr = nil
	if out, err = run(); err != nil || !out.NeedReboot || len(e.rauc.marks) != 1 || e.rauc.marks[0] != "bad:booted" {
		t.Fatalf("retry: %+v, %v, marks %v", out, err, e.rauc.marks)
	}
	// The reboot request failed too: asked again by the next run.
	e.rauc.marks = nil
	if out, err = run(); err != nil || !out.NeedReboot || len(e.rauc.marks) != 1 {
		t.Fatalf("second retry: %+v, %v, marks %v", out, err, e.rauc.marks)
	}
	if u := state.LoadUpdate(path); u.State != api.UpdateRolledBack || len(u.Rejected) != 1 {
		t.Fatalf("update state %+v", u)
	}
}

// A rejection that can't be completed is given up: everything is put back
// and the agent runs again.
func TestBootLoopRejectionGivenUp(t *testing.T) {
	e := newEnv(t)
	out, path := loopCommitted(t, e, func() {})
	if !out.NeedReboot {
		t.Fatal("not rejected")
	}
	// The reboot never happens; the health check runs again much later.
	e.boot(loopBoots, "1000.0")
	e.rauc.marks = nil
	// The slot can't be marked good again: the rejection stays, which holds
	// the updater (it could install into the only good slot). The agent
	// runs again all the same, for remote management.
	e.rauc.markGoodErr = errors.New("rauc is busy")
	e.sd.stopped = nil
	for i := 0; i < 2; i++ {
		if out, err := e.check.Run(context.Background(), false); err == nil {
			t.Fatalf("no error: %+v", out)
		}
	}
	if e.check.pendingRejection() == nil || len(e.sd.restarted) != 1 || len(e.sd.stopped) != 0 {
		t.Fatalf("rejection dropped, or restarted %v, stopped %v", e.sd.restarted, e.sd.stopped)
	}
	e.rauc.markGoodErr = nil
	out, err := e.check.Run(context.Background(), false)
	if err != nil || out.NeedReboot || len(e.rauc.marks) == 0 || slices.Contains(e.rauc.marks, "bad:booted") {
		t.Fatalf("%+v, %v, marks %v", out, err, e.rauc.marks)
	}
	// Restarted: it loaded the update state of the rejection.
	if len(e.sd.restarted) != 2 || len(e.sd.stopped) != 1 {
		t.Fatalf("agent not restarted: %v, stopped %v", e.sd.restarted, e.sd.stopped)
	}
	if u := state.LoadUpdate(path); u.State != api.UpdateIdle || len(u.Rejected) != 0 || u.LastError != "" {
		t.Fatalf("update state %+v", u)
	}
	if b := e.check.loadBootLoop(); e.check.pendingRejection() != nil || b.Boots != 0 {
		t.Fatalf("boot count %+v, pending %+v", b, e.check.pendingRejection())
	}
}

// The updater activated an update into the other slot after the health check
// read the update state: that slot is untried, not a fallback.
func TestBootLoopActivationRace(t *testing.T) {
	e := newEnv(t)
	var path string
	out, path := loopCommitted(t, e, func() {
		e.sd.onStop = func() {
			if err := state.SaveUpdate(filepath.Join(e.cfg.StateDir(), "update.json"),
				state.Update{State: api.UpdateActivating, Version: "0.3.0", TargetSlot: "A", ActivatedAt: e.now}); err != nil {
				t.Fatal(err)
			}
		}
	})
	if out.NeedReboot || len(e.rauc.marks) != 1 || e.rauc.marks[0] != "good:booted" {
		t.Fatalf("%+v, marks %v", out, e.rauc.marks)
	}
	if u := state.LoadUpdate(path); u.State != api.UpdateActivating || u.TargetSlot != "A" {
		t.Fatalf("update state %+v", u)
	}
	if len(e.sd.restarted) != 1 {
		t.Fatalf("agent not started again: %v", e.sd.restarted)
	}
}

// The stop timed out (it may still happen) and the rejection is aborted: the
// agent is started again anyway.
func TestBootLoopAbortAfterAnUnconfirmedStopRestartsTheAgent(t *testing.T) {
	e := newEnv(t)
	out, _ := loopCommitted(t, e, func() {
		e.sd.stopErr = context.DeadlineExceeded
		e.sd.onStop = func() { e.rauc.status.Operation = "installing" }
	})
	if out.NeedReboot || len(e.sd.restarted) != 1 || e.sd.restarted[0] != agentUnit {
		t.Fatalf("%+v, restarted %v", out, e.sd.restarted)
	}
}

// RAUC stops answering after the agent was stopped: the rejection gives up
// at its deadline and the agent is started again.
func TestBootLoopRAUCDoesNotAnswer(t *testing.T) {
	old := raucTimeout
	raucTimeout = 50 * time.Millisecond
	defer func() { raucTimeout = old }()
	e := newEnv(t)
	done := make(chan *Outcome, 1)
	go func() {
		out, _ := loopCommitted(t, e, func() {
			e.sd.onStop = func() { e.rauc.hang = true }
		})
		done <- out
	}()
	select {
	case out := <-done:
		if out.NeedReboot || len(e.sd.restarted) != 1 || e.sd.restarted[0] != agentUnit {
			t.Fatalf("%+v, restarted %v", out, e.sd.restarted)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the rejection waits for RAUC forever")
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
func TestBootLoopPendingRejectionWithoutRAUC(t *testing.T) {
	e := newEnv(t)
	out, path := loopCommitted(t, e, func() {})
	if !out.NeedReboot {
		t.Fatal("not rejected")
	}
	e.check.RAUC = nil
	e.boot(loopBoots, "60.0")
	if out, err := e.check.Run(context.Background(), false); err == nil {
		t.Fatalf("the retries would end: %+v", out)
	}
	// The periodic report is never an error for this.
	if _, err := e.check.Run(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if len(e.sd.restarted) != 0 {
		t.Fatalf("restarted %v", e.sd.restarted)
	}
	// Later the agent runs again (its updater on hold), but the rejection
	// stays: the slot may be marked bad and only RAUC can change that.
	e.boot(loopBoots, "1000.0")
	for i := 0; i < 2; i++ {
		if _, err := e.check.Run(context.Background(), false); err == nil {
			t.Fatal("the retries would end")
		}
	}
	if len(e.sd.restarted) != 1 || e.sd.restarted[0] != agentUnit {
		t.Fatalf("agent started %v", e.sd.restarted)
	}
	if u := state.LoadUpdate(path); e.check.pendingRejection() == nil || u.State != api.UpdateRolledBack {
		t.Fatalf("the rejection was dropped: %+v", u)
	}
	// RAUC is back: the slot is marked good, then the rejection is dropped.
	e.check.RAUC = e.rauc
	e.rauc.marks = nil
	if out, err := e.check.Run(context.Background(), false); err != nil || out.NeedReboot {
		t.Fatalf("%+v, %v", out, err)
	}
	if len(e.rauc.marks) == 0 || e.rauc.marks[0] != "good:booted" || e.check.pendingRejection() != nil {
		t.Fatalf("marks %v, pending %+v", e.rauc.marks, e.check.pendingRejection())
	}
	if u := state.LoadUpdate(path); u.State != api.UpdateIdle || len(u.Rejected) != 0 {
		t.Fatalf("update state %+v", u)
	}
}

// The flag was saved but not the update state (the second write failed):
// keeping the slot clears it and leaves the update state alone.
func TestBootLoopUnrejectAfterAPartialSave(t *testing.T) {
	e := newEnv(t)
	path := filepath.Join(e.cfg.StateDir(), "update.json")
	prev := state.Update{State: api.UpdateIdle, Version: "0.2.0", TargetSlot: "B", ActivatedAt: e.now, Reported: true}
	if err := state.SaveUpdate(path, prev); err != nil {
		t.Fatal(err)
	}
	e.boot(1, "40.0")
	e.check.countBoot("B", "0.2.0")
	if err := config.WriteJSONAtomic(e.check.rejectionPath(), rejection{Slot: "B", Version: "0.2.0"}, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := e.check.unreject(); err != nil {
		t.Fatal(err)
	}
	if p := e.check.pendingRejection(); p != nil {
		t.Fatalf("still pending: %+v", p)
	}
	if u := state.LoadUpdate(path); u.State != api.UpdateIdle || !u.Reported {
		t.Fatalf("update state %+v", u)
	}
}

// The periodic report (another service) resets the count while a rejection
// is pending: the rejection isn't lost. Once the device has left the slot,
// it's cleared.
func TestBootLoopReportKeepsThePendingRejection(t *testing.T) {
	e := newEnv(t)
	if out, _ := loopCommitted(t, e, func() {}); !out.NeedReboot {
		t.Fatal("not rejected")
	}
	e.boot(loopBoots, "400.0")
	if _, err := e.check.Run(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if p := e.check.pendingRejection(); p == nil || p.Slot != "B" {
		t.Fatalf("pending %+v", p)
	}
	// The reboot happened: slot A runs.
	e.rauc.status.BootSlot = "A"
	e.rauc.status.Slots[0].State, e.rauc.status.Slots[1].State = "booted", "inactive"
	e.rauc.status.Slots[1].BootStatus = "bad"
	e.boot(loopBoots+1, "40.0")
	if out, err := e.check.Run(context.Background(), false); err != nil || out.NeedReboot {
		t.Fatalf("%+v, %v", out, err)
	}
	if p := e.check.pendingRejection(); p != nil {
		t.Fatalf("still pending on the other slot: %+v", p)
	}
}

// The agent can't be started again after a rejection was given up: an
// error, and later runs (also in a settled boot) keep trying.
func TestBootLoopAgentRestartIsRetried(t *testing.T) {
	e := newEnv(t)
	e.sd.restartErr = errors.New("no bus")
	path := filepath.Join(e.cfg.StateDir(), "update.json")
	if err := state.SaveUpdate(path, state.Update{State: api.UpdateIdle, Version: "0.2.0", TargetSlot: "B",
		ActivatedAt: e.now.Add(-time.Hour), Reported: true}); err != nil {
		t.Fatal(err)
	}
	for i := 1; i < loopBoots; i++ {
		e.boot(i, "40.0")
		if _, err := e.check.Run(context.Background(), false); err != nil {
			t.Fatal(err)
		}
	}
	e.boot(loopBoots, "40.0")
	e.sd.onStop = func() { e.rauc.status.Operation = "installing" } // the slot is kept
	if out, err := e.check.Run(context.Background(), false); err == nil {
		t.Fatalf("no error: %+v", out)
	}
	e.sd.onStop = nil
	e.rauc.status.Operation = "idle"
	e.boot(loopBoots, "400.0") // settled: no rejection any more
	if out, err := e.check.Run(context.Background(), false); err == nil {
		t.Fatalf("no error in the settled boot: %+v", out)
	}
	e.sd.restartErr = nil
	if _, err := e.check.Run(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if len(e.sd.restarted) != 1 || e.sd.restarted[0] != agentUnit {
		t.Fatalf("restarted %v", e.sd.restarted)
	}
	// Started: later runs leave it alone.
	if _, err := e.check.Run(context.Background(), false); err != nil || len(e.sd.restarted) != 1 {
		t.Fatalf("restarted again: %v, %v", e.sd.restarted, err)
	}
}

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
func TestBootLoopWaitsForTheAgentToRun(t *testing.T) {
	old := startPoll
	startPoll = time.Millisecond
	defer func() { startPoll = old }()
	e := newEnv(t)
	e.sd.states[agentUnit] = "failed"
	if err := os.WriteFile(e.check.agentStoppedPath(), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	e.boot(1, "40.0")
	if out, err := e.check.Run(context.Background(), false); err == nil {
		t.Fatalf("no error although the agent failed to start: %+v", out)
	}
	if _, err := os.Stat(e.check.agentStoppedPath()); err != nil {
		t.Fatal("the mark was cleared")
	}
	e.sd.states[agentUnit] = "active"
	if _, err := e.check.Run(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(e.check.agentStoppedPath()); err == nil {
		t.Fatal("the mark is still there")
	}
}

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

// RAUC is connected but doesn't answer any more, with a rejection pending:
// after the give-up time the agent runs again, and the rejection stays.
func TestBootLoopPendingRejectionRAUCFails(t *testing.T) {
	e := newEnv(t)
	if out, _ := loopCommitted(t, e, func() {}); !out.NeedReboot {
		t.Fatal("not rejected")
	}
	e.rauc.statusErr = errors.New("no answer")
	e.boot(loopBoots, "400.0")
	if _, err := e.check.Run(context.Background(), false); err == nil || len(e.sd.restarted) != 0 {
		t.Fatalf("err %v, restarted %v", err, e.sd.restarted)
	}
	e.boot(loopBoots, "1000.0")
	for i := 0; i < 2; i++ {
		if _, err := e.check.Run(context.Background(), false); err == nil {
			t.Fatal("the retries would end")
		}
	}
	if len(e.sd.restarted) != 1 || e.check.pendingRejection() == nil {
		t.Fatalf("restarted %v, pending %+v", e.sd.restarted, e.check.pendingRejection())
	}
}

// The note that the agent is stopped can't be written: the agent isn't
// stopped (nothing would start it again), the slot is rejected all the same.
func TestBootLoopAgentNotStoppedWithoutTheNote(t *testing.T) {
	e := newEnv(t)
	out, _ := loopCommitted(t, e, func() {
		write(t, filepath.Join(e.root, "norun"), "")
		e.cfg.Paths.RunDir = filepath.Join(e.root, "norun", "x")
	})
	if !out.NeedReboot || len(e.sd.stopped) != 0 {
		t.Fatalf("%+v, stopped %v", out, e.sd.stopped)
	}
}

// Giving up puts back only what the rejection recorded: an update that was
// rolled back before stays so, and in the list of rejected versions.
func TestBootLoopUnrejectKeepsAnEarlierRollback(t *testing.T) {
	e := newEnv(t)
	path := filepath.Join(e.cfg.StateDir(), "update.json")
	prev := state.Update{Version: "0.2.0", TargetSlot: "B", ActivatedAt: e.now}
	prev.Reject("health check failed")
	if err := state.SaveUpdate(path, prev); err != nil {
		t.Fatal(err)
	}
	if err := e.check.recordRejection(path, &rauc.Slot{Bootname: "B", BundleVersion: "0.2.0"}, "boot loop"); err != nil {
		t.Fatal(err)
	}
	if err := e.check.unreject(); err != nil {
		t.Fatal(err)
	}
	if u := state.LoadUpdate(path); u.State != api.UpdateRolledBack || !slices.Contains(u.Rejected, "0.2.0") ||
		e.check.pendingRejection() != nil {
		t.Fatalf("update state %+v", u)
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
