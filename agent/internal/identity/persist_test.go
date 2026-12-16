package identity

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// committedSlot: booted slot A, no update on trial.
func committedSlot(t *testing.T, s *Service) {
	write(t, filepath.Join(s.Cfg.SysRoot, "proc/cmdline"), "root=PARTUUID=x rauc.slot=A quiet\n")
}

func TestPersistGates(t *testing.T) {
	all := Gates{Persist: true, OTPAllowed: true}
	s, fe := testService(t, Config{Machine: "genericx86-64"})
	s.Init(t.Context())
	varPath := filepath.Join(s.Cfg.SysRoot, "sys/firmware/efi/efivars", VarProd)
	none := func(g Gates) {
		t.Helper()
		w, reason, err := s.Persist(g)
		if len(w) != 0 || err != nil || reason == "" {
			t.Fatalf("written %v, %q, %v", w, reason, err)
		}
		if _, err := os.Stat(varPath); err == nil {
			t.Fatal("variable written")
		}
	}
	none(Gates{}) // nothing from Castmill
	none(all)     // slot unknown
	write(t, filepath.Join(s.Cfg.SysRoot, "proc/cmdline"), "rauc.slot=B\n")
	write(t, filepath.Join(s.Cfg.StateDir, "update.json"), `{"state": "activating", "target_slot": "B"}`)
	none(all) // on trial
	// An update state that can't be read never counts as committed.
	upd := filepath.Join(s.Cfg.StateDir, "update.json")
	write(t, upd, "{garbage")
	none(all)
	os.Remove(upd)
	os.Mkdir(upd, 0o755)
	none(all)
	os.Remove(upd)
	idle := filepath.Join(t.TempDir(), "idle.json")
	write(t, idle, `{"state": "idle"}`)
	link(t, idle, upd)
	none(all)
	os.Remove(upd)
	if err := syscall.Mkfifo(upd, 0o644); err != nil {
		t.Fatal(err)
	}
	none(all) // a FIFO doesn't block
	os.Remove(upd)
	write(t, upd, `{"state": "idle", "x": "`+strings.Repeat("a", 70<<10)+`"}`)
	none(all) // too large
	os.Remove(upd)
	none(Gates{OTPAllowed: true})

	w, _, err := s.Persist(all)
	if err != nil || len(w) != 1 || w[0] != "efi" || s.Info().Source != SourceEFI || s.Info().HWPending {
		t.Fatalf("%v %v %+v", w, err, s.Info())
	}
	b, _ := os.ReadFile(varPath)
	if !bytes.Equal(b[4:], s.rec.MarshalEFI()) {
		t.Fatalf("%q", b)
	}
	// Equal content: no write.
	fe.log = nil
	if w, reason, err := s.Persist(all); len(w) != 0 || err != nil || reason != "already stored" || len(fe.log) != 0 {
		t.Fatalf("%v %q %v %v", w, reason, err, fe.log)
	}
	// Another root, or a record this release can't use, is never replaced.
	for _, content := range []string{string(rec(seq(9), board).MarshalEFI()), `{"v":2}`, "garbage"} {
		write(t, varPath, "\x07\x00\x00\x00"+content)
		fe.immutable = map[string]bool{}
		if w, reason, err := s.Persist(all); len(w) != 0 || err != nil || reason == "" {
			t.Fatalf("%s: %v %q %v", content, w, reason, err)
		}
		if b, _ := os.ReadFile(varPath); string(b[4:]) != content {
			t.Fatal("overwritten")
		}
	}

	dev, _ := testService(t, Config{Machine: "genericx86-64", Dev: true})
	dev.Init(t.Context())
	committedSlot(t, dev)
	if w, reason, _ := dev.Persist(all); len(w) != 0 || reason != "development image" {
		t.Fatalf("development image: %v %q", w, reason)
	}
}

func TestPersistOTP(t *testing.T) {
	s, _ := testService(t, Config{Machine: "raspberrypi5"})
	o := newOTP(t, nil)
	s.findOTP = func(string) (string, error) { return o.Path, nil }
	s.Init(t.Context())
	committedSlot(t, s)
	if w, reason, _ := s.Persist(Gates{Persist: true}); len(w) != 0 || reason == "" {
		t.Fatal("written without otp_allowed")
	}
	if got, _, err := o.Read(); !errors.Is(err, ErrAbsent) {
		t.Fatalf("rows %x", got)
	}
	all := Gates{Persist: true, OTPAllowed: true}
	w, _, err := s.Persist(all)
	if err != nil || len(w) != 1 || w[0] != "otp" || s.source != SourceOTP {
		t.Fatalf("%v %v %s", w, err, s.source)
	}
	if got, _, _ := o.Read(); !bytes.Equal(got, s.rec.S) {
		t.Fatal("rows")
	}
	disk, err := ReadDisk(s.Cfg.DataDir, DiskProd)
	if err != nil || disk.OTP == nil || disk.OTP.State != OTPOK {
		t.Fatalf("%+v %v", disk, err)
	}
	if w, reason, _ := s.Persist(all); len(w) != 0 || reason != "already stored" {
		t.Fatalf("%v %q", w, reason)
	}
	// The next boot uses the rows.
	s2 := New(s.Cfg, quiet)
	s2.findOTP = s.findOTP
	s2.Init(t.Context())
	if s2.source != SourceOTP || !bytes.Equal(s2.rec.K, s.rec.K) || s2.rec.PCID != s.rec.PCID {
		t.Fatalf("%s %+v", s2.source, s2.rec)
	}
}

func TestPersistOTPDamaged(t *testing.T) {
	s, _ := testService(t, Config{Machine: "raspberrypi5"})
	o := newOTP(t, nil)
	writes := 0
	o.writeRows = func(path string, rows []byte) error {
		writes++
		bad := append([]byte{}, rows...)
		bad[0] ^= 0x01
		return writeNVMEM(path, bad)
	}
	s.otp = o
	s.Init(t.Context())
	k := s.rec.K
	committedSlot(t, s)
	all := Gates{Persist: true, OTPAllowed: true}
	if _, _, err := s.Persist(all); !errors.Is(err, ErrDamaged) {
		t.Fatalf("%v", err)
	}
	disk, err := ReadDisk(s.Cfg.DataDir, DiskProd)
	if err != nil || disk.OTP == nil || disk.OTP.State != OTPDamaged || !bytes.Equal(disk.K, k) {
		t.Fatalf("%+v %v", disk, err)
	}
	if w, _, _ := s.Persist(all); len(w) != 0 || writes != 1 {
		t.Fatal("OTP written again")
	}
	// The next boot keeps the disk copy's root over the damaged rows.
	s2 := New(s.Cfg, quiet)
	s2.otp = o
	s2.Init(t.Context())
	if s2.source != SourceOTPDamaged || !bytes.Equal(s2.rec.K, k) {
		t.Fatalf("%s", s2.source)
	}
	if w, _, _ := s2.Persist(all); len(w) != 0 || writes != 1 {
		t.Fatal("OTP written again after a reboot")
	}
}

// The clone tripwire's variable, made on another board, is replaced; one
// made on this board, or one this release can't parse, never is.
func TestPersistEFIForeign(t *testing.T) {
	all := Gates{Persist: true, OTPAllowed: true}
	s, fe := testService(t, Config{Machine: "genericx86-64"})
	write(t, filepath.Join(s.Cfg.SysRoot, "sys/class/dmi/id/product_uuid"), "uuid-1\n")
	write(t, filepath.Join(s.Cfg.SysRoot, "sys/class/dmi/id/board_serial"), "serial-1\n")
	here := ReadFingerprint(s.Cfg.SysRoot, false)
	varPath := filepath.Join(s.Cfg.SysRoot, "sys/firmware/efi/efivars", VarProd)
	write(t, varPath, "\x07\x00\x00\x00"+string(rec(seq(9), another).MarshalEFI()))
	s.Init(t.Context())
	committedSlot(t, s)
	if !s.Info().HWPending || bytes.Equal(s.rec.K, seq(9)) {
		t.Fatalf("%+v", s.Info())
	}
	for _, content := range []string{string(rec(seq(9), here).MarshalEFI()), "garbage"} {
		write(t, varPath, "\x07\x00\x00\x00"+content)
		fe.immutable = map[string]bool{}
		if w, reason, err := s.Persist(all); len(w) != 0 || err != nil || reason == "" {
			t.Fatalf("%.20q: %v %q %v", content, w, reason, err)
		}
		if b, _ := os.ReadFile(varPath); string(b[4:]) != content {
			t.Fatalf("%.20q overwritten", content)
		}
	}
	write(t, varPath, "\x07\x00\x00\x00"+string(rec(seq(9), another).MarshalEFI()))
	fe.immutable = map[string]bool{}
	w, _, err := s.Persist(all)
	if err != nil || len(w) != 1 || w[0] != "efi" || s.Info().Source != SourceEFI || s.Info().HWPending {
		t.Fatalf("%v %v %+v", w, err, s.Info())
	}
	if b, _ := os.ReadFile(varPath); !bytes.Equal(b[4:], s.rec.MarshalEFI()) {
		t.Fatal("foreign record not replaced")
	}
}

// Rows that hold another secret (here a write interrupted after half the
// rows) are never written again.
func TestPersistOTPOtherSecret(t *testing.T) {
	s, _ := testService(t, Config{Machine: "raspberrypi5"})
	o := newOTP(t, nil)
	s.otp = o
	s.Init(t.Context())
	committedSlot(t, s)
	half := append(append([]byte{}, s.rec.S[:16]...), make([]byte, 16)...)
	if err := writeNVMEM(o.Path, secretToRows(half)); err != nil {
		t.Fatal(err)
	}
	o.writeRows = func(string, []byte) error { t.Fatal("rows written"); return nil }
	if w, reason, err := s.Persist(Gates{Persist: true, OTPAllowed: true}); len(w) != 0 || err != nil ||
		reason != "the OTP rows hold another secret" {
		t.Fatalf("%v %q %v", w, reason, err)
	}
}
