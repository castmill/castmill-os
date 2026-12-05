package health

import (
	"context"
	"errors"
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

// rejection is a slot's rejection that was decided and saved while the device
// hasn't left the slot yet. It has its own file: the periodic report, a
// separate service, rewrites the count and would otherwise lose it.
type rejection struct {
	Slot    string `json:"slot"`
	Version string `json:"version,omitempty"`
	// Update: the rejection also recorded the update as rolled back (it
	// wasn't before), which giving up puts back.
	Update bool `json:"update,omitempty"`
}

func (c *Checker) rejectionPath() string { return c.Cfg.BootLoopRejectingPath() }

func (c *Checker) pendingRejection() *rejection {
	var r rejection
	if err := config.ReadJSON(c.rejectionPath(), &r); err != nil || r.Slot == "" {
		return nil
	}
	return &r
}

func (c *Checker) clearRejection() error {
	if err := os.Remove(c.rejectionPath()); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("clearing the rejection: %w", err)
	}
	// On disk now: a power cut mustn't bring a rejection back that was
	// given up.
	if d, err := os.Open(filepath.Dir(c.rejectionPath())); err == nil {
		_ = d.Sync()
		d.Close()
	}
	return nil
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

// startPoll: how often startAgent looks at the unit (a variable for the tests).
var startPoll = 200 * time.Millisecond

// raucTimeout bounds RAUC's answers while the agent is stopped (a variable
// for the tests).
var raucTimeout = time.Minute

// giveUpAfter bounds the retries of a rejection that can't be completed
// (mark-bad or the reboot keep failing): the slot is then kept after all.
const giveUpAfter = 3 * settleAfter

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

// rejectLoop marks the looping booted slot bad and asks for a reboot into the
// other one. It returns a nil Outcome when the slot is kept after all.
//
// The agent is stopped first: its updater could start installing into the
// other slot (which makes it unbootable), activate an update or overwrite
// the update state. RAUC's and the updater's state are then read again.
//
// Once the rejection is saved (boot-loop-rejecting.json, and update.json for an
// update), it's a decision to complete: when mark-bad or the reboot fails,
// their outcome is unknown, so nothing is undone and the agent stays
// stopped; the error makes systemd run the health check again, which comes
// back here (Run, "rejecting"). It only gives up when the other slot can't
// be booted any more or after giveUpAfter, and then puts everything back.
func (c *Checker) rejectLoop(ctx context.Context, booted *rauc.Slot, n int, rep api.HealthReport) (*Outcome, error) {
	// A stop that failed or timed out may still happen, so every path that
	// keeps the slot starts the agent again.
	stopping := false
	stop := func() {
		s, ok := c.Systemd.(interface {
			StopUnit(context.Context, string) error
		})
		if !ok {
			return
		}
		// Noted first, so any later health check starts it again if this
		// one can't (startAgent). Without the note it isn't stopped: nothing
		// would start it again. Its updater is held anyway once the
		// rejection is saved.
		if err := os.WriteFile(c.agentStoppedPath(), nil, 0o644); err != nil {
			c.Log.Warn("not stopping the agent: can't note it", "err", err)
			return
		}
		stopping = true
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		err := s.StopUnit(sctx, agentUnit)
		cancel()
		// Not stopped: go on. Leaving the device in its loop would be worse
		// than the small chance of the agent acting in the moment before
		// the reboot, and RAUC refuses to mark slots during an install.
		if err != nil {
			c.Log.Warn("stopping the agent", "err", err)
		}
	}
	// Not yet when giving up: the agent may run again already (Run), its
	// updater on hold until the rejection is cleared.
	giveUp := c.uptime() >= giveUpAfter
	if !giveUp {
		stop()
	}
	updPath := filepath.Join(c.Cfg.StateDir(), "update.json")
	keep := func(why string, err error) (*Outcome, error) {
		c.Log.Error("boot loop: keeping the slot", "slot", booted.Bootname, "reason", why, "err", err)
		pending := c.pendingRejection() != nil
		if pending {
			// An earlier attempt may have marked the slot bad. It's good
			// again before the updater runs, which could otherwise install
			// into the only good slot; if not, the rejection stays for the
			// next run.
			mctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), raucTimeout)
			merr := c.RAUC.Mark(mctx, "good", "booted")
			cancel()
			if merr != nil {
				return nil, fmt.Errorf("giving up the rejection of slot %s: %w", booted.Bootname, merr)
			}
		}
		// An agent that runs already (started while the rejection couldn't
		// be given up) holds the update state of the rejection and would
		// write it back: stopped before that state is put back and the
		// hold released, started again after.
		if pending && !stopping {
			stop()
		}
		if err := c.unreject(); err != nil {
			return nil, err // still pending: the next run gives up again
		}
		if stopping || pending {
			if err := c.startAgent(ctx); err != nil {
				return nil, err // the next run starts it (Run)
			}
		}
		return nil, nil // Run goes on (and marks the slot good)
	}
	if giveUp {
		return keep("the rejection couldn't be completed", nil)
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
	// The update state again: the updater may have activated or installed
	// an update until it stopped.
	if (st.Operation != "" && st.Operation != "idle") || !usable(other) || updateTarget(state.LoadUpdate(updPath), other) {
		return keep("the other slot is being installed, holds an untried update or can't be booted", nil)
	}
	detail := fmt.Sprintf("%d boots in a row ended within %s", n, settleAfter)
	if err := c.recordRejection(updPath, booted, "rejected after it was committed: "+detail); err != nil {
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
		// It may have taken effect in part (the Pi backend writes two
		// files): retried, not undone.
		return &Outcome{Report: rep}, err
	}
	return &Outcome{Report: rep, NeedReboot: true}, nil
}

// recordRejection saves the rejection: in its own file, so a health check
// run again completes it, and for an update as rolled back, so the agent on
// the other slot never installs it again, even an older agent that predates
// this guard (it already skips a rolled_back version). Called with the agent
// stopped, which keeps the update state in memory and could overwrite the
// file. Doing it again changes nothing.
func (c *Checker) recordRejection(updPath string, booted *rauc.Slot, reason string) error {
	u := state.LoadUpdate(updPath)
	// Only a version an update installed in this slot (not the disk image's).
	update := !u.ActivatedAt.IsZero() && u.TargetSlot == booted.Bootname && u.Version == booted.BundleVersion &&
		u.State != api.UpdateRolledBack
	r := rejection{Slot: booted.Bootname, Version: booted.BundleVersion, Update: update}
	if p := c.pendingRejection(); p != nil && p.Slot == r.Slot && p.Version == r.Version {
		r.Update = r.Update || p.Update // a retry: recorded the first time
	}
	// This file first: if the second write fails, unreject (which needs it)
	// still finds what to put back.
	if err := config.WriteJSONAtomic(c.rejectionPath(), r, 0o644); err != nil {
		return err
	}
	if update {
		u.Reject(reason)
		return state.SaveUpdate(updPath, u)
	}
	return nil
}

// agentStoppedPath marks that a rejection stopped the agent and it hasn't
// been started again. Under /run: gone after any reboot, like the stop.
func (c *Checker) agentStoppedPath() string {
	return filepath.Join(c.Cfg.Paths.RunDir, "agent-stopped-by-health")
}

// startAgent starts the agent stopped for a rejection, with its own
// deadline: the rejection's may have passed already. On an error the mark
// stays and every later health check tries again (Run).
func (c *Checker) startAgent(ctx context.Context) error {
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if err := c.Systemd.RestartUnit(sctx, agentUnit); err != nil {
		return fmt.Errorf("starting the agent again: %w", err)
	}
	// That only queued the job: wait until the agent runs.
	for {
		st, err := c.Systemd.UnitActive(sctx, agentUnit)
		if err == nil && st == "active" {
			break
		}
		if err == nil && st == "failed" {
			return errors.New("starting the agent again: the unit failed")
		}
		select {
		case <-sctx.Done():
			return fmt.Errorf("starting the agent again: %w (state %q)", sctx.Err(), st)
		case <-time.After(startPoll):
		}
	}
	if err := os.Remove(c.agentStoppedPath()); err != nil && !os.IsNotExist(err) {
		c.Log.Warn("clearing the stopped-agent mark", "err", err)
	}
	return nil
}

// pendingWithoutRAUC handles a saved rejection when RAUC can't be reached:
// always an error, so systemd keeps running the health check until RAUC is
// back and the rejection can be completed or given up properly (the slot may
// be marked bad already, and only RAUC can mark it good again).
func (c *Checker) pendingWithoutRAUC() error {
	if c.pendingRejection() == nil {
		return nil
	}
	return errors.New("a slot rejection is pending and RAUC isn't available")
}

// unreject puts back what recordRejection saved and starts the count again.
// An error leaves the rejection pending (and the updater on hold), for the
// next run.
func (c *Checker) unreject() error {
	updPath := filepath.Join(c.Cfg.StateDir(), "update.json")
	p := c.pendingRejection()
	if p == nil {
		return nil
	}
	// Only what recordRejection wrote: an update that was rolled back
	// before stays so, and in the list of rejected versions.
	if u := state.LoadUpdate(updPath); p.Update && u.State == api.UpdateRolledBack && u.TargetSlot == p.Slot &&
		u.Version == p.Version {
		u.State, u.LastError, u.Reported = api.UpdateIdle, "", true
		u.Rejected = slices.DeleteFunc(u.Rejected, func(v string) bool { return v == u.Version })
		if err := state.SaveUpdate(updPath, u); err != nil {
			return fmt.Errorf("restoring the update state: %w", err)
		}
	}
	if err := c.clearRejection(); err != nil {
		return err
	}
	c.resetBootCount()
	return nil
}
