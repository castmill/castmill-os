package health

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/castmill/castmill-os/agent/internal/api"
	"github.com/castmill/castmill-os/agent/internal/config"
	"github.com/castmill/castmill-os/agent/internal/grubenv"
	"github.com/castmill/castmill-os/agent/internal/rauc"
	"github.com/castmill/castmill-os/agent/internal/state"
)

// grubenv on GRUB devices (ADR-0015). RAUC reads and writes it with
// grub-editenv, which truncates the file and writes it again: a power cut
// then can leave it empty or cut short. GRUB then boots its defaults (slot
// A, no boot counting), and RAUC can read no slot's state and mark none,
// so no update installs and the health check can't mark the slot good.
// The health check rewrites a damaged grubenv from what the device knows,
// before anything asks RAUC to mark a slot. A grubenv that parses is never
// written here: every other change stays with RAUC.

// GrubenvPath is grubenv's path on a device that boots with GRUB: its ESP
// has EFI/BOOT/grub.cfg (x86-64, vm-arm64). "" on the Raspberry Pi, which
// boots with the firmware's tryboot.
func GrubenvPath(sysRoot string) string {
	dir := filepath.Join(sysRoot, "boot/EFI/BOOT")
	if _, err := os.Stat(filepath.Join(dir, "grub.cfg")); err != nil {
		return ""
	}
	return filepath.Join(dir, "grubenv")
}

// repairGrubenv rewrites grubenv when it's damaged. bootedFirst: the booted
// slot is on trial or was committed in this trial, so it stays first in
// ORDER. It returns RAUC's status read after the rewrite and a check for the
// report; nil for both when grubenv was fine. An error (RAUC busy or not
// answering, the write failing) makes systemd run the check again.
//
// As rejectLoop: updates are held and the verdict lock taken first, so no
// installation starts and no verdict is given while the slots and the
// update state are read and the file is written. An installation admitted
// just before the hold may still reach RAUC: the status read after the
// write shows it, and the file is read back once more.
func (c *Checker) repairGrubenv(ctx context.Context, bootedFirst bool) (*rauc.Status, *api.HealthCheck, error) {
	if _, err := grubenv.Read(c.GrubenvPath); err == nil {
		return nil, nil, nil
	}
	_, err := os.Stat(c.Cfg.UpdateHoldPath())
	heldBefore := err == nil
	if err := c.holdUpdates(); err != nil {
		return nil, nil, fmt.Errorf("grubenv: can't hold updates: %w", err)
	}
	if !heldBefore {
		// A pending rejection keeps its own hold.
		defer c.releaseUpdates()
	}
	unlock := c.verdictLock()
	defer unlock()

	sctx, cancel := context.WithTimeout(ctx, raucTimeout)
	st, err := c.RAUC.Status(sctx)
	cancel()
	if err != nil {
		return nil, nil, err
	}
	b, o := st.Booted(), st.Other()
	if b == nil || o == nil {
		return nil, nil, errors.New("grubenv: A/B slots not found")
	}
	_, damage := grubenv.Read(c.GrubenvPath)
	if damage == nil {
		return st, nil, nil // rewritten meanwhile
	}
	if busy(st) {
		return nil, nil, fmt.Errorf("grubenv is damaged (%v), and RAUC is busy (%s)", damage, st.Operation)
	}
	// Not LoadUpdate: a state that can't be read isn't "never updated".
	upd, known := state.Update{State: api.UpdateIdle}, true
	if err := config.ReadJSON(filepath.Join(c.Cfg.StateDir(), "update.json"), &upd); err != nil && !os.IsNotExist(err) {
		c.Log.Error("grubenv: can't read the update state; only the booted slot is marked bootable", "err", err)
		known = false
	}
	// The booted slot reached the health check: bootable, and this boot
	// is attempt 1 (the mark-good that follows resets it). The other slot
	// only if it holds a committed version that wasn't rejected since.
	otherOK := known && c.holdsCommitted(o, upd)
	first := b.Bootname
	if !bootedFirst && otherOK && committedSlot(upd, b.Bootname) == o.Bootname {
		// GRUB booted its defaults instead of the committed slot: the next
		// reboot goes back to it, with its 3 attempts and this one to
		// fall back to.
		first = o.Bootname
	}
	if pair := b.Bootname + o.Bootname; pair != "AB" && pair != "BA" {
		return nil, nil, fmt.Errorf("grubenv: unknown slots %q and %q", b.Bootname, o.Bootname)
	}
	var e grubenv.Env
	set := func(slot string, ok, try int) {
		if slot == "A" {
			e.AOK, e.ATry = ok, try
		} else {
			e.BOK, e.BTry = ok, try
		}
	}
	set(b.Bootname, 1, 1)
	set(o.Bootname, btoi(otherOK), 0)
	e.Order = first + " " + otherSlot(first)
	if err := grubenv.Write(c.GrubenvPath, e); err != nil {
		return nil, nil, fmt.Errorf("grubenv is damaged (%v) and can't be rewritten: %w", damage, err)
	}
	detail := fmt.Sprintf("grubenv was damaged (%v) and has been rewritten: ORDER=%s A_OK=%d A_TRY=%d B_OK=%d B_TRY=%d",
		damage, e.Order, e.AOK, e.ATry, e.BOK, e.BTry)
	c.Log.Error(detail)
	// RAUC reads grubenv on every request: its view of the slots changed.
	sctx, cancel = context.WithTimeout(ctx, raucTimeout)
	defer cancel()
	if st, err = c.RAUC.Status(sctx); err != nil {
		return nil, nil, err
	}
	if st.Booted() == nil {
		return nil, nil, fmt.Errorf("cannot determine the booted slot (BootSlot=%q)", st.BootSlot)
	}
	// The hold stops new installations, not one the updater admitted just
	// before it: RAUC may have started it meanwhile, and its mark of the
	// target slot rewritten grubenv from what it read. The check then runs
	// again, once RAUC is idle.
	if got, err := grubenv.Read(c.GrubenvPath); busy(st) || err != nil || got != e {
		return nil, nil, fmt.Errorf("grubenv changed while it was rewritten (RAUC: %s); checking it again", st.Operation)
	}
	return st, &api.HealthCheck{Name: "bootloader", OK: true, Detail: detail}, nil
}

// busy reports whether RAUC is running an operation (an installation).
func busy(st *rauc.Status) bool { return st.Operation != "" && st.Operation != "idle" }

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// committedState: upd's version was committed (running, or idle once that
// was reported).
func committedState(upd state.Update) bool {
	return upd.State == api.UpdateRunning || upd.State == api.UpdateIdle && upd.Reported
}

// committedSlot is the slot the device runs when nothing went wrong: the
// last update's slot once it's committed, otherwise the slot that ran when
// that update was installed (an installation always targets the slot that
// isn't booted). Without an update on record (never updated, or /data was
// reset), the booted slot.
func committedSlot(upd state.Update, booted string) string {
	switch {
	case upd.TargetSlot == "":
		return booted
	case committedState(upd):
		return upd.TargetSlot
	}
	return otherSlot(upd.TargetSlot)
}

func otherSlot(s string) string {
	if s == "A" {
		return "B"
	}
	return "A"
}

// holdsCommitted reports whether slot s holds a version that ran committed
// and wasn't rejected since: the last update once committed, or the version
// that ran when it was installed. Never updated: only slot A holds a system
// (the disk image's, whose version RAUC doesn't know).
func (c *Checker) holdsCommitted(s *rauc.Slot, upd state.Update) bool {
	key := state.VersionKey
	version := s.BundleVersion
	switch {
	case upd.TargetSlot == "":
		if s.Bootname != "A" {
			return false
		}
	case s.Bootname == upd.TargetSlot:
		if !committedState(upd) || key(s.BundleVersion) != key(upd.Version) {
			return false
		}
	default:
		if key(s.BundleVersion) != key(upd.FromVersion) && !(s.Bootname == "A" && s.BundleVersion == "") {
			return false
		}
	}
	return !slices.ContainsFunc(upd.Rejected, func(v string) bool { return key(v) == key(version) }) &&
		!state.LoopRejected(c.Cfg.StateDir(), s.Bootname, version)
}

// skipped returns a failing "bootloader" check when GRUB didn't boot the
// slot first in ORDER though it's marked bootable: it used up its attempts,
// or its kernel couldn't be loaded and GRUB booted the other slot in the
// same boot. GRUB keeps skipping it until something marks it again; the
// agent's updater installs the version again (ADR-0015).
func skipped(e grubenv.Env, booted string) *api.HealthCheck {
	x := e.First()
	if x == booted || e.OK(x) != 1 || e.Try(x) == 0 {
		return nil
	}
	detail := fmt.Sprintf("slot %s's kernel couldn't be loaded; running slot %s", x, booted)
	if e.Try(x) >= 3 {
		detail = fmt.Sprintf("slot %s used up its 3 boot attempts (power cuts, a crash early in boot, or a kernel "+
			"that can't be loaded); running slot %s", x, booted)
	}
	return &api.HealthCheck{Name: "bootloader", OK: false, Detail: detail}
}

// The boot-loop guard's record (state.LoopRejectionFile).
func (c *Checker) loopRejectionPath() string {
	return filepath.Join(c.Cfg.StateDir(), state.LoopRejectionFile)
}

// recordLoopRejection is saved right before the looping slot is marked bad.
func (c *Checker) recordLoopRejection(s *rauc.Slot) error {
	return config.WriteJSONAtomic(c.loopRejectionPath(),
		state.LoopRejection{Slot: s.Bootname, Version: s.BundleVersion, BootID: c.bootID()}, 0o644)
}

// clearLoopRejection removes the record once slot is marked good again: the
// rejection didn't complete (the slot was kept), or a new image there was
// committed. Either way the record no longer holds.
func (c *Checker) clearLoopRejection(slot string) {
	var r state.LoopRejection
	if err := config.ReadJSON(c.loopRejectionPath(), &r); err != nil || r.Slot != slot {
		return
	}
	if err := config.RemoveSync(c.loopRejectionPath()); err != nil {
		c.Log.Warn("removing the boot-loop rejection", "err", err)
	}
}
