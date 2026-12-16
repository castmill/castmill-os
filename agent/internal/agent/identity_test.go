package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/castmill/castmill-os/agent/internal/identity"
)

// fakeIdentity answers every request with info.
func fakeIdentity(t *testing.T, info identity.Info) *identity.Client {
	t.Helper()
	dir, err := os.MkdirTemp("", "id")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "socket")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				sc := bufio.NewScanner(c)
				for sc.Scan() {
					var req identity.Request
					_ = json.Unmarshal(sc.Bytes(), &req)
					_ = json.NewEncoder(c).Encode(identity.Reply{ID: req.ID, OK: true, Data: info})
				}
			}()
		}
	}()
	return &identity.Client{Path: path}
}

func TestHardwareInfoIdentity(t *testing.T) {
	cfg, sys := setup(t, "http://127.0.0.1:1")
	a := &Agent{Cfg: cfg, SysRoot: sys, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	a.Identity = fakeIdentity(t, identity.Info{PCID: strings.Repeat("a", 32), Source: identity.SourceData,
		Outputs: []identity.Output{{Connector: "HDMI-A-1", PortKey: "HDMI-A-DDI-B", EDID: "0011223344556677", Connected: true}}})
	h := a.hardwareInfo(context.Background())
	if h.IDSource != "data" || h.IDSourceError != "" || len(h.Outputs) != 1 || h.Outputs[0].PortKey != "HDMI-A-DDI-B" ||
		h.Outputs[0].Connector != "HDMI-A-1" || h.Outputs[0].EDID != "0011223344556677" {
		t.Fatalf("%+v", h)
	}
	a.Identity = &identity.Client{Path: filepath.Join(t.TempDir(), "none")}
	h = a.hardwareInfo(context.Background())
	if h.IDSource != "" || !strings.HasPrefix(h.IDSourceError, "identity service: ") {
		t.Fatalf("%+v", h)
	}
}

func TestMachineIDFromIdentity(t *testing.T) {
	path := filepath.Join(t.TempDir(), "machine-id")
	pc := strings.Repeat("b", 32)
	asked := 0
	pcID := func() (string, bool) { asked++; return pc, false }
	id, err := loadOrCreateMachineID(path, pcID)
	if err != nil || id != pc {
		t.Fatalf("%s %v", id, err)
	}
	// An existing machine ID is kept, whatever the identity says.
	os.WriteFile(path, []byte(strings.Repeat("c", 32)+"\n"), 0o644)
	if id, _ := loadOrCreateMachineID(path, pcID); id != strings.Repeat("c", 32) || asked != 1 {
		t.Fatalf("%s, asked %d", id, asked)
	}
	// No identity (e.g. OTP not readable yet): a random fallback, stable
	// across restarts but kept out of the machine-id file the identity
	// service reads as legacy evidence; a ready identity replaces it.
	os.Remove(path)
	none := func() (string, bool) { return "", false }
	id, err = loadOrCreateMachineID(path, none)
	if err != nil || len(id) != 32 || id == pc {
		t.Fatalf("%s %v", id, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("fallback ID was written to machine-id: %v", err)
	}
	if again, _ := loadOrCreateMachineID(path, none); again != id {
		t.Fatalf("fallback not stable: %s then %s", id, again)
	}
	if id, _ := loadOrCreateMachineID(path, pcID); id != pc {
		t.Fatalf("identity ready after a fallback: got %s, want %s", id, pc)
	}
	if _, err := os.Stat(path + ".fallback"); !os.IsNotExist(err) {
		t.Fatalf("fallback kept after the identity was ready: %v", err)
	}
	os.Remove(path)
	id, err = loadOrCreateMachineID(path, func() (string, bool) { return pc, true })
	if err != nil || id != pc {
		t.Fatalf("pending ID: %s %v", id, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("pending ID was persisted: %v", err)
	}
}
