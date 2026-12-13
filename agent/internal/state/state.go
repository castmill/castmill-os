// Package state holds the state the agent shares with other processes.
//
//   - Runtime (tmpfs, /run/castmill-agent/state.json): rewritten every few
//     seconds; read by castmill-health and "castmill-agent status".
//   - Update (persistent, /data/castmill/state/update.json): survives reboots
//     so the agent knows it is waiting for activation or verifying a new slot.
package state

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/castmill/castmill-os/agent/internal/api"
	"github.com/castmill/castmill-os/agent/internal/config"
)

// OutputState is the player's view of one output.
type OutputState struct {
	Connected bool      `json:"connected"`
	LastFrame time.Time `json:"last_frame,omitzero"`
	Player    bool      `json:"player"` // a player instance is attached
	// GPU is what the output's player reported about GPU acceleration.
	GPU *GPUState `json:"gpu,omitempty"`
}

// Rendering modes in GPUState.
const (
	RenderingHardware = "hardware"
	RenderingSoftware = "software"
)

// GPUState is a player's GPU acceleration, as Chromium sees it.
type GPUState struct {
	// Rendering is "hardware" when Chromium composites on the GPU,
	// "software" when it fell back to the CPU.
	Rendering string `json:"rendering"`
	// Renderer is the GL renderer, e.g. "Mesa Intel(R) Graphics (ADL-N)".
	Renderer string `json:"renderer,omitempty"`
	// VideoDecode lists the codecs decoded in hardware, e.g. ["H.264", "HEVC"].
	VideoDecode []string `json:"video_decode"`
	// Features is Chromium's feature status (chrome://gpu), e.g.
	// "gpu_compositing": "enabled".
	Features map[string]string `json:"features,omitempty"`
}

// Display power states.
const (
	PowerOn  = "on"
	PowerOff = "off"
)

// DisplayState is the display power the device schedule set on one output.
type DisplayState struct {
	Power   string    `json:"power"`            // PowerOn or PowerOff
	Since   time.Time `json:"since,omitzero"`   // scheduled change
	Method  string    `json:"method,omitempty"` // "cec", "ddc", "none"
	Error   string    `json:"error,omitempty"`
	RetryAt time.Time `json:"-"`
}

// Runtime is published by the running agent.
type Runtime struct {
	Updated      time.Time `json:"updated"`
	AgentVersion string    `json:"agent_version"`
	DeviceName   string    `json:"device_name"`
	BackendURL   string    `json:"backend_url"`
	BackendOK    time.Time `json:"backend_ok,omitzero"` // last time the backend answered
	// BackendSeen is the last time the backend sent any HTTP answer over a
	// verified TLS connection, a server error included: the device reached
	// Castmill, whatever state Castmill was in (ADR-0014).
	BackendSeen time.Time `json:"backend_seen,omitzero"`
	// BackendSeenUptime is BackendSeen as seconds since boot: how long ago
	// Castmill answered, which a clock correction can't change (this state
	// lives in /run, one boot). 0: unknown (judged by the wall clock).
	BackendSeenUptime float64                `json:"backend_seen_uptime,omitempty"`
	BackendError      string                 `json:"backend_error,omitempty"`
	TimeTrusted       bool                   `json:"time_trusted"`
	Outputs           map[string]OutputState `json:"outputs,omitempty"`
	// Display is the scheduled display power per output (device schedule).
	Display map[string]DisplayState `json:"display,omitempty"`
	Update  api.UpdateStatus        `json:"update"`
}

// Update is the persistent update bookkeeping.
type Update struct {
	State          string    `json:"state"`
	Version        string    `json:"version,omitempty"`
	BundleURL      string    `json:"bundle_url,omitempty"`
	ActivatePolicy string    `json:"activate_policy,omitempty"`
	Security       bool      `json:"security,omitempty"`
	InstalledAt    time.Time `json:"installed_at,omitzero"`
	TargetSlot     string    `json:"target_slot,omitempty"` // bootname written by the install
	FromVersion    string    `json:"from_version,omitempty"`
	ActivatedAt    time.Time `json:"activated_at,omitzero"`
	LastError      string    `json:"last_error,omitempty"`
	// Reported is set once the final outcome (running / rolled back) has been
	// acknowledged by the backend.
	Reported bool `json:"reported,omitempty"`
	// Rejected lists the versions that rolled back (oldest first), so they
	// aren't installed again whatever was tried since.
	Rejected []string `json:"rejected,omitempty"`
	// Failures counts the failed trials per version; the third rejects it
	// (ADR-0014, rule 5). Retry: a version that failed is installed again
	// no earlier than this; zero until the clock is trusted to compute it.
	Failures map[string]int       `json:"failures,omitempty"`
	Retry    map[string]time.Time `json:"retry,omitempty"`
	// Baseline is what the device had just before the activation, and
	// TrialSeconds how long its trial may wait for Castmill or the screens,
	// counted from boot (ADR-0014, rules 2 and 4); both written by the
	// version that activates.
	Baseline     *Baseline `json:"baseline,omitempty"`
	TrialSeconds int64     `json:"trial_seconds,omitempty"`
	// Attempt numbers the installations; the health check's report and the
	// trial guard's note carry it, so an outcome is matched to its trial
	// without trusting the clock or the slot alone.
	Attempt int `json:"attempt,omitempty"`
	// ActivationIntent is the attempt whose activation was started: saved
	// before RAUC switches slots, so a trial whose start wasn't recorded is
	// still known after a power cut.
	ActivationIntent int `json:"activation_intent,omitempty"`
	// ActivationBoot is the kernel's boot ID when the activation started:
	// an agent restart in that boot (the previous version still running)
	// isn't mistaken for a trial that fell back.
	ActivationBoot string `json:"activation_boot,omitempty"`
}

// AnsweredWithin reports whether Castmill answered (any answer) within max
// before now, measured in uptime (up, seconds since boot) when the answer's
// uptime is known, so a clock correction can't stretch it; otherwise by the
// wall clock, never counting an answer from the future.
func AnsweredWithin(rt *Runtime, up float64, now time.Time, max time.Duration) bool {
	if rt == nil {
		return false
	}
	if rt.BackendSeenUptime > 0 {
		age := up - rt.BackendSeenUptime
		return up > 0 && age >= 0 && age <= max.Seconds()
	}
	seen := rt.BackendSeen
	if rt.BackendOK.After(seen) {
		seen = rt.BackendOK
	}
	age := now.Sub(seen)
	return !seen.IsZero() && age >= 0 && age <= max
}

// Baseline is what the running version had just before it activated an
// update: the new version is judged against it (ADR-0014).
type Baseline struct {
	Wired     int `json:"wired"`      // wired network adapters
	WiFi      int `json:"wifi"`       // Wi-Fi adapters
	WiredLink int `json:"wired_link"` // of them, with a link
	WiFiLink  int `json:"wifi_link"`
	Cards     int `json:"cards"`     // graphics cards with screen connectors
	Connected int `json:"connected"` // connected screens
}

// maxFailures is the number of failed trials that rejects a version.
const maxFailures = 3

// Fail records a failed trial of the current version (ADR-0014, rule 5): it
// is retried no earlier than retryAfter (zero: computed once the clock is
// trusted), and rejected for good at the third failure. It reports whether
// the version was rejected.
func (u *Update) Fail(reason string, retryAfter time.Time) (rejected bool) {
	if u.Failures == nil {
		u.Failures = map[string]int{}
	}
	k := VersionKey(u.Version)
	u.Failures[k]++
	if u.Failures[k] >= maxFailures {
		u.Reject(fmt.Sprintf("%s (failed trial %d of %d)", reason, u.Failures[k], maxFailures))
		delete(u.Retry, k)
		return true
	}
	u.State, u.LastError, u.Reported = api.UpdateRolledBack, fmt.Sprintf("%s (failed trial %d of %d; tried again later)",
		reason, u.Failures[k], maxFailures), false
	if u.Retry == nil {
		u.Retry = map[string]time.Time{}
	}
	u.Retry[k] = retryAfter
	return false
}

// maxRejected bounds the rejected versions kept; the backend offers newer
// ones anyway.
const maxRejected = 10

// Reject records that the current version rolled back: it's never installed
// again automatically, even after other versions were tried.
func (u *Update) Reject(reason string) {
	u.State, u.LastError, u.Reported = api.UpdateRolledBack, reason, false
	if k := VersionKey(u.Version); !slices.Contains(u.Rejected, k) {
		u.Rejected = append(u.Rejected, k)
		if len(u.Rejected) > maxRejected {
			u.Rejected = u.Rejected[len(u.Rejected)-maxRejected:]
		}
	}
}

// LoadUpdate reads the update state; missing file returns an idle state.
func LoadUpdate(path string) Update {
	var u Update
	if err := config.ReadJSON(path, &u); err != nil || u.State == "" {
		return Update{State: api.UpdateIdle}
	}
	u.canonicalKeys()
	return u
}

// VersionKey is how a version is kept in the per-version bookkeeping
// (Rejected, Failures, Retry): "v0.7.0" and "0.7.0" are the same release.
func VersionKey(v string) string { return strings.TrimPrefix(v, "v") }

// canonicalKeys converts entries saved with another spelling.
func (u *Update) canonicalKeys() {
	for i, v := range u.Rejected {
		u.Rejected[i] = VersionKey(v)
	}
	u.Rejected = slices.Compact(u.Rejected)
	if len(u.Failures) > 0 {
		m := map[string]int{}
		for v, n := range u.Failures {
			m[VersionKey(v)] = max(m[VersionKey(v)], n)
		}
		u.Failures = m
	}
	if len(u.Retry) > 0 {
		m := map[string]time.Time{}
		for v, t := range u.Retry {
			if k := VersionKey(v); t.After(m[k]) {
				m[k] = t
			} else if _, ok := m[k]; !ok {
				m[k] = t
			}
		}
		u.Retry = m
	}
}

// SaveUpdate writes the update state atomically.
func SaveUpdate(path string, u Update) error {
	return config.WriteJSONAtomic(path, u, 0o644)
}

// LoopRejectionFile, in the state directory, is written by the health
// check's boot-loop guard right before it marks a committed slot bad
// (ADR-0015): only that rejects the slot's version for good. A slot that
// GRUB skipped, or that RAUC calls bad for another reason, isn't one.
const LoopRejectionFile = "loop-rejection.json"

// LoopRejection is the record in LoopRejectionFile.
type LoopRejection struct {
	Slot    string `json:"slot"`
	Version string `json:"version,omitempty"`
	BootID  string `json:"boot_id,omitempty"`
}

// LoopRejected reports whether the boot-loop guard rejected version in
// slot. Releases before ADR-0015 wrote no record: for them the guard's
// count in boot-loop.json is the evidence (5 short boots of that image), as
// long as the next boot's health check hasn't counted another slot over it.
// A count written by a release that keeps the record says nothing: its guard
// counts the fifth boot before deciding, and may keep the slot.
func LoopRejected(stateDir, slot, version string) bool {
	var r LoopRejection
	if err := config.ReadJSON(filepath.Join(stateDir, LoopRejectionFile), &r); err == nil &&
		r.Slot == slot && VersionKey(r.Version) == VersionKey(version) {
		return true
	}
	var b struct {
		Slot    string `json:"slot"`
		Version string `json:"version"`
		Boots   int    `json:"boots"`
		Records bool   `json:"records_rejections"`
	}
	return config.ReadJSON(filepath.Join(stateDir, "boot-loop.json"), &b) == nil && !b.Records &&
		b.Slot == slot && VersionKey(b.Version) == VersionKey(version) && b.Boots >= legacyLoopBoots
}

// legacyLoopBoots is the boot-loop guard's threshold (health.loopBoots).
const legacyLoopBoots = 5

// LoadRuntime reads the runtime state.
func LoadRuntime(path string) (*Runtime, error) {
	r := &Runtime{}
	return r, config.ReadJSON(path, r)
}
