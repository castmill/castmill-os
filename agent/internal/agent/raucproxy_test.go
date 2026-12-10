package agent

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/castmill/castmill-os/agent/internal/rauc"
)

// raucUnitSystemd runs rauc.service: a restart starts a new invocation that
// copies the settings, as the unit's ExecStartPre does.
type raucUnitSystemd struct {
	fakeSystemd
	mu         sync.Mutex
	active     bool
	invocation int
	restarts   int
	src, copy  string
}

func (f *raucUnitSystemd) UnitActive(context.Context, string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.active {
		return "active", nil
	}
	return "inactive", nil
}
func (f *raucUnitSystemd) InvocationID(context.Context, string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return "run-" + string(rune('0'+f.invocation)), nil
}
func (f *raucUnitSystemd) RestartUnit(_ context.Context, unit string) error {
	f.mu.Lock()
	f.restarts++
	f.mu.Unlock()
	// The job runs a moment later, as systemd's does.
	go func() {
		time.Sleep(50 * time.Millisecond)
		b, _ := os.ReadFile(f.src)
		os.WriteFile(f.copy, b, 0o644)
		f.mu.Lock()
		f.invocation++
		f.mu.Unlock()
	}()
	return nil
}

type opRAUC struct{ op string }

func (r *opRAUC) Status(context.Context) (*rauc.Status, error) {
	return &rauc.Status{Operation: r.op}, nil
}
func (r *opRAUC) Install(context.Context, string, rauc.InstallOptions, func(rauc.Progress)) error {
	return nil
}
func (r *opRAUC) Mark(context.Context, string, string) error { return nil }

func TestRAUCProxyRestartsOnlyForChangedSettingsWhenIdle(t *testing.T) {
	dir := t.TempDir()
	src, cp := filepath.Join(dir, "castmill-proxy.env"), filepath.Join(dir, "castmill-rauc-proxy.env")
	sd := &raucUnitSystemd{active: true, src: src, copy: cp}
	r := &opRAUC{op: "idle"}
	a := &Agent{Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Systemd: sd, RAUC: r,
		ProxyEnvPath: src, RAUCProxyEnvPath: cp}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Same settings (none at all): nothing to do.
	if err := a.raucProxy(ctx); err != nil || sd.restarts != 0 {
		t.Fatalf("no settings: err %v, restarts %d", err, sd.restarts)
	}
	os.WriteFile(src, []byte("https_proxy=http://proxy:3128\n"), 0o644)
	os.WriteFile(cp, []byte("https_proxy=http://proxy:3128\n"), 0o644)
	if err := a.raucProxy(ctx); err != nil || sd.restarts != 0 {
		t.Fatalf("same settings: err %v, restarts %d", err, sd.restarts)
	}

	// Changed while RAUC is installing: postponed, no restart.
	os.WriteFile(src, []byte("https_proxy=http://other:8080\n"), 0o644)
	r.op = "installing"
	if err := a.raucProxy(ctx); err == nil || !strings.Contains(err.Error(), "busy") || sd.restarts != 0 {
		t.Fatalf("busy: err %v, restarts %d", err, sd.restarts)
	}

	// Idle: one restart, and it returns only once the new RAUC runs with them.
	r.op = "idle"
	if err := a.raucProxy(ctx); err != nil || sd.restarts != 1 {
		t.Fatalf("idle: err %v, restarts %d", err, sd.restarts)
	}
	if b, _ := os.ReadFile(cp); string(b) != "https_proxy=http://other:8080\n" {
		t.Fatalf("returned before the new RAUC loaded the settings: %q", b)
	}

	// RAUC not running: it loads them when it starts.
	os.WriteFile(src, []byte("https_proxy=http://third:3128\n"), 0o644)
	sd.active = false
	if err := a.raucProxy(ctx); err != nil || sd.restarts != 1 {
		t.Fatalf("not running: err %v, restarts %d", err, sd.restarts)
	}
}
