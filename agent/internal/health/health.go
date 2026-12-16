// Package health implements castmill-health (spec 05, REL-002).
//
// Trial boot: the agent activated a new slot (update state "activating" with
// target == booted slot). The checks must all pass within the timeout; then
// the slot is committed with mark-good. Otherwise mark-bad + reboot, and the
// bootloader falls back to the previous slot.
//
// Normal boot: the booted slot is marked good straight away (this also resets
// the bootloader's try counter) and the checks run report-only. A committed
// slot is rejected only when it keeps rebooting (bootloop.go).
package health

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/castmill/castmill-os/agent/internal/api"
	"github.com/castmill/castmill-os/agent/internal/config"
	"github.com/castmill/castmill-os/agent/internal/grubenv"
	"github.com/castmill/castmill-os/agent/internal/rauc"
	"github.com/castmill/castmill-os/agent/internal/session"
	"github.com/castmill/castmill-os/agent/internal/state"
	"github.com/castmill/castmill-os/agent/internal/system"
	"github.com/castmill/castmill-os/agent/internal/telemetry"
)

// Freshness limits.
const (
	frameMaxAge   = 60 * time.Second
	stateMaxAge   = 60 * time.Second
	backendMaxAge = 10 * time.Minute
)

// Checker runs the checks. Fields are injectable for tests.
type Checker struct {
	Cfg     *config.Agent
	RAUC    rauc.Client
	Systemd system.Manager
	Log     *slog.Logger
	// SysRoot is "/" on a device.
	SysRoot string
	// Now defaults to time.Now.
	Now func() time.Time
	// Interval between attempts during a trial boot.
	Interval time.Duration
	// Baseline is what the device had before the update was activated
	// (ADR-0014); nil outside a trial and for an update activated by a
	// version that didn't record one.
	Baseline *state.Baseline
	// HeartbeatPath gets the uptime at every attempt of a trial, for
	// castmill-trial-guard; empty: none.
	HeartbeatPath string
	// VerdictLockPath is locked (flock) while the trial's verdict is given:
	// mark-good or mark-bad and the report. castmill-trial-guard takes the
	// same lock, so it can't reject a slot the check is committing; empty:
	// no lock.
	VerdictLockPath string
	// FailingPath keeps, per check, the uptime at which it started failing
	// in this boot, so a restart of the health check doesn't reset the 10
	// minutes of ADR-0014, rule 3 (it lives in /run); empty: in memory.
	FailingPath string
	// MarkedGoodPath exists from the moment a commit asks RAUC to mark the
	// slot good until its report is saved: the slot may be good in the
	// bootloader with nothing in /data saying so. castmill-trial-guard,
	// finding the lock held or /data stalled, then rejects the slot rather
	// than only rebooting (commit re-checks RejectedPath after mark-good,
	// so the rejection wins); empty: none.
	MarkedGoodPath string
	// CommittedPath is created once the booted slot is committed in this
	// boot: castmill-trial-guard checks it last, so a commit that finished
	// after it read the report isn't taken for a silent check; empty: none.
	CommittedPath string
	// RejectedPath exists once the booted slot was rejected in this boot,
	// by castmill-trial-guard or by this check: final, nothing marks it
	// good again (that would undo the rollback); empty: none.
	RejectedPath string
	// GrubenvPath is GRUB's environment block on the ESP (GrubenvPath()):
	// rewritten when it's damaged, read to tell a slot GRUB skipped
	// (ADR-0015); empty: not a GRUB device.
	GrubenvPath string
	// commitSaving, when set (tests), runs just before a commit's report is
	// saved.
	commitSaving func()
}

// Checks that prove the new version is at fault when they keep failing,
// and checks that only make a trial wait (ADR-0014, rules 3 and 4).
var waitChecks = map[string]bool{"backend": true, "outputs": true}

func (c *Checker) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// Check evaluates every item once.
func (c *Checker) Check(ctx context.Context) []api.HealthCheck {
	var out []api.HealthCheck
	add := func(name string, ok bool, format string, a ...any) {
		out = append(out, api.HealthCheck{Name: name, OK: ok, Detail: fmt.Sprintf(format, a...)})
	}

	// 1. No failed critical units.
	var bad []string
	for _, u := range c.Cfg.Health.CriticalUnits {
		st, err := c.Systemd.UnitActive(ctx, u)
		if err != nil {
			bad = append(bad, u+"("+err.Error()+")")
		} else if st != "active" && st != "reloading" {
			bad = append(bad, u+"="+st)
		}
	}
	failed, _ := c.Systemd.FailedUnits(ctx)
	add("units", len(bad) == 0, "critical: %s; failed (any): %s", orNone(bad), orNone(failed))

	// 2. data mounted and writable.
	probe := filepath.Join(c.Cfg.Paths.DataRoot, ".health-probe")
	err := os.WriteFile(probe, []byte("ok"), 0o600)
	if err == nil {
		err = os.Remove(probe)
	}
	if err == nil && !isMountPoint(c.SysRoot, c.Cfg.Paths.DataRoot) {
		err = fmt.Errorf("%s is not a mount point", c.Cfg.Paths.DataRoot)
	}
	add("data", err == nil, "%v", errOrOK(err))

	// Agent runtime state (frames, backend reachability).
	rt, rtErr := state.LoadRuntime(c.Cfg.RuntimeStatePath())
	if rtErr == nil && c.now().Sub(rt.Updated) > stateMaxAge {
		rtErr = fmt.Errorf("agent state is stale (%s)", rt.Updated.Format(time.RFC3339))
	}
	add("agent", rtErr == nil, "%v", errOrOK(rtErr))

	// 3. Compositor running with at least one output.
	outs := telemetry.ConnectedOutputs(c.SysRoot)
	var connected []string
	for name, ok := range outs {
		if ok {
			connected = append(connected, name)
		}
	}
	sort.Strings(connected)
	// A display the device schedule put in standby may have disconnected
	// (TVs often drop the HDMI hotplug line), e.g. during a night-time update.
	// Per connector: with two cards a name can be connected on one and in
	// standby (disconnected) on the other, or in standby on both.
	var standby []string
	standbyScreens := 0
	if rtErr == nil {
		disconnected := disconnectedNames(c.SysRoot)
		for name, d := range rt.Display {
			if d.Power != state.PowerOff {
				continue
			}
			if _, known := outs[name]; !known {
				standby, standbyScreens = append(standby, name), standbyScreens+1 // its connector is gone
			} else if n := disconnected[name]; n > 0 {
				standby, standbyScreens = append(standby, name), standbyScreens+n
			}
		}
	}
	sort.Strings(standby)
	haveOutput := len(connected) > 0 || len(standby) > 0
	if b := c.Baseline; b != nil && c.Cfg.Health.RequireOutput {
		// As many screens as before the update (a TV switched off at the
		// wall since then makes the trial wait, not fail).
		n := connectedScreens(c.SysRoot) + standbyScreens
		add("outputs", n >= b.Connected, "connected: %s; in scheduled standby: %s; %d of %d before the update",
			orNone(connected), orNone(standby), n, b.Connected)
	} else if c.Cfg.Health.RequireOutput {
		add("outputs", haveOutput, "connected: %s; in scheduled standby: %s", orNone(connected), orNone(standby))
	}

	// 4. Frame rendered on every connected output. The outputs of a video
	// wall are shown by the player of its first output (ADR-0012).
	owner := session.Active(c.SysRoot, c.Cfg.DisplayConfigPath()).Owner
	var stale []string
	for _, o := range connected {
		p := o
		if ow, ok := owner[o]; ok {
			p = ow
		}
		if rt == nil || rtErr != nil {
			stale = append(stale, o)
			continue
		}
		if ost := rt.Outputs[p]; c.now().Sub(ost.LastFrame) > frameMaxAge {
			stale = append(stale, o)
		}
	}
	add("frames", len(stale) == 0, "no recent frame on: %s", orNone(stale))

	// 5. Castmill answered (any HTTP answer, a server error included). Not
	// reaching it makes a trial wait; whether the network is up is only
	// detail: a version that breaks the network must not pass this way.
	reached := false
	if rt != nil && rtErr == nil {
		seen := rt.BackendSeen
		if rt.BackendOK.After(seen) {
			seen = rt.BackendOK
		}
		if state.AnsweredWithin(rt, c.uptime().Seconds(), c.now(), backendMaxAge) {
			reached = true
			add("backend", true, "reached at %s", seen.Format(time.RFC3339))
		}
	}
	if !reached {
		_, why := NetworkDown(c.SysRoot)
		detail := "backend not reached"
		if rt != nil && rt.BackendError != "" {
			detail += ": " + rt.BackendError
		}
		add("backend", false, "%s (%s)", detail, why)
	}

	// 6. Nothing missing that the device had before the update: a graphics
	// card, or (while Castmill isn't reached) a network adapter.
	if b := c.Baseline; b != nil {
		now := MeasureBaseline(c.SysRoot)
		var missing []string
		if now.Cards < b.Cards {
			missing = append(missing, fmt.Sprintf("graphics cards %d of %d", now.Cards, b.Cards))
		}
		if !reached && now.Wired < b.Wired {
			missing = append(missing, fmt.Sprintf("wired adapters %d of %d", now.Wired, b.Wired))
		}
		if !reached && now.WiFi < b.WiFi {
			missing = append(missing, fmt.Sprintf("Wi-Fi adapters %d of %d", now.WiFi, b.WiFi))
		}
		add("hardware", len(missing) == 0, "missing since the update: %s", orNone(missing))
	}
	return out
}

// AllOK reports whether every check passed.
func AllOK(cs []api.HealthCheck) bool {
	for _, c := range cs {
		if !c.OK {
			return false
		}
	}
	return true
}

// Outcome of Run.
type Outcome struct {
	Report     api.HealthReport
	NeedReboot bool
}

// Run performs the post-boot health check. reportOnly never marks slots.
func (c *Checker) Run(ctx context.Context, reportOnly bool) (*Outcome, error) {
	if reportOnly {
		// Before anything about RAUC: the boot has settled whether or not
		// RAUC can be reached or answers. (The command has already done it,
		// before its probe of RAUC.)
		c.Settle()
	}
	if c.RAUC == nil {
		if _, err := os.Stat(c.Cfg.UpdateHoldPath()); err == nil && !reportOnly {
			// A rejection wasn't completed and RAUC is gone since: an
			// error, so systemd runs the check again until RAUC is back and
			// the slot is rejected or marked good and the updates released.
			return nil, errors.New("a slot rejection is pending and RAUC isn't available")
		}
		// No A/B updates on this platform yet (e.g. Raspberry Pi 5 until the
		// boot mechanism is decided): checks are informational only.
		rep := api.HealthReport{Checks: c.Check(ctx), Time: c.now().UTC()}
		rep.Result = result(rep.Checks)
		return &Outcome{Report: rep}, c.save(rep, reportOnly)
	}
	// Bounded (not the whole check, a trial waits much longer): an
	// unanswered request ends in an error and systemd runs the check again.
	sctx, cancel := context.WithTimeout(ctx, raucTimeout)
	st, err := c.RAUC.Status(sctx)
	cancel()
	if err != nil {
		return nil, err
	}
	booted := st.Booted()
	if booted == nil {
		return nil, fmt.Errorf("cannot determine the booted slot (BootSlot=%q)", st.BootSlot)
	}
	upd := state.LoadUpdate(filepath.Join(c.Cfg.StateDir(), "update.json"))
	trial := OnTrial(upd, booted.Bootname)
	// Booted the old slot after activating an update (the agent, which starts
	// first, may already have recorded the rollback): the other slot holds
	// the failed update and may still read "good" (bootloader fallback) until
	// it's marked bad below.
	fellBack := (upd.State == api.UpdateActivating || upd.State == api.UpdateRolledBack) &&
		upd.TargetSlot != "" && upd.TargetSlot != booted.Bootname
	rep := api.HealthReport{Slot: booted.Bootname, Version: booted.BundleVersion, Trial: trial}
	if trial || upd.TargetSlot == booted.Bootname && state.VersionKey(upd.Version) == state.VersionKey(booted.BundleVersion) {
		// The installation the slot holds, on a normal boot too: the same
		// version installed into it again (after GRUB skipped it, ADR-0015)
		// doesn't take this report for its own commit.
		rep.Attempt = upd.Attempt
	}
	onTrial := trial // on trial, or committed in this trial
	if trial && !c.guardRejected() && c.committedEarlier(booted.Bootname, upd) {
		// Committed in an earlier boot, and power was cut before the agent
		// recorded it: not a new trial (its report must stay a commit).
		c.Log.Info("trial already committed", "slot", booted.Bootname, "attempt", upd.Attempt)
		trial, rep.Trial = false, false
	}
	// A damaged grubenv is rewritten before anything asks RAUC to mark a
	// slot: RAUC can't mark any while it is (ADR-0015).
	var bootNote *api.HealthCheck
	if c.GrubenvPath != "" && !reportOnly {
		fresh, note, err := c.repairGrubenv(ctx, onTrial)
		if err != nil {
			return nil, err
		}
		if fresh != nil {
			st, booted = fresh, fresh.Booted()
		}
		bootNote = note
	}
	// grubenv as GRUB reads it at the next boot; nil when it isn't known.
	var env *grubenv.Env
	if c.GrubenvPath != "" {
		if e, err := grubenv.Read(c.GrubenvPath); err == nil {
			env = &e
		} else if reportOnly {
			bootNote = &api.HealthCheck{Name: "bootloader", OK: false,
				Detail: fmt.Sprintf("grubenv is damaged (%v); the health check rewrites it", err)}
		}
	}

	var markErr error
	if reportOnly {
		// Settled above.
	} else if !trial && c.uptime() >= settleAfter {
		// A health check that runs this late (started late, or run again by
		// systemd): this boot has settled, it isn't part of a loop.
		c.Settle()
	} else if !trial {
		if n := c.countBoot(booted.Bootname, booted.BundleVersion); n >= loopBoots {
			if out, err := c.rejectLoop(ctx, booted, n, rep); out != nil || err != nil {
				return out, err
			}
		}
	}
	if reportOnly || !trial {
		if !reportOnly {
			// Not committed is an error in the end (the checks are still
			// reported): systemd runs the check again, which retries.
			// Under the verdict lock: a slot rejected in this boot is never
			// marked good again, and a commit that died before clearing
			// its trial's notes (marked-good, the heartbeat) leaves none
			// for castmill-trial-guard to take for a hung commit.
			unlock := c.verdictLock()
			if c.guardRejected() {
				markErr = errors.New("the booted slot was rejected in this boot")
			} else if err := c.mark(ctx, "good", "booted"); err != nil {
				c.Log.Error("mark-good failed", "err", err)
				markErr = fmt.Errorf("mark-good: %w", err)
			} else {
				c.clearTrialNotes()
				c.clearLoopRejection(booted.Bootname)
			}
			unlock()
			rep.Committed = markErr == nil
			if markErr == nil {
				c.releaseUpdates() // of a rejection that wasn't completed
			}
			// The new slot never booted (bootloader fell back): make sure it
			// isn't tried again.
			// The agent runs meanwhile and may have installed another
			// version there since the state was read above: only if the
			// state still says so and the slot still holds that update.
			// RAUC also calls a slot bad whose attempts GRUB used up
			// (X_TRY=3), with X_OK still 1: GRUB's degraded boot could
			// pick it again, so grubenv decides when it's known.
			if o := st.Other(); fellBack && o != nil && o.BundleVersion == upd.Version &&
				(o.BootStatus != "bad" || env != nil && env.OK(o.Bootname) == 1) {
				if now := state.LoadUpdate(filepath.Join(c.Cfg.StateDir(), "update.json")); now.State == upd.State &&
					now.Version == upd.Version && now.TargetSlot == upd.TargetSlot {
					if err := c.mark(ctx, "bad", "other"); err != nil {
						c.Log.Warn("mark-bad other failed", "err", err)
					}
				}
			}
		}
		rep.Checks = c.Check(ctx)
		// Not in Check: a trial would take a failing "bootloader" for a
		// fault of the new version.
		if env != nil && !trial && !fellBack {
			if ch := skipped(*env, booted.Bootname); ch != nil {
				bootNote = ch
				if !reportOnly {
					c.Log.Error("GRUB skipped the slot first in ORDER", "detail", ch.Detail)
				}
			}
		}
		if bootNote != nil {
			rep.Checks = append(rep.Checks, *bootNote)
		}
		rep.Result = result(rep.Checks)
		rep.Time = c.now().UTC()
		if err := c.save(rep, reportOnly); err != nil {
			return &Outcome{Report: rep}, err
		}
		return &Outcome{Report: rep}, markErr
	}

	// Trial boot (ADR-0014): commit as soon as every check passes; roll back
	// when a check that proves a fault keeps failing for the timeout; when
	// only Castmill or the screens are in doubt, wait until the trial's
	// length (counted from boot, which a clock change can't move) and
	// decide then.
	c.Baseline = upd.Baseline
	proofFor := c.Cfg.Health.Timeout.Duration
	trialFor := time.Duration(upd.TrialSeconds) * time.Second
	if trialFor <= 0 {
		trialFor = defaultTrialFor // activated by a version without ADR-0014
	}
	interval := c.Interval
	if interval == 0 {
		interval = 10 * time.Second
	}
	c.Log.Info("trial boot: waiting for health checks", "slot", booted.Bootname, "version", booted.BundleVersion,
		"proof_timeout", proofFor, "trial", trialFor, "baseline", upd.Baseline != nil)
	// Uptime (seconds) at which each check started failing in this boot.
	failingSince := map[string]float64{}
	if c.FailingPath != "" {
		_ = config.ReadJSON(c.FailingPath, &failingSince)
	}
	// Before the first sample too: castmill-trial-guard tells a trial by the
	// heartbeat when /data stalls, and the first Check can be what stalls.
	c.heartbeat()
	for {
		rep.Checks = c.Check(ctx)
		rep.Time = c.now().UTC()
		c.heartbeat()
		if c.guardRejected() {
			// Rejected in this boot (by the guard, or by an earlier run of
			// this check whose mark-bad or reboot failed): finish the
			// rejection, don't decide again.
			c.Log.Error("slot rejected in this boot; not deciding", "slot", booted.Bootname)
			if err := c.mark(ctx, "bad", "booted"); err != nil {
				c.Log.Warn("mark-bad failed", "err", err)
			}
			rep.Result = "fail"
			return &Outcome{Report: rep, NeedReboot: true}, nil
		}
		if AllOK(rep.Checks) {
			if c.commit(ctx, &rep, booted.Bootname) {
				return &Outcome{Report: rep}, nil
			}
		}
		up := c.uptime().Seconds()
		var proven, waiting, failing []string
		changed := false
		for _, ch := range rep.Checks {
			if ch.OK {
				if _, ok := failingSince[ch.Name]; ok {
					delete(failingSince, ch.Name)
					changed = true
				}
				continue
			}
			failing = append(failing, ch.Name)
			if waitChecks[ch.Name] {
				waiting = append(waiting, ch.Name)
				continue
			}
			if _, ok := failingSince[ch.Name]; !ok {
				failingSince[ch.Name] = up
				changed = true
			}
			if time.Duration((up-failingSince[ch.Name])*float64(time.Second)) >= proofFor {
				proven = append(proven, ch.Name)
			}
		}
		if changed && c.FailingPath != "" {
			_ = config.WriteJSONAtomic(c.FailingPath, failingSince, 0o644)
		}
		if len(proven) > 0 {
			c.Log.Error("trial failed", "failing for the timeout", proven)
			break
		}
		if c.uptime() >= trialFor {
			if len(failing) == 1 && failing[0] == "outputs" {
				// Castmill reached and nothing wrong on the device: only the
				// screens weren't confirmed (off at the wall). Keep it.
				c.Log.Warn("trial ended with screens not confirmed; keeping the slot", "slot", booted.Bootname)
				if c.commit(ctx, &rep, booted.Bootname) {
					return &Outcome{Report: rep}, nil
				}
			} else if len(failing) > 0 {
				// Anything else still failing at the end: roll back
				// (ADR-0014, rule 4), also a check that never failed for
				// the whole timeout in a row.
				c.Log.Error("trial ended undecided", "failing", failing)
				break
			}
		}
		rep.Result = "pending"
		_ = c.save(rep, false)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(interval):
		}
	}
	rep.Result = "fail"
	c.Log.Error("health check failed; rejecting slot", "slot", booted.Bootname, "checks", failedNames(rep.Checks))
	unlock := c.verdictLock()
	defer unlock()
	// Final for this boot: a restarted check (mark-bad or the reboot
	// failed) mustn't commit the slot, nor the agent take a commit.
	c.rejected()
	if err := c.save(rep, false); err != nil {
		c.Log.Error("saving health report", "err", err)
	}
	if err := c.mark(ctx, "bad", "booted"); err != nil {
		return &Outcome{Report: rep}, err
	}
	return &Outcome{Report: rep, NeedReboot: true}, nil
}

// OnTrial reports whether the slot booted (its RAUC bootname) is on a trial
// boot, as update.json tells it: an update was activated into it and not
// committed yet. "installed" with its slot booted: activated, but the agent
// didn't get to record it (power was cut right then).
func OnTrial(upd state.Update, booted string) bool {
	return (upd.State == api.UpdateActivating || upd.State == api.UpdateInstalled) && upd.TargetSlot == booted
}

// defaultTrialFor is the trial length when the activating version recorded
// none.
const defaultTrialFor = 24 * time.Hour

// commit marks the booted slot good and saves the report, under the verdict
// lock; false when RAUC refused or the report couldn't be saved (retried at
// the next attempt: committing is essential).
func (c *Checker) commit(ctx context.Context, rep *api.HealthReport, slot string) bool {
	unlock := c.verdictLock()
	defer unlock()
	if c.guardRejected() {
		return false // a rejection in this boot is final
	}
	// Before RAUC is asked, and kept until the commit report is saved: from
	// here the slot may be good in the bootloader (a reset no longer falls
	// back) without anything in /data saying so. castmill-trial-guard then
	// rejects the slot instead of only rebooting.
	c.markedGood(true)
	if err := c.mark(ctx, "good", "booted"); err != nil {
		c.Log.Error("mark-good failed", "err", err)
		return false
	}
	if c.guardRejected() {
		// The guard (which doesn't wait for the lock forever) rejected the
		// slot while RAUC marked it good: its rejection wins.
		if err := c.mark(ctx, "bad", "booted"); err != nil {
			c.Log.Warn("mark-bad failed", "err", err)
		}
		return false
	}
	rep.Result, rep.Committed = "pass", true
	if c.commitSaving != nil {
		c.commitSaving()
	}
	if err := c.save(*rep, false); err != nil {
		// The agent and castmill-trial-guard learn of the commit from the
		// report: without it the trial isn't over. Retried at the next
		// attempt (marking good again is harmless).
		c.Log.Error("saving the commit report", "err", err)
		rep.Result, rep.Committed = "pending", false
		return false // marked-good stays: the slot is good in the bootloader
	}
	// Finished: the report says so now, and no trial any more for
	// castmill-trial-guard (a later stall of /data isn't one).
	c.clearTrialNotes()
	c.resetBootCount()         // a new image: earlier boots of this slot don't count
	c.clearLoopRejection(slot) // nor an earlier image's rejection
	// A trial is never rejected for a loop: a hold here is left by a
	// grubenv rewrite that was killed before it released it.
	c.releaseUpdates()
	c.Log.Info("slot committed", "slot", slot)
	return true
}

// clearTrialNotes removes what a trial leaves for castmill-trial-guard in
// /run (marked-good, the heartbeat) once the slot is committed.
func (c *Checker) clearTrialNotes() {
	if c.CommittedPath != "" {
		// First: from here the guard leaves the boot alone.
		if err := config.WriteFileAtomic(c.CommittedPath, nil, 0o644); err != nil {
			c.Log.Warn("committed note", "err", err)
		}
	}
	c.markedGood(false)
	if c.HeartbeatPath != "" {
		_ = os.Remove(c.HeartbeatPath)
	}
}

// committedEarlier: the saved report commits this slot's trial (same
// version and attempt), from an earlier boot.
func (c *Checker) committedEarlier(slot string, upd state.Update) bool {
	var r api.HealthReport
	if err := config.ReadJSON(c.Cfg.HealthReportPath(), &r); err != nil || !r.Committed {
		return false
	}
	return r.Slot == slot && state.VersionKey(r.Version) == state.VersionKey(upd.Version) &&
		(r.Attempt == 0 || r.Attempt == upd.Attempt)
}

// rejected records RejectedPath: the booted slot is rejected in this boot.
func (c *Checker) rejected() {
	if c.RejectedPath == "" {
		return
	}
	if err := config.WriteFileAtomic(c.RejectedPath, nil, 0o644); err != nil {
		c.Log.Warn("rejected note", "err", err)
	}
}

// guardRejected: the booted slot was rejected in this boot, by
// castmill-trial-guard or by this check.
func (c *Checker) guardRejected() bool {
	if c.RejectedPath == "" {
		return false
	}
	_, err := os.Stat(c.RejectedPath)
	return err == nil
}

// markedGood creates or removes MarkedGoodPath (in /run: it can't hang).
func (c *Checker) markedGood(on bool) {
	if c.MarkedGoodPath == "" {
		return
	}
	if on {
		if err := config.WriteFileAtomic(c.MarkedGoodPath, nil, 0o644); err != nil {
			c.Log.Warn("marked-good note", "err", err)
		}
		return
	}
	_ = os.Remove(c.MarkedGoodPath)
}

// verdictLock takes the verdict lock (VerdictLockPath); it returns the unlock.
func (c *Checker) verdictLock() func() {
	if c.VerdictLockPath == "" {
		return func() {}
	}
	if err := os.MkdirAll(c.VerdictLockPath, 0o755); err != nil {
		c.Log.Warn("verdict lock", "err", err)
		return func() {}
	}
	d, err := os.Open(c.VerdictLockPath)
	if err != nil {
		c.Log.Warn("verdict lock", "err", err)
		return func() {}
	}
	if err := syscall.Flock(int(d.Fd()), syscall.LOCK_EX); err != nil {
		d.Close()
		c.Log.Warn("verdict lock", "err", err)
		return func() {}
	}
	return func() { d.Close() }
}

// heartbeat tells castmill-trial-guard that the trial is being decided: the
// uptime in seconds, which the guard compares with its own.
func (c *Checker) heartbeat() {
	if c.HeartbeatPath == "" {
		return
	}
	_ = config.WriteFileAtomic(c.HeartbeatPath, []byte(fmt.Sprintf("%d\n", int64(c.uptime().Seconds()))), 0o644)
}

// mark bounds RAUC's answer: an unanswered request is an error (during a
// trial the next attempt, or systemd running the check again, retries it).
func (c *Checker) mark(ctx context.Context, state, slot string) error {
	ctx, cancel := context.WithTimeout(ctx, raucTimeout)
	defer cancel()
	return c.RAUC.Mark(ctx, state, slot)
}

func (c *Checker) save(rep api.HealthReport, reportOnly bool) error {
	path := c.Cfg.HealthReportPath()
	if reportOnly {
		path = filepath.Join(c.Cfg.Paths.RunDir, "health-periodic.json")
	}
	return config.WriteJSONAtomic(path, rep, 0o644)
}

func result(cs []api.HealthCheck) string {
	if AllOK(cs) {
		return "pass"
	}
	return "fail"
}

func failedNames(cs []api.HealthCheck) string {
	var n []string
	for _, c := range cs {
		if !c.OK {
			n = append(n, c.Name+": "+c.Detail)
		}
	}
	return strings.Join(n, "; ")
}

// NetworkDown reports whether the network is down for reasons outside the
// device: no carrier on any interface, or no default route (no DHCP lease).
func NetworkDown(root string) (bool, string) {
	ifaces, _ := filepath.Glob(filepath.Join(root, "sys/class/net/*"))
	var up []string
	for _, i := range ifaces {
		name := filepath.Base(i)
		if name == "lo" {
			continue
		}
		b, err := os.ReadFile(filepath.Join(i, "carrier"))
		if err == nil && strings.TrimSpace(string(b)) == "1" {
			up = append(up, name)
		}
	}
	if len(up) == 0 {
		return true, "no link"
	}
	if !hasDefaultRoute(root) {
		return true, "no default route (links up: " + strings.Join(up, ",") + ")"
	}
	return false, "links up: " + strings.Join(up, ",")
}

func hasDefaultRoute(root string) bool {
	if f, err := os.Open(filepath.Join(root, "proc/net/route")); err == nil {
		defer f.Close()
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			fs := strings.Fields(sc.Text())
			if len(fs) > 2 && fs[1] == "00000000" && fs[0] != "Iface" {
				return true
			}
		}
	}
	if f, err := os.Open(filepath.Join(root, "proc/net/ipv6_route")); err == nil {
		defer f.Close()
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			fs := strings.Fields(sc.Text())
			if len(fs) == 10 && fs[0] == strings.Repeat("0", 32) && fs[1] == "00" && fs[9] != "lo" {
				return true
			}
		}
	}
	return false
}

func isMountPoint(root, path string) bool {
	f, err := os.Open(filepath.Join(root, "proc/self/mountinfo"))
	if err != nil {
		return false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fs := strings.Fields(sc.Text())
		if len(fs) > 4 && fs[4] == path {
			return true
		}
	}
	return false
}

func orNone(s []string) string {
	if len(s) == 0 {
		return "none"
	}
	return strings.Join(s, ", ")
}

func errOrOK(err error) any {
	if err == nil {
		return "ok"
	}
	return err
}
