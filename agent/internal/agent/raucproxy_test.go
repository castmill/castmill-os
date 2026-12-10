package agent

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// raucSystemd is a systemd with rauc.service active since a given time.
type raucSystemd struct {
	fakeSystemd
	since    time.Time
	restarts []string
}

func (f *raucSystemd) ActiveSince(context.Context, string) (time.Time, error) { return f.since, nil }
func (f *raucSystemd) RestartUnit(_ context.Context, unit string) error {
	f.restarts = append(f.restarts, unit)
	return nil
}
func (f *raucSystemd) UnitActive(context.Context, string) (string, error) { return "active", nil }

func TestRAUCProxyRestartsOnlyForNewerSettings(t *testing.T) {
	env := filepath.Join(t.TempDir(), "castmill-proxy.env")
	quietLog := slog.New(slog.NewTextHandler(io.Discard, nil))
	started := time.Now().Add(-time.Hour)

	sd := &raucSystemd{since: started}
	a := &Agent{Log: quietLog, Systemd: sd, ProxyEnvPath: env}

	// No settings file: nothing to load.
	if err := a.raucProxy(context.Background()); err != nil || len(sd.restarts) != 0 {
		t.Fatalf("without a file: err %v, restarts %v", err, sd.restarts)
	}

	// Settings older than RAUC's start: RAUC has them.
	os.WriteFile(env, []byte("https_proxy=http://proxy:3128\n"), 0o644)
	os.Chtimes(env, started.Add(-time.Minute), started.Add(-time.Minute))
	if err := a.raucProxy(context.Background()); err != nil || len(sd.restarts) != 0 {
		t.Fatalf("older file: err %v, restarts %v", err, sd.restarts)
	}

	// Settings written after RAUC started: restart it once.
	os.Chtimes(env, started.Add(time.Minute), started.Add(time.Minute))
	if err := a.raucProxy(context.Background()); err != nil || len(sd.restarts) != 1 || sd.restarts[0] != raucUnit {
		t.Fatalf("newer file: err %v, restarts %v", err, sd.restarts)
	}

	// RAUC not running: it reads the file when it starts.
	sd.since, sd.restarts = time.Time{}, nil
	if err := a.raucProxy(context.Background()); err != nil || len(sd.restarts) != 0 {
		t.Fatalf("RAUC not running: err %v, restarts %v", err, sd.restarts)
	}
}
