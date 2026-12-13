package health

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/castmill/castmill-os/agent/internal/api"
	"github.com/castmill/castmill-os/agent/internal/config"
	"github.com/castmill/castmill-os/agent/internal/grubenv"
	"github.com/castmill/castmill-os/agent/internal/state"
)

// grub makes e a GRUB device (EFI/BOOT/grub.cfg on the ESP) whose grubenv
// holds content; nil: no grubenv.
func (e *env) grub(content []byte) {
	write(e.t, filepath.Join(e.root, "boot/EFI/BOOT/grub.cfg"), "")
	e.check.GrubenvPath = GrubenvPath(e.root)
	if content != nil {
		if err := os.WriteFile(e.check.GrubenvPath, content, 0o600); err != nil {
			e.t.Fatal(err)
		}
	}
}

func (e *env) env() grubenv.Env {
	e.t.Helper()
	g, err := grubenv.Read(e.check.GrubenvPath)
	if err != nil {
		e.t.Fatal(err)
	}
	return g
}

// bootA makes slot A the booted one (B stays at 0.2.0).
func (e *env) bootA() {
	e.rauc.status.BootSlot = "A"
	e.rauc.status.Slots[0].State, e.rauc.status.Slots[1].State = "booted", "inactive"
}

func (e *env) update(u state.Update) {
	if err := state.SaveUpdate(filepath.Join(e.cfg.StateDir(), "update.json"), u); err != nil {
		e.t.Fatal(err)
	}
}

// B committed: version 0.2.0 into B, installed while A ran 0.1.0.
var committedB = state.Update{State: api.UpdateRunning, Version: "0.2.0", TargetSlot: "B", FromVersion: "0.1.0",
	ActivatedAt: time.Date(2026, 11, 20, 3, 0, 0, 0, time.UTC), Attempt: 1}

func check(rep api.HealthReport, name string) *api.HealthCheck {
	for i := range rep.Checks {
		if rep.Checks[i].Name == name {
			return &rep.Checks[i]
		}
	}
	return nil
}

// A damaged grubenv (here empty: a power cut while grub-editenv rewrote it)
// is rewritten from the update state before the slot is marked: back to the
// committed slot first, the other one bootable only if it holds a version
// that ran committed.
func TestDamagedGrubenvIsRewritten(t *testing.T) {
	for name, tc := range map[string]struct {
		setup func(e *env)
		want  grubenv.Env
		marks []string
	}{
		// GRUB's defaults booted A: the next reboot goes back to B.
		"committed B, booted A": {func(e *env) { e.bootA(); e.update(committedB) },
			grubenv.Env{Order: "B A", AOK: 1, ATry: 1, BOK: 1}, []string{"good:booted"}},
		"committed B, booted B": {func(e *env) { e.update(committedB) },
			grubenv.Env{Order: "B A", AOK: 1, BOK: 1, BTry: 1}, []string{"good:booted"}},
		// The trial goes on (this boot is its attempt 1); the repair
		// commits nothing, the trial does.
		"trial of B": {func(e *env) {
			u := committedB
			u.State = api.UpdateActivating
			e.update(u)
		}, grubenv.Env{Order: "B A", AOK: 1, BOK: 1, BTry: 1}, []string{"good:booted"}},
		// B holds no committed version: never bootable.
		"interrupted install into B": {func(e *env) {
			e.bootA()
			e.update(state.Update{State: api.UpdateInstalling, Version: "0.2.0", TargetSlot: "B", FromVersion: "0.1.0"})
		}, grubenv.Env{Order: "A B", AOK: 1, ATry: 1}, []string{"good:booted"}},
		"rolled back B": {func(e *env) {
			e.bootA()
			e.rauc.status.Slots[1].BootStatus = "bad" // as RAUC reads B_OK=0 after the rewrite
			u := committedB
			u.State = api.UpdateRolledBack
			e.update(u)
		}, grubenv.Env{Order: "A B", AOK: 1, ATry: 1}, []string{"good:booted"}},
		"another version in B": {func(e *env) {
			e.bootA()
			u := committedB
			u.Version = "0.3.0"
			e.update(u)
		}, grubenv.Env{Order: "A B", AOK: 1, ATry: 1}, []string{"good:booted"}},
		"B rejected by the boot-loop guard": {func(e *env) {
			e.bootA()
			e.update(committedB)
			if err := config.WriteJSONAtomic(filepath.Join(e.cfg.StateDir(), state.LoopRejectionFile),
				state.LoopRejection{Slot: "B", Version: "0.2.0"}, 0o644); err != nil {
				t.Fatal(err)
			}
		}, grubenv.Env{Order: "A B", AOK: 1, ATry: 1}, []string{"good:booted"}},
		"B's version rejected": {func(e *env) {
			e.bootA()
			u := committedB
			u.Rejected = []string{"0.2.0"}
			e.update(u)
		}, grubenv.Env{Order: "A B", AOK: 1, ATry: 1}, []string{"good:booted"}},
		// Slot A may hold anything.
		"update state unreadable": {func(e *env) {
			write(t, filepath.Join(e.cfg.StateDir(), "update.json"), "{")
		}, grubenv.Env{Order: "B A", BOK: 1, BTry: 1}, []string{"good:booted"}},
		// The previous version in A (with no version in RAUC's status for
		// the factory image) is the fallback of committed B.
		"committed B, factory A": {func(e *env) {
			e.rauc.status.Slots[0].BundleVersion = ""
			e.update(committedB)
		}, grubenv.Env{Order: "B A", AOK: 1, BOK: 1, BTry: 1}, []string{"good:booted"}},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.grub([]byte{})
			tc.setup(e)
			out, err := e.check.Run(context.Background(), false)
			if err != nil {
				t.Fatal(err)
			}
			if got := e.env(); got != tc.want {
				t.Fatalf("grubenv %+v, want %+v", got, tc.want)
			}
			if !slices.Equal(e.rauc.marks, tc.marks) || !out.Report.Committed {
				t.Fatalf("marks %v, %+v", e.rauc.marks, out.Report)
			}
			if !out.Report.Trial {
				if ch := check(out.Report, "bootloader"); ch == nil || !ch.OK || !strings.Contains(ch.Detail, "rewritten") {
					t.Fatalf("checks %+v", out.Report.Checks)
				}
			}
		})
	}
}

// A device that was never updated ends with the factory grubenv once RAUC
// marked A good (grub-editenv set A_OK=1 A_TRY=0).
func TestDamagedGrubenvNeverUpdated(t *testing.T) {
	e := newEnv(t)
	e.grub(bytes.Repeat([]byte{0}, grubenv.Size))
	e.bootA()
	e.rauc.status.Slots[1].BundleVersion = "" // B never installed
	e.rauc.onGood = func() {
		g := e.env()
		g.AOK, g.ATry = 1, 0
		if err := grubenv.Write(e.check.GrubenvPath, g); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.check.Run(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(e.check.GrubenvPath)
	if want := grubenv.Encode(grubenv.Env{Order: "A B", AOK: 1}); !bytes.Equal(b, want) {
		t.Fatalf("%q", b)
	}
}

// Updates are held while the slots and the update state are read and the
// file written, and released afterwards (a trial releases no hold itself);
// a hold that was there (a pending rejection) stays.
func TestGrubenvRepairHoldsUpdates(t *testing.T) {
	e := newEnv(t)
	e.grub([]byte{})
	u := committedB
	u.State = api.UpdateActivating
	e.update(u)
	calls, heldAtRead := 0, false
	e.rauc.onStatus = func() {
		if calls++; calls == 2 { // the repair's
			heldAtRead = held(e)
		}
	}
	if _, err := e.check.Run(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if !heldAtRead || held(e) {
		t.Fatalf("held while reading %v, held after %v", heldAtRead, held(e))
	}

	e = newEnv(t)
	e.grub([]byte{})
	e.update(committedB)
	write(t, e.cfg.UpdateHoldPath(), "")
	if _, _, err := e.check.repairGrubenv(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if !held(e) {
		t.Fatal("released the hold of a pending rejection")
	}
}

// RAUC is installing (it can't be with a damaged grubenv, but its state is
// what counts): nothing is written, the error makes systemd try again.
func TestGrubenvRepairWaitsForRAUC(t *testing.T) {
	e := newEnv(t)
	e.grub([]byte{})
	e.update(committedB)
	e.rauc.status.Operation = "installing"
	if _, err := e.check.Run(context.Background(), false); err == nil || len(e.rauc.marks) != 0 {
		t.Fatalf("err %v, marks %v", err, e.rauc.marks)
	}
	if b, _ := os.ReadFile(e.check.GrubenvPath); len(b) != 0 {
		t.Fatalf("written: %q", b)
	}
}

// A grubenv that parses is never written, also when GRUB skipped a slot:
// that is reported (local only), and the slot isn't marked.
func TestSkippedSlotIsReportedNotRewritten(t *testing.T) {
	for try, want := range map[int]string{
		3: "slot B used up its 3 boot attempts (power cuts, a crash early in boot, or a kernel that can't be loaded); running slot A",
		1: "slot B's kernel couldn't be loaded; running slot A",
	} {
		e := newEnv(t)
		before := grubenv.Encode(grubenv.Env{Order: "B A", AOK: 1, ATry: 1, BOK: 1, BTry: try})
		e.grub(before)
		e.bootA()
		e.rauc.status.Slots[1].BootStatus = "bad" // B_TRY != 0
		e.update(committedB)
		out, err := e.check.Run(context.Background(), false)
		if err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(e.check.GrubenvPath); !bytes.Equal(b, before) {
			t.Fatalf("TRY=%d: grubenv written: %q", try, b)
		}
		if ch := check(out.Report, "bootloader"); ch == nil || ch.OK || ch.Detail != want {
			t.Fatalf("TRY=%d: checks %+v", try, out.Report.Checks)
		}
		if !slices.Equal(e.rauc.marks, []string{"good:booted"}) || !out.Report.Committed {
			t.Fatalf("TRY=%d: marks %v", try, e.rauc.marks)
		}
	}
}

// Booting the slot first in ORDER, or one that wasn't bootable, is no skip.
func TestSkipped(t *testing.T) {
	for _, g := range []grubenv.Env{
		{Order: "A B", AOK: 1, ATry: 1, BOK: 1},
		{Order: "B A", AOK: 1, ATry: 1, BOK: 0, BTry: 3},
		{Order: "B A", AOK: 1, ATry: 1, BOK: 1, BTry: 0},
	} {
		if ch := skipped(g, "A"); ch != nil {
			t.Errorf("%+v: %+v", g, ch)
		}
	}
}

// Not a GRUB device (Raspberry Pi: no EFI/BOOT/grub.cfg): no grubenv is
// read or created.
func TestNoGrubenvWithoutGRUB(t *testing.T) {
	e := newEnv(t)
	if p := GrubenvPath(e.root); p != "" {
		t.Fatalf("path %q", p)
	}
	write(t, filepath.Join(e.root, "boot/EFI/BOOT/x"), "")
	if _, err := e.check.Run(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(e.root, "boot/EFI/BOOT/grubenv")); !os.IsNotExist(err) {
		t.Fatalf("grubenv: %v", err)
	}
}

// The periodic report (/boot is read-only there) never writes grubenv; it
// says it's damaged.
func TestReportOnlyNeverWritesGrubenv(t *testing.T) {
	e := newEnv(t)
	e.grub([]byte("# GRUB Environment Block\nORDER=A"))
	e.update(committedB)
	out, err := e.check.Run(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(e.check.GrubenvPath); string(b) != "# GRUB Environment Block\nORDER=A" {
		t.Fatalf("written: %q", b)
	}
	if ch := check(out.Report, "bootloader"); ch == nil || ch.OK {
		t.Fatalf("checks %+v", out.Report.Checks)
	}
}

// A trial slot whose attempts GRUB used up (B_OK=1, B_TRY=3) is "bad" to
// RAUC already, but GRUB's degraded boot could still pick it: after the
// fallback it's marked bad in grubenv too.
func TestFallbackMarksAnExhaustedSlotBad(t *testing.T) {
	for bOK, marks := range map[int][]string{
		1: {"good:booted", "bad:other"},
		0: {"good:booted"}, // marked bad already
	} {
		e := newEnv(t)
		e.grub(grubenv.Encode(grubenv.Env{Order: "B A", AOK: 1, ATry: 1, BOK: bOK, BTry: 3}))
		e.bootA()
		e.rauc.status.Slots[1].BootStatus = "bad"
		u := committedB
		u.State = api.UpdateActivating
		e.update(u)
		if _, err := e.check.Run(context.Background(), false); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(e.rauc.marks, marks) {
			t.Fatalf("B_OK=%d: marks %v", bOK, e.rauc.marks)
		}
	}
}

// The boot-loop guard records its rejection before it marks the slot bad;
// without the record it marks nothing.
func TestBootLoopRecordsItsRejection(t *testing.T) {
	e := newEnv(t)
	recorded := false
	e.rauc.onBad = func() {
		var r state.LoopRejection
		recorded = config.ReadJSON(e.check.loopRejectionPath(), &r) == nil && r.Slot == "B" && r.Version == "0.2.0" &&
			r.BootID == "boot-5"
	}
	if out, err := loop(t, e, func() {}); err != nil || !out.NeedReboot || !recorded {
		t.Fatalf("%+v, %v, recorded %v", out, err, recorded)
	}

	e = newEnv(t)
	out, err := loop(t, e, func() {
		// The record can't be written (a directory in its place).
		write(t, filepath.Join(e.check.loopRejectionPath(), "x"), "")
	})
	if err == nil || out.NeedReboot || slices.Contains(e.rauc.marks, "bad:booted") {
		t.Fatalf("%+v, %v, marks %v", out, err, e.rauc.marks)
	}
}

// The record goes once its slot is marked good again: the rejection didn't
// complete (the boot settled first), or a new image there was committed.
func TestLoopRejectionClearedByMarkGood(t *testing.T) {
	e := newEnv(t)
	if out, err := loop(t, e, func() {}); err != nil || !out.NeedReboot {
		t.Fatalf("%+v, %v", out, err)
	}
	e.boot(loopBoots, "400.0") // the reboot never happened
	if _, err := e.check.Run(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(e.check.loopRejectionPath()); !os.IsNotExist(err) {
		t.Fatalf("record kept: %v", err)
	}

	// Another slot's mark-good leaves it.
	e = newEnv(t)
	rec := state.LoopRejection{Slot: "A", Version: "0.1.0"}
	if err := config.WriteJSONAtomic(e.check.loopRejectionPath(), rec, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := e.check.Run(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(e.check.loopRejectionPath()); err != nil {
		t.Fatalf("another slot's record removed: %v", err)
	}
	// A trial of a new image in A commits it.
	e.bootA()
	e.trial("A")
	e.rauc.status.Slots[0].BundleVersion = "0.2.0"
	if out, err := e.check.Run(context.Background(), false); err != nil || !out.Report.Committed {
		t.Fatalf("%+v, %v", out, err)
	}
	if _, err := os.Stat(e.check.loopRejectionPath()); !os.IsNotExist(err) {
		t.Fatalf("record kept after a commit: %v", err)
	}
}

// An installation the updater admitted just before the hold reaches RAUC
// while the block is rewritten: RAUC's mark of its target slot writes back
// what it read (a block grub-editenv accepts and Parse doesn't). Nothing is
// committed, and the check runs again once RAUC is idle.
func TestGrubenvRepairRacesInstall(t *testing.T) {
	damaged := bytes.Replace(grubenv.Encode(grubenv.Env{Order: "A B", AOK: 1, BOK: 1}), []byte("ORDER=A B\n"), []byte("ORDER=A  B\n"), 1)
	for name, writeBack := range map[string]bool{"write-back": true, "busy only": false} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.grub(damaged)
			e.bootA()
			e.update(state.Update{State: api.UpdateInstalling, Version: "0.3.0", TargetSlot: "B", FromVersion: "0.1.0", Attempt: 2})
			n := 0
			e.rauc.onStatus = func() {
				if n++; n == 3 { // the repair's status after its write
					e.rauc.status.Operation = "installing"
					if writeBack {
						e.grub(damaged)
					}
				}
			}
			if _, err := e.check.Run(context.Background(), false); err == nil || len(e.rauc.marks) != 0 {
				t.Fatalf("err %v, marks %v", err, e.rauc.marks)
			}
			// systemd runs it again once RAUC is idle.
			e.rauc.onStatus, e.rauc.status.Operation = nil, "idle"
			if _, err := e.check.Run(context.Background(), false); err != nil {
				t.Fatal(err)
			}
			if _, err := grubenv.Read(e.check.GrubenvPath); err != nil {
				t.Fatalf("still damaged: %v", err)
			}
		})
	}
}
