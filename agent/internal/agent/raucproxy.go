package agent

import (
	"context"
	"errors"
	"os"
	"time"
)

const raucUnit = "rauc.service"

// raucProxy makes RAUC use proxy settings that changed after it started:
// it reads them only when it starts (EnvironmentFile of rauc.service), and
// they change after boot when castmill.conf comes from a USB stick. Run
// before each installation. Only the agent starts installations, so the
// restart can't interrupt one, and none can start between the check and the
// restart.
func (a *Agent) raucProxy(ctx context.Context) error {
	if a.Systemd == nil || a.ProxyEnvPath == "" {
		return nil
	}
	fi, err := os.Stat(a.ProxyEnvPath)
	if err != nil {
		return nil // no settings written yet: RAUC has the same as at boot
	}
	since, err := a.Systemd.ActiveSince(ctx, raucUnit)
	if err != nil {
		return err
	}
	if since.IsZero() || !fi.ModTime().After(since) {
		return nil // not running (it starts with the current file), or up to date
	}
	a.Log.Info("restarting RAUC for the changed proxy settings")
	if err := a.Systemd.RestartUnit(ctx, raucUnit); err != nil {
		return err
	}
	for {
		if st, err := a.Systemd.UnitActive(ctx, raucUnit); err == nil && st == "active" {
			return nil
		}
		select {
		case <-ctx.Done():
			return errors.New("RAUC didn't come back after the restart")
		case <-time.After(500 * time.Millisecond):
		}
	}
}
