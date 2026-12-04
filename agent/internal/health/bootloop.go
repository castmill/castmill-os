package health

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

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
	Slot   string `json:"slot"`
	BootID string `json:"boot_id"`
	// Boots of Slot in a row that haven't (yet) run for settleAfter,
	// this one included.
	Boots int `json:"boots"`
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

// countBoot records this boot of slot and returns how many boots of it in a
// row ended (or may still end) before settling. A restarted health check
// doesn't count the same boot twice.
func (c *Checker) countBoot(slot string) int {
	b := c.loadBootLoop()
	id := c.bootID()
	if b.BootID == id && b.Slot == slot && id != "" {
		return b.Boots
	}
	if b.Slot == slot {
		b.Boots++
	} else {
		b = bootLoop{Slot: slot, Boots: 1}
	}
	b.BootID = id
	if err := config.WriteJSONAtomic(c.bootLoopPath(), b, 0o644); err != nil {
		c.Log.Warn("saving the boot count", "err", err)
	}
	return b.Boots
}

// settle resets the count once the system has run long enough (called by
// the periodic report, first run settleAfter after boot).
func (c *Checker) settle() {
	if c.uptime() < settleAfter {
		return
	}
	b := c.loadBootLoop()
	if b.Boots == 0 {
		return
	}
	b.Boots = 0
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

// recordRejection saves the rejected update as rolled back before the reboot,
// so the agent on the other slot never installs it again, even an older agent
// that predates this guard (it already skips a rolled_back version). The
// running agent keeps the update state in memory and could overwrite the
// file, so it's stopped first; we're rebooting anyway.
//
// An error means nothing durable was saved and the slot must not be rejected
// now (the next boot tries again). A failed stop isn't one: the agent only
// writes the file when the update state changes, and leaving the device in
// its loop would be worse.
func (c *Checker) recordRejection(ctx context.Context, booted *rauc.Slot, reason string) error {
	path := filepath.Join(c.Cfg.StateDir(), "update.json")
	// Only a version an update installed in this slot (not the disk image's).
	mine := func(u state.Update) bool {
		return !u.ActivatedAt.IsZero() && u.TargetSlot == booted.Bootname && u.Version == booted.BundleVersion
	}
	if !mine(state.LoadUpdate(path)) {
		return nil
	}
	const agent = "castmill-agent.service"
	stopped := false
	if s, ok := c.Systemd.(interface {
		StopUnit(context.Context, string) error
	}); ok {
		sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		err := s.StopUnit(sctx, agent)
		cancel()
		if stopped = err == nil; !stopped {
			c.Log.Warn("stopping the agent", "err", err)
		}
	}
	u := state.LoadUpdate(path) // again: the agent may have written it until it stopped
	if !mine(u) {
		return nil
	}
	u.Reject(reason)
	err := state.SaveUpdate(path, u)
	if err != nil && stopped {
		if rerr := c.Systemd.RestartUnit(ctx, agent); rerr != nil {
			c.Log.Error("starting the agent again", "err", rerr)
		}
	}
	return err
}
