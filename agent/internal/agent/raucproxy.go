package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"time"
)

const raucUnit = "rauc.service"

// raucProxy makes RAUC use proxy settings that changed after it started.
// RAUC reads them only when it starts, from the copy its ExecStartPre makes
// (RAUCProxyEnvPath), and they change after boot when castmill.conf comes
// from a USB stick. Run before each installation; only the agent starts
// installations. RAUC is restarted only when it reports that it is idle,
// and the installation waits until a new RAUC process is up.
func (a *Agent) raucProxy(ctx context.Context) error {
	if a.Systemd == nil || a.RAUC == nil || a.ProxyEnvPath == "" || a.RAUCProxyEnvPath == "" {
		return nil
	}
	read := func(p string) ([]byte, error) {
		b, err := os.ReadFile(p)
		if os.IsNotExist(err) {
			return nil, nil
		}
		return b, err
	}
	want, err := read(a.ProxyEnvPath)
	if err != nil {
		return err
	}
	have, err := read(a.RAUCProxyEnvPath)
	if err != nil {
		return err
	}
	if bytes.Equal(want, have) {
		return nil
	}
	if st, err := a.Systemd.UnitActive(ctx, raucUnit); err != nil || st != "active" {
		return err // not running: it loads the current settings when it starts
	}
	st, err := a.RAUC.Status(ctx)
	if err != nil {
		return err
	}
	if st.Operation != "idle" {
		return fmt.Errorf("RAUC is busy (%q); it gets the new proxy settings later", st.Operation)
	}
	before, err := a.Systemd.InvocationID(ctx, raucUnit)
	if err != nil {
		return err
	}
	a.Log.Info("restarting RAUC for the changed proxy settings")
	if err := a.Systemd.RestartUnit(ctx, raucUnit); err != nil {
		return err
	}
	// RestartUnit only queues a job: wait for a new run of RAUC that is up.
	for {
		id, err := a.Systemd.InvocationID(ctx, raucUnit)
		if err == nil && id != "" && id != before {
			if st, err := a.Systemd.UnitActive(ctx, raucUnit); err == nil && st == "active" {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return errors.New("RAUC didn't come back after the restart")
		case <-time.After(500 * time.Millisecond):
		}
	}
}
