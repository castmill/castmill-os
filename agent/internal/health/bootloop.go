package health

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/castmill/castmill-os/agent/internal/api"
	"github.com/castmill/castmill-os/agent/internal/config"
	"github.com/castmill/castmill-os/agent/internal/rauc"
	"github.com/castmill/castmill-os/agent/internal/state"
)

// Boot-loop guard (ADR-0011 decision 6). The health check commits the booted
// slot on every normal boot, which also resets GRUB's boot counter, so a slot
// that reboots after that (for example dm-verity finding a corrupted block in
// a file read late) would loop forever; the Raspberry Pi firmware only falls
// back during a trial boot anyway. So the health check counts the boots of
// each slot that end before the system has run for settleAfter. At
// loopBoots of them in a row it marks the slot bad and reboots into the
// other one. Strict enough that power cuts (an installer plugging the screen
// in and out) don't look like a loop.
const (
	loopBoots   = 5
	settleAfter = 5 * time.Minute
)

type bootLoop struct {
	Slot string `json:"slot"`
	// Version of the image in Slot: the count is about that image, not one
	// installed into the slot since.
	Version string `json:"version,omitempty"`
	BootID  string `json:"boot_id"`
	// Boots of Slot in a row that haven't (yet) run for settleAfter,
	// this one included.
	Boots int `json:"boots"`
	// RecordsRejections marks a count of this release, which writes
	// state.LoopRejectionFile when it rejects a slot: the count alone is then
	// no evidence of a rejection (state.LoopRejected).
	RecordsRejections bool `json:"records_rejections,omitempty"`
}

func (c *Checker) bootLoopPath() string { return filepath.Join(c.Cfg.StateDir(), "boot-loop.json") }

func (c *Checker) bootID() string {
	b, _ := os.ReadFile(filepath.Join(c.SysRoot, "proc/sys/kernel/random/boot_id"))
	return strings.TrimSpace(string(b))
}

func (c *Checker) uptime() time.Duration {
	b, err := os.ReadFile(filepath.Join(c.SysRoot, "proc/uptime"))
	if err != nil {
		return 0
	}
	f := strings.Fields(string(b))
	if len(f) == 0 {
		return 0
	}
	s, err := strconv.ParseFloat(f[0], 64)
	if err != nil {
		return 0
	}
	return time.Duration(s * float64(time.Second))
}

func (c *Checker) loadBootLoop() bootLoop {
	var b bootLoop
	_ = config.ReadJSON(c.bootLoopPath(), &b)
	return b
}

// countBoot records this boot of slot (holding version) and returns how many
// boots of it in a row ended (or may still end) before settling. A restarted
// health check doesn't count the same boot twice.
func (c *Checker) countBoot(slot, version string) int {
	b := c.loadBootLoop()
	id := c.bootID()
	same := b.Slot == slot && b.Version == version
	if b.BootID == id && same && id != "" {
		return b.Boots
	}
	if same {
		b.Boots++
	} else {
		b = bootLoop{Slot: slot, Version: version, Boots: 1}
	}
	b.BootID = id
	b.RecordsRejections = true
	if err := config.WriteJSONAtomic(c.bootLoopPath(), b, 0o644); err != nil {
		c.Log.Warn("saving the boot count", "err", err)
	}
	return b.Boots
}

// Settle resets the count once the system has run long enough (called by
// the periodic report, first run settleAfter after boot).
func (c *Checker) Settle() {
	if c.uptime() < settleAfter {
		return
	}
	c.resetBootCount()
}

// resetBootCount starts the count again (also when a trial boot commits a
// newly installed image).
func (c *Checker) resetBootCount() {
	b := c.loadBootLoop()
	if b.Boots == 0 {
		return
	}
	b.Boots = 0
	b.RecordsRejections = true
	if err := config.WriteJSONAtomic(c.bootLoopPath(), b, 0o644); err != nil {
		c.Log.Warn("resetting the boot count", "err", err)
	}
}

// usable reports whether the other slot can be booted instead: marked good
// and holding a system (slot A always does, from the disk image; slot B only
// after an update installed it).
func usable(s *rauc.Slot) bool {
	return s != nil && s.BootStatus == "good" && (s.BundleVersion != "" || s.Bootname == "A")
}

// raucTimeout bounds RAUC's answers (a variable for the tests).
var raucTimeout = time.Minute

// updateTarget reports whether slot holds an update that hasn't been
// committed (installing or its installation failed, waiting for activation,
// on trial or rolled back):
// never a slot to fall back to, even while RAUC still calls it good.
func updateTarget(u state.Update, slot *rauc.Slot) bool {
	if slot == nil || u.TargetSlot != slot.Bootname {
		return false
	}
	switch u.State {
	case api.UpdateInstalling, api.UpdateInstalled, api.UpdateActivating, api.UpdateRolledBack, api.UpdateFailed:
		return true
	}
	return false
}

// holdUpdates makes the agent's updater start no installation: it checks
// the file, under a lock, before it saves that it's installing. So once this
// returns, an installation either shows in the update state or won't start.
// Under /run: gone after the reboot.
func (c *Checker) holdUpdates() error {
	// Not written in place: the directory belongs to the agent's user, and
	// this runs as root (a symbolic link there would be followed).
	if err := config.WriteFileAtomic(c.Cfg.UpdateHoldPath(), nil, 0o644); err != nil {
		return err
	}
	release, err := c.Cfg.LockUpdateHold()
	if err != nil {
		return err
	}
	release()
	return nil
}

func (c *Checker) releaseUpdates() {
	if err := os.Remove(c.Cfg.UpdateHoldPath()); err != nil && !os.IsNotExist(err) {
		c.Log.Warn("boot loop: releasing updates", "err", err)
	}
}

// rejectLoop marks the looping booted slot bad and asks for a reboot into the
// other one. It returns a nil Outcome when the slot is kept: the other one is
// being installed, holds an update that isn't committed, or can't be booted.
//
// Updates are held first and RAUC's and the updater's state read after
// that, so an installation can't start unseen. If mark-bad or the reboot
// fails, the error makes systemd run the health check again, which comes
// back here until the boot has settled; Run then marks the slot good again
// and releases the updates.
func (c *Checker) rejectLoop(ctx context.Context, booted *rauc.Slot, n int, rep api.HealthReport) (*Outcome, error) {
	if err := c.holdUpdates(); err != nil {
		// The updater could write the other slot: keep this one.
		c.Log.Error("boot loop: can't hold updates, keeping the slot", "slot", booted.Bootname, "err", err)
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, raucTimeout)
	defer cancel()
	st, err := c.RAUC.Status(ctx)
	if err != nil {
		return nil, err
	}
	other := st.Other()
	// Not LoadUpdate: a state that can't be read isn't "no update", the
	// other slot may hold one that failed.
	var upd state.Update
	if err := config.ReadJSON(filepath.Join(c.Cfg.StateDir(), "update.json"), &upd); err != nil && !os.IsNotExist(err) {
		c.Log.Error("boot loop: can't read the update state, keeping the slot", "slot", booted.Bootname, "err", err)
		return nil, nil
	}
	if (st.Operation != "" && st.Operation != "idle") || !usable(other) || updateTarget(upd, other) {
		c.Log.Warn("boot loop, but the other slot can't be booted", "slot", booted.Bootname, "boots", n)
		return nil, nil
	}
	detail := fmt.Sprintf("%d boots in a row ended within %s", n, settleAfter)
	rep.Checks = append(c.Check(ctx), api.HealthCheck{Name: "boot-loop", OK: false, Detail: detail})
	if c.uptime() >= settleAfter {
		// Getting here took long enough (RAUC's answer, the checks) for
		// this boot to settle: not a loop after all. Checked last, right
		// before the slot is marked.
		c.Settle()
		return nil, nil
	}
	c.Log.Error("boot loop: rejecting slot", "slot", booted.Bootname, "boots", n, "fallback", other.Bootname)
	rep.Result, rep.Time = "fail", c.now().UTC()
	if err := c.save(rep, false); err != nil {
		c.Log.Error("saving health report", "err", err)
	}
	// First: only this record makes the updater reject the version for
	// good (ADR-0015). Without it, the slot isn't marked.
	if err := c.recordLoopRejection(booted); err != nil {
		return &Outcome{Report: rep}, fmt.Errorf("boot loop: recording the rejection: %w", err)
	}
	if err := c.RAUC.Mark(ctx, "bad", "booted"); err != nil {
		return &Outcome{Report: rep}, err
	}
	return &Outcome{Report: rep, NeedReboot: true}, nil
}
