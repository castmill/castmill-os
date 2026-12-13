// Package updater orchestrates OS updates on the device (spec 03).
//
//	idle --(desired != booted)--> installing --ok--> installed
//	installed --(maintenance window / apply now)--> activating --reboot-->
//	   booted target, health commits  --> running (reported) --> idle
//	   bootloader fallback / mark-bad  --> rolled_back (not retried for that version)
//
// RAUC is configured with activate-installed=false: installing never changes
// the boot order, so an unexpected reboot (power cut) can't activate an update
// outside the maintenance window. Activation is an explicit mark-active.
package updater

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/castmill/castmill-os/agent/internal/api"
	"github.com/castmill/castmill-os/agent/internal/config"
	"github.com/castmill/castmill-os/agent/internal/maintenance"
	"github.com/castmill/castmill-os/agent/internal/rauc"
	"github.com/castmill/castmill-os/agent/internal/state"
)

// Rebooter reboots the device.
type Rebooter interface {
	Reboot(ctx context.Context) error
}

// Updater owns the update state. Methods are safe for concurrent use; Step
// must be called from a single goroutine.
type Updater struct {
	RAUC       rauc.Client
	Rebooter   Rebooter
	StatePath  string // /data/castmill/state/update.json
	HealthPath string // /data/log/castmill/health.json
	Log        *slog.Logger
	// Policy returns the current activation policy inputs (windows, tz, time
	// trust); ActivatePolicy/InstalledAt are filled in by the updater.
	Policy      func() maintenance.Policy
	InstallOpts func() rauc.InstallOptions
	// BeforeInstall runs before each installation starts (the agent makes
	// RAUC pick up changed proxy settings there). An error postpones the
	// installation to the next step.
	BeforeInstall func(context.Context) error
	// Hold reports whether installations must wait (the health check is
	// rejecting the booted slot and needs the other one untouched). It also
	// keeps the health check from deciding until release is called, once
	// the installation shows in the saved state.
	Hold func() (held bool, release func())
	// Reachable reports whether Castmill answered recently: an update is
	// activated only then (ADR-0014, rule 1). Nil: always.
	Reachable func() bool
	// Baseline measures what the device has, recorded just before an
	// activation for the new version's trial (ADR-0014, rule 2). Nil: none.
	Baseline func() state.Baseline
	// RejectedPath exists once castmill-trial-guard started rejecting the
	// booted slot: a commit report saved after it (by a health check that
	// hung saving it) doesn't count. Empty: none.
	RejectedPath string
	// BootID returns the kernel's boot ID, recorded with an activation so a
	// restart in the same boot is told from a fallback. Nil: not told apart.
	BootID func() string
	// OnChange is called after every state change (to report to the backend).
	OnChange func(api.UpdateStatus)
	Now      func() time.Time

	mu sync.Mutex
	// loaded: the state was read; resumed: Resume has finished.
	loaded, resumed bool
	st              state.Update
	desired         *api.Desired
	progress        int
	// Back-off after failed installs.
	nextAttempt time.Time
	backoff     time.Duration
}

func (u *Updater) now() time.Time {
	if u.Now != nil {
		return u.Now()
	}
	return time.Now()
}

// raucTimeout bounds RAUC's status answers (not an installation or the
// activation, which mustn't be given up on): an unanswered
// request is an error, tried again by the next step.
const raucTimeout = 30 * time.Second

// Resume loads the persisted state after a (re)boot and resolves the outcome
// of an activation. Call once at start-up; if RAUC doesn't answer then, Step
// calls it again until it does, and installs nothing before that.
func (u *Updater) Resume(ctx context.Context) error {
	u.mu.Lock()
	if !u.loaded {
		u.loaded = true
		u.st = state.LoadUpdate(u.StatePath)
		// State saved before the list existed. A failed trial waiting for
		// its retry (ADR-0014, rule 5) has a retry time instead.
		if k := state.VersionKey(u.st.Version); u.st.State == api.UpdateRolledBack &&
			!slices.Contains(u.st.Rejected, k) && u.st.Failures[k] == 0 {
			u.st.Rejected = append(u.st.Rejected, k)
		}
	}
	u.mu.Unlock()

	sctx, cancel := context.WithTimeout(ctx, raucTimeout)
	st, err := u.RAUC.Status(sctx)
	cancel()
	if err != nil {
		return err
	}
	booted := st.Booted()
	if booted == nil {
		return errors.New("no booted slot")
	}
	switch u.get().State {
	case api.UpdateInstalling:
		// Interrupted (power cut / agent restart): the inactive slot is
		// incomplete. Start again from idle.
		u.set(func(s *state.Update) { s.State, s.LastError = api.UpdateIdle, "installation interrupted" })
	case api.UpdateInstalled:
		if booted.Bootname == u.get().TargetSlot {
			// Activated without it being recorded (power was cut right
			// then): it's on trial, the health check treats it the same.
			u.set(func(s *state.Update) { s.State, s.ActivatedAt = api.UpdateActivating, u.now().UTC() })
			u.RefreshCommit(booted.Bootname)
		} else if u.activatedThisBoot(u.get()) {
			u.abandonActivation(ctx)
		} else if reason, failed := u.trialFailure(u.get()); failed {
			// Activated without it being recorded, and its trial failed (the
			// health check or castmill-trial-guard rejected it).
			u.failTrial(reason)
		} else if cur := u.get(); cur.ActivationIntent != 0 && cur.ActivationIntent == cur.Attempt {
			// Activation was started (saved before RAUC switched slots), and
			// the previous version runs: the trial failed before anything
			// recorded it (or power was cut before the switch: one retry).
			u.failTrial("new version failed to boot (bootloader fallback)")
		} else if o := st.Other(); o == nil || !sameVersion(o.BundleVersion, u.get().Version) {
			u.set(func(s *state.Update) { s.State = api.UpdateIdle })
		}
	case api.UpdateActivating:
		cur := u.get()
		if booted.Bootname == cur.TargetSlot {
			var rep api.HealthReport
			if err := config.ReadJSON(u.HealthPath, &rep); err == nil && rep.Committed && reportOf(rep, cur, true) && !u.guardRejected() {
				u.set(committed)
			}
			// Otherwise the health check is still running; WaitCommit picks it up.
		} else if u.activatedThisBoot(cur) {
			// The reboot into it didn't happen (it failed, or the agent
			// restarted first): nothing was tried.
			u.abandonActivation(ctx)
		} else {
			reason, failed := u.trialFailure(cur)
			if !failed {
				reason = "new version failed to boot (bootloader fallback)"
			}
			u.failTrial(reason)
		}
	case api.UpdateRunning, api.UpdateIdle:
		// The update was committed, and the old slot runs now.
		cur := u.get()
		o := st.Other()
		if !cur.ActivatedAt.IsZero() && o != nil && o.Bootname == cur.TargetSlot && booted.Bootname != cur.TargetSlot &&
			sameVersion(o.BundleVersion, cur.Version) {
			if o.BootStatus == "bad" && u.loopRejected(cur.TargetSlot, cur.Version) {
				// The health check's boot-loop guard rejected its slot:
				// don't install that version again either.
				u.rollBack("rejected after it was committed (boot loop)")
			} else if notice := skipNotice(cur, booted); cur.LastError != notice {
				// GRUB skipped the slot (its attempts used up by power
				// cuts or a crash early in boot, its kernel not loaded, or
				// a damaged grubenv). RAUC calls it bad then too, but that
				// is no rejection (ADR-0015): the version is kept, and
				// installed again while Castmill targets it.
				u.set(func(s *state.Update) { s.LastError = notice })
				u.Log.Error("the committed slot didn't start; running the other one", "version", cur.Version,
					"slot", cur.TargetSlot, "running", booted.BundleVersion)
			}
		} else if booted.Bootname == cur.TargetSlot && cur.LastError != "" && strings.HasPrefix(cur.LastError, skipPrefix(cur)) {
			// It starts again.
			u.set(func(s *state.Update) { s.LastError = "" })
		}
	}
	u.mu.Lock()
	u.resumed = true
	u.mu.Unlock()
	return nil
}

func (u *Updater) bootID() string {
	if u.BootID == nil {
		return ""
	}
	return u.BootID()
}

// activatedThisBoot: the activation of the current attempt started in this
// boot, so the previous version still runs because the reboot hasn't
// happened, not because the trial fell back.
func (u *Updater) activatedThisBoot(cur state.Update) bool {
	id := u.bootID()
	return id != "" && cur.ActivationBoot == id && cur.ActivationIntent != 0 && cur.ActivationIntent == cur.Attempt
}

// abandonActivation undoes an activation interrupted in its own boot: the
// update is installed again, to be activated later. The new slot is disarmed
// when RAUC lets it; otherwise it stays armed, with the state "installed"
// that the next boot into it treats as a trial (never as a committed
// version), and the intent kept so a fallback from it still counts.
func (u *Updater) abandonActivation(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, raucTimeout)
	defer cancel()
	err := u.RAUC.Mark(ctx, "active", "booted")
	u.set(func(s *state.Update) {
		s.State, s.ActivatedAt = api.UpdateInstalled, time.Time{}
		if err == nil {
			s.ActivationIntent, s.ActivationBoot = 0, ""
		} else {
			s.LastError = "activation interrupted, the new slot stays armed: " + err.Error()
		}
	})
	if err != nil {
		u.Log.Warn("activation interrupted; the new slot stays armed", "err", err)
		return
	}
	u.Log.Info("activation interrupted before the reboot; activating again later")
}

// maxTrial bounds a trial's length, below castmill-trial-guard's 36 hours.
const maxTrial = 30 * time.Hour

// failTrial records a failed trial (ADR-0014, rule 5): the version is
// installed again from the next maintenance window on, and rejected at its
// third failure.
func (u *Updater) failTrial(reason string) {
	v := u.get().Version
	retry := u.nextRetry() // zero on an untrusted clock: computed in Step
	var rejected bool
	u.set(func(s *state.Update) { rejected = s.Fail(reason, retry) })
	if rejected {
		u.Log.Error("update rolled back for the last time; version rejected", "version", v, "reason", reason)
	} else {
		u.Log.Error("update rolled back; trying it again later", "version", v, "reason", reason, "retry_after", retry)
	}
}

// nextRetry is the start of the next maintenance window (24 hours without
// one); zero while the clock isn't trusted.
func (u *Updater) nextRetry() time.Time {
	p := maintenance.Policy{}
	if u.Policy != nil {
		p = u.Policy()
	}
	if !p.TimeTrusted {
		return time.Time{}
	}
	retry := maintenance.NextStart(p.Windows, p.Location, u.now())
	if retry.IsZero() {
		retry = u.now().Add(24 * time.Hour)
	}
	return retry.UTC()
}

// trialFailure tells whether the trial of the update cur was rejected by the
// health check or castmill-trial-guard, and why. Both name the attempt they
// are about (ADR-0014); a report or note of another attempt doesn't count.
// The guard's note is consumed.
func (u *Updater) trialFailure(cur state.Update) (string, bool) {
	reason, failed := "", false
	var rep api.HealthReport
	if err := config.ReadJSON(u.HealthPath, &rep); err == nil && rep.Result == "fail" && reportOf(rep, cur, false) {
		reason, failed = "health check failed: "+summarize(rep.Checks), true
	}
	guard := filepath.Join(filepath.Dir(u.StatePath), "trial-guard")
	if fi, err := os.Lstat(guard); err == nil && fi.Mode().IsRegular() {
		if b, err := os.ReadFile(guard); err == nil {
			// "attempt N" on the first line, the reason on the second.
			attempt, why, _ := strings.Cut(string(b), "\n")
			if cur.Attempt != 0 && strings.TrimSpace(attempt) == fmt.Sprintf("attempt %d", cur.Attempt) {
				reason, failed = "trial guard: "+strings.TrimSpace(why), true
			}
		}
	}
	_ = os.Remove(guard)
	return reason, failed
}

// loopRejected: the health check's boot-loop guard rejected version in
// slot (its record, or the count of a release that wrote none).
func (u *Updater) loopRejected(slot, version string) bool {
	return state.LoopRejected(filepath.Dir(u.StatePath), slot, version)
}

// skipNotice is the last error while the committed slot doesn't start and
// the other one runs; skipPrefix starts it.
func skipNotice(cur state.Update, booted *rauc.Slot) string {
	return fmt.Sprintf("%s; running %s (slot %s)", skipPrefix(cur), booted.BundleVersion, booted.Bootname)
}

func skipPrefix(cur state.Update) string {
	return fmt.Sprintf("%s (slot %s) didn't start", cur.Version, cur.TargetSlot)
}

// sameVersion compares versions as Castmill and RAUC write them, with or
// without a leading "v".
func sameVersion(a, b string) bool {
	return strings.TrimPrefix(a, "v") == strings.TrimPrefix(b, "v")
}

// reportOf tells whether a health report is about the trial of cur: its
// slot, its version and its attempt. A commit from a release that doesn't
// number attempts (attempt 0) is taken by slot and version, so a downgrade
// to one doesn't stay "activating"; a failure isn't.
func reportOf(rep api.HealthReport, cur state.Update, commit bool) bool {
	if rep.Slot != cur.TargetSlot || !sameVersion(rep.Version, cur.Version) {
		return false
	}
	if rep.Attempt == 0 {
		return commit
	}
	return rep.Attempt == cur.Attempt
}

// rollBack records that the current version rolled back: it's never
// installed again automatically, even after other versions were tried.
func (u *Updater) rollBack(reason string) {
	v := u.get().Version
	u.set(func(s *state.Update) { s.Reject(reason) })
	u.Log.Error("update rolled back", "version", v, "reason", reason)
}

// RefreshCommit checks whether a pending trial boot has been committed by
// castmill-health since Resume.
func (u *Updater) RefreshCommit(bootedSlot string) {
	cur := u.get()
	if cur.State != api.UpdateActivating || cur.TargetSlot != bootedSlot {
		return
	}
	var rep api.HealthReport
	if err := config.ReadJSON(u.HealthPath, &rep); err == nil && rep.Committed && rep.Slot == bootedSlot && reportOf(rep, cur, true) &&
		!u.guardRejected() {
		u.set(committed)
	}
}

// guardRejected: castmill-trial-guard is rejecting the booted slot (its
// rejection wins over a commit report saved late).
func (u *Updater) guardRejected() bool {
	if u.RejectedPath == "" {
		return false
	}
	_, err := os.Stat(u.RejectedPath)
	return err == nil
}

// committed records a committed trial; its version's failed trials no
// longer count (ADR-0014, rule 5).
func committed(s *state.Update) {
	s.State, s.LastError, s.Reported = api.UpdateRunning, "", false
	delete(s.Failures, state.VersionKey(s.Version))
	delete(s.Retry, state.VersionKey(s.Version))
}

// SetDesired records the backend's desired version.
func (u *Updater) SetDesired(d *api.Desired) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.desired = d
}

// ForceActivate marks the installed update for immediate activation.
func (u *Updater) ForceActivate() error {
	if u.get().State != api.UpdateInstalled {
		return errors.New("no installed update waiting for activation")
	}
	u.set(func(s *state.Update) { s.ActivatePolicy = api.ActivateNow })
	return nil
}

// Status is the wire representation.
func (u *Updater) Status() api.UpdateStatus {
	u.mu.Lock()
	defer u.mu.Unlock()
	return api.UpdateStatus{State: u.st.State, Version: u.st.Version, Progress: u.progress,
		LastError: u.st.LastError, Updated: u.now().UTC()}
}

// MarkReported acknowledges that a final outcome reached the backend; the
// state machine then returns to idle.
func (u *Updater) MarkReported() {
	cur := u.get()
	if cur.State == api.UpdateRunning {
		u.set(func(s *state.Update) { s.Reported = true; s.State = api.UpdateIdle })
	} else if cur.State == api.UpdateRolledBack && !cur.Reported {
		u.set(func(s *state.Update) { s.Reported = true })
	}
}

func (u *Updater) get() state.Update {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.st
}

func (u *Updater) set(f func(*state.Update)) {
	u.mu.Lock()
	f(&u.st)
	s := u.st
	u.mu.Unlock()
	if err := state.SaveUpdate(u.StatePath, s); err != nil {
		u.Log.Error("saving update state", "err", err)
	}
	if u.OnChange != nil {
		u.OnChange(u.Status())
	}
}

// begin saves that target is being installed, unless installations are on
// hold (nil error, false) or the state can't be saved: the health check
// relies on reading it before it rejects the booted slot.
func (u *Updater) begin(st state.Update) (bool, error) {
	if u.Hold != nil {
		held, release := u.Hold()
		defer release()
		if held {
			return false, nil
		}
	}
	if err := state.SaveUpdate(u.StatePath, st); err != nil {
		return false, fmt.Errorf("saving update state: %w", err)
	}
	u.mu.Lock()
	u.st, u.progress = st, 0
	u.mu.Unlock()
	if u.OnChange != nil {
		u.OnChange(u.Status())
	}
	return true, nil
}

// Step performs at most one action (install or activate). It blocks while
// installing.
func (u *Updater) Step(ctx context.Context) error {
	u.mu.Lock()
	resumed := u.resumed
	u.mu.Unlock()
	if !resumed {
		// RAUC didn't answer at start-up: the outcome of the last update
		// (a rollback, a rejected version) isn't known yet.
		if err := u.Resume(ctx); err != nil {
			return err
		}
	}
	u.mu.Lock()
	d := u.desired
	u.mu.Unlock()
	cur := u.get()

	switch cur.State {
	case api.UpdateActivating:
		// The health check of this boot may have committed the trial since
		// Resume (it starts after the agent).
		sctx, cancel := context.WithTimeout(ctx, raucTimeout)
		st, err := u.RAUC.Status(sctx)
		cancel()
		if err == nil {
			if b := st.Booted(); b != nil {
				if b.Bootname != cur.TargetSlot && u.activatedThisBoot(cur) {
					return u.rebootAgain(ctx, cur)
				}
				u.RefreshCommit(b.Bootname)
			}
		}
		return nil // waiting for the reboot / health check / report
	case api.UpdateRunning:
		// Committed: a newer desired version is installed as from idle.
	case api.UpdateInstalled:
		if d != nil && d.Version == "" {
			// Castmill no longer targets any version (ADR-0010: "no
			// update"): the installed one isn't activated.
			u.cancelInstalled(ctx)
			return nil
		}
		if d == nil || d.Version == cur.Version {
			return u.maybeActivate(ctx)
		}
		if cur.ActivationIntent != 0 {
			// Its activation started and the slot may still be armed (the
			// disarm failed): installing another version over it could
			// leave that slot to boot outside any trial. Disarm first.
			u.abandonActivation(ctx)
			if u.get().ActivationIntent != 0 {
				return nil
			}
		}
		// Superseded before activation: the desired version is installed
		// over it below. Until that starts the state stays, so the slot
		// still counts as holding an untried update.
	}

	if d == nil || d.Version == "" || d.Pinned {
		return nil
	}
	sctx, cancel := context.WithTimeout(ctx, raucTimeout)
	st, err := u.RAUC.Status(sctx)
	cancel()
	if err != nil {
		return err
	}
	booted, other := st.Booted(), st.Other()
	if booted == nil || other == nil {
		return errors.New("A/B slots not found")
	}
	if sameVersion(d.Version, booted.BundleVersion) {
		return nil
	}
	if booted.BootStatus == "bad" {
		// Rejected by the health check and still running (the reboot didn't
		// happen, or mark-bad was cut short): the other slot is the one
		// that boots next. The health check marks this one good again if
		// it's kept.
		return nil
	}
	if slices.Contains(cur.Rejected, state.VersionKey(d.Version)) {
		return nil // rolled back before; the backend must offer a different version
	}
	if retry, failed := cur.Retry[state.VersionKey(d.Version)]; failed {
		// Its trial failed: tried again from the next window, "Update now"
		// too, whatever was tried since. The time is computed on a trusted
		// clock: if it wasn't when the trial failed, or it is more than 8
		// days ahead (a wrong clock), it's computed now.
		now := u.now()
		if u.nextRetry().IsZero() {
			return nil // clock not trusted yet: it may be far ahead
		}
		if retry.IsZero() || retry.Sub(now) > 8*24*time.Hour {
			retry = u.nextRetry()
			u.set(func(s *state.Update) { s.Retry[state.VersionKey(d.Version)] = retry })
		}
		if now.Before(retry) {
			return nil
		}
	}
	if d.BundleURL == "" {
		return errors.New("desired version without bundle URL")
	}
	u.mu.Lock()
	wait := u.now().Before(u.nextAttempt)
	u.mu.Unlock()
	if wait {
		return nil
	}
	err = u.install(ctx, d, booted.BundleVersion, other.Bootname)
	u.mu.Lock()
	if err != nil {
		u.backoff = min(max(2*u.backoff, time.Minute), time.Hour)
		u.nextAttempt = u.now().Add(u.backoff)
	} else {
		u.backoff, u.nextAttempt = 0, time.Time{}
	}
	u.mu.Unlock()
	return err
}

func (u *Updater) install(ctx context.Context, d *api.Desired, from, target string) error {
	if ok, err := u.begin(state.Update{State: api.UpdateInstalling, Version: d.Version, BundleURL: d.BundleURL,
		ActivatePolicy: d.ActivatePolicy, Security: d.Security, TargetSlot: target, FromVersion: from,
		Rejected: u.get().Rejected, Failures: u.get().Failures, Retry: u.get().Retry,
		Attempt: u.get().Attempt + 1}); !ok {
		return err
	}
	u.Log.Info("installing update", "version", d.Version, "url", d.BundleURL, "slot", target)
	if u.BeforeInstall != nil {
		if err := u.BeforeInstall(ctx); err != nil {
			// "failed", not "idle": the target slot may still hold an
			// update that was installed and not tried yet, and must stay
			// protected (the boot-loop guard never falls back to it). Step
			// retries a failed installation after the back-off.
			u.set(func(s *state.Update) { s.State, s.LastError = api.UpdateFailed, "before installing: "+err.Error() })
			return err
		}
	}
	var opts rauc.InstallOptions
	if u.InstallOpts != nil {
		opts = u.InstallOpts()
	}
	lastReport := time.Time{}
	err := u.RAUC.Install(ctx, d.BundleURL, opts, func(p rauc.Progress) {
		u.mu.Lock()
		u.progress = p.Percent
		u.mu.Unlock()
		if u.OnChange != nil && time.Since(lastReport) > 10*time.Second {
			lastReport = time.Now()
			u.OnChange(u.Status())
		}
	})
	if err != nil {
		u.set(func(s *state.Update) { s.State, s.LastError = api.UpdateFailed, err.Error() })
		return fmt.Errorf("install %s: %w", d.Version, err)
	}
	u.mu.Lock()
	u.progress = 100
	u.mu.Unlock()
	u.set(func(s *state.Update) { s.State, s.InstalledAt, s.LastError = api.UpdateInstalled, u.now().UTC(), "" })
	u.Log.Info("update installed; waiting for activation", "version", d.Version)
	return nil
}

func (u *Updater) maybeActivate(ctx context.Context) error {
	cur := u.get()
	p := maintenance.Policy{}
	if u.Policy != nil {
		p = u.Policy()
	}
	p.ActivatePolicy, p.InstalledAt = cur.ActivatePolicy, cur.InstalledAt
	dec := maintenance.ShouldActivate(p, u.now())
	if !dec.Activate {
		return nil
	}
	if u.Rebooter == nil {
		return errors.New("cannot activate: reboot not available")
	}
	if u.Reachable != nil && !u.Reachable() {
		// The new version is judged partly by reaching Castmill: start its
		// trial only when the current one does (ADR-0014, rule 1).
		u.Log.Info("not activating while Castmill isn't reached", "version", cur.Version)
		return nil
	}
	// What the device has, and how long the trial may wait: the first
	// window at least 12 hours from now, or 24 hours (ADR-0014, rule 4).
	// At most 30 hours: castmill-trial-guard ends any trial at 36 hours of
	// uptime, and the health check must decide before it does.
	trialFor := 24 * time.Hour
	if next := maintenance.NextStart(p.Windows, p.Location, u.now().Add(12*time.Hour)); !next.IsZero() {
		trialFor = min(next.Sub(u.now()), maxTrial)
	}
	var base *state.Baseline
	if u.Baseline != nil {
		b := u.Baseline()
		base = &b
	}
	if armed, err := u.arm(ctx, base, trialFor, dec.Reason); !armed || err != nil {
		return err
	}
	rctx, cancel := context.WithTimeout(ctx, rebootTimeout)
	defer cancel()
	return u.Rebooter.Reboot(rctx)
}

// arm saves the trial's settings and makes RAUC boot the new slot next. It
// does nothing while updates are held: the health check holds them while it
// rejects the booted slot or rewrites grubenv, and mustn't see the boot
// order switch to an update meanwhile. (Undoing an activation doesn't wait:
// on a block grub-editenv can't read it writes nothing, and the rewrite
// puts the booted slot first as the undo does.) The hold is released
// before the reboot.
func (u *Updater) arm(ctx context.Context, base *state.Baseline, trialFor time.Duration, reason string) (bool, error) {
	if u.Hold != nil {
		held, release := u.Hold()
		defer release()
		if held {
			return false, nil
		}
	}
	// Saved before the activation: the new slot's trial needs them.
	next := u.get()
	next.Baseline, next.TrialSeconds = base, int64(trialFor/time.Second)
	next.ActivationIntent = next.Attempt
	next.ActivationBoot = u.bootID()
	if err := state.SaveUpdate(u.StatePath, next); err != nil {
		return false, fmt.Errorf("saving the trial's baseline: %w", err)
	}
	u.mu.Lock()
	u.st = next
	u.mu.Unlock()
	u.Log.Info("activating update", "version", next.Version, "reason", reason, "trial", trialFor)
	// No deadline: if RAUC switched slots but the answer was given up on,
	// the state would say "installed" with the new slot about to boot.
	if err := u.RAUC.Mark(ctx, "active", "other"); err != nil {
		// An error doesn't prove nothing was switched (the reply may have
		// been lost): disarm. Only a confirmed disarm clears the intent, so
		// a later boot of the old slot isn't taken for a fallback.
		u.abandonActivation(ctx)
		u.set(func(s *state.Update) { s.LastError = "activation failed: " + err.Error() })
		return false, err
	}
	u.set(func(s *state.Update) { s.State, s.ActivatedAt = api.UpdateActivating, u.now().UTC() })
	return true, nil
}

// rebootTimeout bounds a reboot request; activationGiveUp is how long an
// activation whose reboot doesn't happen is retried before it is undone
// (activated again in a later window).
const (
	rebootTimeout    = 30 * time.Second
	activationGiveUp = 10 * time.Minute
)

// rebootAgain retries the reboot of an activation whose reboot didn't
// happen, and undoes the activation when that keeps failing.
func (u *Updater) rebootAgain(ctx context.Context, cur state.Update) error {
	if u.Rebooter == nil || u.now().Sub(cur.ActivatedAt) > activationGiveUp {
		u.Log.Warn("the reboot into the new version didn't happen; undoing the activation")
		u.abandonActivation(ctx)
		return nil
	}
	rctx, cancel := context.WithTimeout(ctx, rebootTimeout)
	defer cancel()
	return u.Rebooter.Reboot(rctx)
}

// cancelInstalled drops an installed update that was never tried: the state
// goes back to idle. Its slot is marked bad first (and disarmed if it may
// still be armed): idle no longer protects it, and a fallback into it (the
// boot-loop guard) would take an untried image as good. If RAUC refuses,
// it stays "installed" (the next boot into it is a trial) and is tried
// again later.
func (u *Updater) cancelInstalled(ctx context.Context) {
	if u.Hold != nil {
		// As for an installation: the health check's boot-loop guard reads
		// the other slot and then this state, and mustn't see them change
		// in between (it would reject the running slot too).
		held, release := u.Hold()
		defer release()
		if held {
			return
		}
	}
	cur := u.get()
	mark := func(state, slot string) error {
		mctx, cancel := context.WithTimeout(ctx, raucTimeout)
		defer cancel()
		return u.RAUC.Mark(mctx, state, slot)
	}
	if cur.ActivationIntent != 0 {
		if err := mark("active", "booted"); err != nil {
			u.Log.Warn("cancelling the installed update: the new slot stays armed", "err", err)
			return
		}
	}
	if err := mark("bad", "other"); err != nil {
		u.Log.Warn("cancelling the installed update: its slot can't be marked bad", "err", err)
		return
	}
	u.set(func(s *state.Update) {
		s.State, s.ActivationIntent, s.ActivationBoot = api.UpdateIdle, 0, ""
		s.LastError = "cancelled: Castmill no longer targets " + s.Version
	})
	u.Log.Info("installed update cancelled", "version", cur.Version)
}

func summarize(cs []api.HealthCheck) string {
	out := ""
	for _, c := range cs {
		if !c.OK {
			if out != "" {
				out += "; "
			}
			out += c.Name + ": " + c.Detail
		}
	}
	return out
}
