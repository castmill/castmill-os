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
	"time"

	"github.com/castmill/castmill-os/agent/internal/api"
	"github.com/castmill/castmill-os/agent/internal/config"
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
}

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
	var standby []string
	if rtErr == nil {
		for name, d := range rt.Display {
			if d.Power == state.PowerOff && !outs[name] {
				standby = append(standby, name)
			}
		}
	}
	sort.Strings(standby)
	haveOutput := len(connected) > 0 || len(standby) > 0
	if c.Cfg.Health.RequireOutput {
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
	add("frames", len(stale) == 0 && (haveOutput || !c.Cfg.Health.RequireOutput),
		"no recent frame on: %s", orNone(stale))

	// 5. Backend reached, or the network is down for reasons outside the device.
	switch {
	case rt != nil && rtErr == nil && c.now().Sub(rt.BackendOK) <= backendMaxAge:
		add("backend", true, "reached at %s", rt.BackendOK.Format(time.RFC3339))
	default:
		down, why := NetworkDown(c.SysRoot)
		detail := "backend not reached"
		if rt != nil && rt.BackendError != "" {
			detail += ": " + rt.BackendError
		}
		if down {
			add("backend", true, "network down outside the device (%s); %s", why, detail)
		} else {
			add("backend", false, "%s (network is up: %s)", detail, why)
		}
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
	out, err := c.run(ctx, reportOnly)
	if err != nil && !reportOnly && c.Systemd != nil && c.pendingRejection() != nil && c.uptime() >= giveUpAfter {
		// A rejection that can be neither completed nor given up (RAUC
		// doesn't answer or refuses): the agent runs anyway from here on,
		// for remote management. Its updater is on hold while the
		// rejection is pending.
		if _, serr := os.Stat(c.agentStoppedPath()); serr == nil {
			if serr := c.startAgent(ctx); serr != nil {
				c.Log.Error("boot loop: starting the agent", "err", serr)
			}
		}
	}
	return out, err
}

func (c *Checker) run(ctx context.Context, reportOnly bool) (*Outcome, error) {
	if reportOnly {
		// Before anything about RAUC: the boot has settled whether or not
		// RAUC can be reached or answers.
		c.settle()
	}
	if !reportOnly && c.Systemd != nil && c.pendingRejection() == nil {
		// An earlier run stopped the agent for a rejection, gave it up and
		// couldn't start the agent again.
		if _, err := os.Stat(c.agentStoppedPath()); err == nil {
			if err := c.startAgent(ctx); err != nil {
				return nil, err
			}
		}
	}
	if c.RAUC == nil {
		if !reportOnly {
			// A rejection waiting to be completed mustn't end here.
			if err := c.pendingWithoutRAUC(); err != nil {
				return nil, err
			}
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
	trial := upd.State == api.UpdateActivating && upd.TargetSlot == booted.Bootname
	// Booted the old slot after activating an update (the agent, which starts
	// first, may already have recorded the rollback): the other slot holds
	// the failed update and may still read "good" (bootloader fallback) until
	// it's marked bad below.
	fellBack := (upd.State == api.UpdateActivating || upd.State == api.UpdateRolledBack) &&
		upd.TargetSlot != "" && upd.TargetSlot != booted.Bootname
	rep := api.HealthReport{Slot: booted.Bootname, Version: booted.BundleVersion, Trial: trial}

	// A rejection that was saved but not completed (mark-bad or the reboot
	// failed): it's completed whatever the uptime.
	rejecting := false
	var clearErr, markErr error
	if p := c.pendingRejection(); p != nil && !reportOnly {
		rejecting = !trial && p.Slot == booted.Bootname && p.Version == booted.BundleVersion
		if !rejecting {
			// Completed: the device left that slot. If the file can't be
			// removed the updater stays on hold: an error in the end (not
			// during a trial, which must be committed).
			clearErr = c.clearRejection()
		}
	}
	if reportOnly {
		// Settled above.
	} else if !trial && !rejecting && c.uptime() >= settleAfter {
		// A health check that runs this late (started late, or run again by
		// systemd): this boot has settled, it isn't part of a loop.
		c.settle()
	} else if !trial {
		if n := c.countBoot(booted.Bootname, booted.BundleVersion); rejecting || n >= loopBoots {
			if other := st.Other(); !rejecting && (!usable(other) || updateTarget(upd, other)) {
				c.Log.Warn("boot loop, but the other slot can't be booted", "slot", booted.Bootname, "boots", n)
			} else if out, err := c.rejectLoop(ctx, booted, n, rep); out != nil || err != nil {
				return out, err
			}
		}
	}
	if reportOnly || !trial {
		if !reportOnly {
			// Not committed is an error in the end (the checks are still
			// reported): systemd runs the check again, which retries.
			if err := c.mark(ctx, "good", "booted"); err != nil {
				c.Log.Error("mark-good failed", "err", err)
				markErr = fmt.Errorf("mark-good: %w", err)
			}
			rep.Committed = markErr == nil
			// The new slot never booted (bootloader fell back): make sure it
			// isn't tried again.
			// The agent runs meanwhile and may have installed another
			// version there since the state was read above: only if the
			// state still says so and the slot still holds that update.
			if o := st.Other(); fellBack && o != nil && o.BootStatus != "bad" && o.BundleVersion == upd.Version {
				if now := state.LoadUpdate(filepath.Join(c.Cfg.StateDir(), "update.json")); now.State == upd.State &&
					now.Version == upd.Version && now.TargetSlot == upd.TargetSlot {
					if err := c.mark(ctx, "bad", "other"); err != nil {
						c.Log.Warn("mark-bad other failed", "err", err)
					}
				}
			}
		}
		rep.Checks = c.Check(ctx)
		rep.Result = result(rep.Checks)
		rep.Time = c.now().UTC()
		if err := c.save(rep, reportOnly); err != nil {
			return &Outcome{Report: rep}, err
		}
		return &Outcome{Report: rep}, errors.Join(markErr, clearErr)
	}

	// Trial boot: wait for all checks to pass.
	deadline := c.now().Add(c.Cfg.Health.Timeout.Duration)
	interval := c.Interval
	if interval == 0 {
		interval = 10 * time.Second
	}
	c.Log.Info("trial boot: waiting for health checks", "slot", booted.Bootname, "version", booted.BundleVersion,
		"timeout", c.Cfg.Health.Timeout.Duration)
	for {
		rep.Checks = c.Check(ctx)
		rep.Time = c.now().UTC()
		if AllOK(rep.Checks) {
			if err := c.mark(ctx, "good", "booted"); err != nil {
				// Retry: committing is essential, the next attempt may work.
				c.Log.Error("mark-good failed", "err", err)
			} else {
				rep.Result, rep.Committed = "pass", true
				c.resetBootCount() // a new image: earlier boots of this slot don't count
				c.Log.Info("slot committed", "slot", booted.Bootname)
				return &Outcome{Report: rep}, c.save(rep, false)
			}
		}
		rep.Result = "pending"
		_ = c.save(rep, false)
		if !c.now().Before(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(interval):
		}
	}
	rep.Result = "fail"
	c.Log.Error("health check failed; rejecting slot", "slot", booted.Bootname, "checks", failedNames(rep.Checks))
	if err := c.save(rep, false); err != nil {
		c.Log.Error("saving health report", "err", err)
	}
	if err := c.mark(ctx, "bad", "booted"); err != nil {
		return &Outcome{Report: rep}, err
	}
	return &Outcome{Report: rep, NeedReboot: true}, nil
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
