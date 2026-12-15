package main

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/castmill/castmill-os/agent/internal/config"
)

func TestIdentitySettingsProvisioning(t *testing.T) {
	cfg := config.Defaults()
	cfg.Paths.DataDir = t.TempDir()
	cfg.Backend.AllowOverride = true
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	path := cfg.ProvisioningPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	check := func(wantOTP, wantURL string) {
		t.Helper()
		if otp, url := identitySettings(cfg, log); otp != wantOTP || url != wantURL {
			t.Fatalf("got %q, %q; want %q, %q", otp, url, wantOTP, wantURL)
		}
	}
	base := config.BackendURL(cfg, nil)
	check("", base) // missing file retains the default

	for _, tc := range []struct {
		content, otp, url string
	}{
		{`{"identity_pi_otp":"off","backend_url":"https://example.com/"}`, "off", "https://example.com"},
		{`{"identity_pi_otp":"auto"}`, "auto", base},
		{`{}`, "", base},
		{`{"identity_pi_otp":"auto","backend_url":42}`, "off", base},
		{`{"identity_pi_otp":"auto"`, "off", base},
		{`null`, "off", base},
		{`{"identity_pi_otp":null}`, "off", base},
		{`{"IDENTITY_PI_OTP":null}`, "off", base},
	} {
		if err := os.WriteFile(path, []byte(tc.content), 0o600); err != nil {
			t.Fatal(err)
		}
		check(tc.otp, tc.url)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	check("off", base) // unreadable, not absent
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	check("", base)
}
