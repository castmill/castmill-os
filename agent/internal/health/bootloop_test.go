package health

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/castmill/castmill-os/agent/internal/api"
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
