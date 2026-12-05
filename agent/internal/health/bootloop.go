package health

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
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

const agentUnit = "castmill-agent.service"

// raucTimeout bounds RAUC's answers while the agent is stopped (a variable
// for the tests).
var raucTimeout = time.Minute

// rejectLoop marks the looping booted slot bad and asks for a reboot into the
// other one. It returns a nil Outcome when that isn't safe right now: the
// slot is kept and the next boot tries again.
//
// The agent is stopped first: its updater could start installing into the
// other slot (which makes it unbootable) or overwrite the update state.
// RAUC's own state is then read again, since an install already in flight
// continues without the agent.
func (c *Checker) rejectLoop(ctx context.Context, booted *rauc.Slot, n int, rep api.HealthReport) (*Outcome, error) {
	// stopping: a stop was asked for. Even one that failed or timed out may
	// still happen, so every path that doesn't reboot starts the agent again.
	stopping := false
	if s, ok := c.Systemd.(interface {
		StopUnit(context.Context, string) error
	}); ok {
		stopping = true
		sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		err := s.StopUnit(sctx, agentUnit)
		cancel()
		// Not stopped: go on. Leaving the device in its loop would be worse
		// than the small chance of the agent acting in the moment before
		// the reboot, and RAUC refuses to mark slots during an install.
		if err != nil {
			c.Log.Warn("stopping the agent", "err", err)
		}
	}
	restart := func() {
		if stopping {
			// Its own deadline: the rejection's may have passed already.
			sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			defer cancel()
			if rerr := c.Systemd.RestartUnit(sctx, agentUnit); rerr != nil {
				c.Log.Error("starting the agent again", "err", rerr)
			}
		}
	}
	keep := func(why string, err error) (*Outcome, error) {
		c.Log.Error("boot loop: keeping the slot for now", "slot", booted.Bootname, "reason", why, "err", err)
		restart()
		return nil, nil
	}
	// With a deadline from here on: the agent is stopped, and an unanswered
	// request (RAUC, or systemd for the report's checks) mustn't leave it so.
	rctx, cancel := context.WithTimeout(ctx, raucTimeout)
	defer cancel()
	st, err := c.RAUC.Status(rctx)
	if err != nil {
		return keep("reading the slot status", err)
	}
	other := st.Other()
	if (st.Operation != "" && st.Operation != "idle") || !usable(other) {
		return keep("the other slot is being installed or can't be booted", nil)
	}
	detail := fmt.Sprintf("%d boots in a row ended within %s", n, settleAfter)
	undo, err := c.recordRejection(booted, "rejected after it was committed: "+detail)
	if err != nil {
		// Without it an older agent on the other slot would install this
		// version again.
		return keep("saving the rejection", err)
	}
	c.Log.Error("boot loop: rejecting slot", "slot", booted.Bootname, "boots", n, "fallback", other.Bootname)
	rep.Checks = append(c.Check(rctx), api.HealthCheck{Name: "boot-loop", OK: false, Detail: detail})
	rep.Result, rep.Time = "fail", c.now().UTC()
	if err := c.save(rep, false); err != nil {
		c.Log.Error("saving health report", "err", err)
	}
	if err := c.RAUC.Mark(rctx, "bad", "booted"); err != nil {
		// The slot stays as it was: so do the update state and the agent.
		// systemd runs the health check again (Restart=on-failure).
		undo()
		restart()
		return &Outcome{Report: rep}, err
	}
	out := &Outcome{Report: rep, NeedReboot: true}
	if stopping {
		out.RestartIfNoReboot = agentUnit
	}
	return out, nil
}

// recordRejection saves the rejected update as rolled back before the reboot,
// so the agent on the other slot never installs it again, even an older agent
// that predates this guard (it already skips a rolled_back version). Called
// with the agent stopped, which keeps the update state in memory and could
// overwrite the file.
// It returns a function that puts the previous update state back.
func (c *Checker) recordRejection(booted *rauc.Slot, reason string) (undo func(), err error) {
	path := filepath.Join(c.Cfg.StateDir(), "update.json")
	prev := state.LoadUpdate(path)
	// Only a version an update installed in this slot (not the disk image's).
	if prev.ActivatedAt.IsZero() || prev.TargetSlot != booted.Bootname || prev.Version != booted.BundleVersion {
		return func() {}, nil
	}
	u := prev
	u.Rejected = slices.Clone(prev.Rejected)
	u.Reject(reason)
	return func() {
		if err := state.SaveUpdate(path, prev); err != nil {
			c.Log.Error("restoring the update state", "err", err)
		}
	}, state.SaveUpdate(path, u)
}
