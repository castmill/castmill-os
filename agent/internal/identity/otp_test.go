package identity

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func newOTP(t *testing.T, content []byte) *OTPStore {
	t.Helper()
	p := filepath.Join(t.TempDir(), "nvmem")
	if content == nil {
		content = make([]byte, 64) // 16 rows, as on a Pi 5
	}
	if err := os.WriteFile(p, content, 0o600); err != nil {
		t.Fatal(err)
	}
	return &OTPStore{Path: p}
}

func TestFindOTP(t *testing.T) {
	root := t.TempDir()
	dev := filepath.Join(root, "sys/bus/nvmem/devices")
	write(t, filepath.Join(dev, "rpi_otp0/of_node/name"), "nvmem_otp\x00")
	write(t, filepath.Join(dev, "rpi_otp0/nvmem"), "")
	if _, err := FindOTP(root); err == nil {
		t.Fatal("found a device that isn't the private key")
	}
	write(t, filepath.Join(dev, "nvmem_priv0/nvmem"), "")
	if p, err := FindOTP(root); err != nil || p != filepath.Join(dev, "nvmem_priv0/nvmem") {
		t.Fatalf("fallback: %s %v", p, err)
	}
	write(t, filepath.Join(dev, "rpi_otp1/of_node/name"), "nvmem_priv\x00")
	write(t, filepath.Join(dev, "rpi_otp1/nvmem"), "")
	if p, err := FindOTP(root); err != nil || p != filepath.Join(dev, "rpi_otp1/nvmem") {
		t.Fatalf("by node: %s %v", p, err)
	}
}

// The rows hold S as rpi-otp-private-key writes it: the key's hex is the
// rows as %08x words in order.
func TestOTPByteOrder(t *testing.T) {
	if binary.NativeEndian.Uint16([]byte{1, 0}) != 1 {
		t.Skip("big-endian CPU")
	}
	key, _ := hex.DecodeString("00112233445566778899aabbccddeeff0123456789abcdeffedcba9876543210")
	rows := secretToRows(key)
	if got := hex.EncodeToString(rows[:8]); got != "3322110077665544" {
		t.Fatalf("rows %s", got)
	}
	if !bytes.Equal(rowsToSecret(rows), key) {
		t.Fatal("not reversible")
	}
	o := newOTP(t, append(rows, make([]byte, 32)...))
	s, _, err := o.Read()
	if err != nil || !bytes.Equal(s, key) {
		t.Fatalf("%x %v", s, err)
	}
}

func TestOTPRead(t *testing.T) {
	o := newOTP(t, nil)
	if _, sha, err := o.Read(); !errors.Is(err, ErrAbsent) || sha == "" {
		t.Fatalf("zero rows: %v", err)
	}
	short := newOTP(t, []byte{1, 2, 3})
	if _, _, err := short.Read(); err == nil || errors.Is(err, ErrAbsent) {
		t.Fatalf("read error: %v", err)
	}
	missing := &OTPStore{Path: filepath.Join(t.TempDir(), "none")}
	if _, _, err := missing.Read(); err == nil || errors.Is(err, ErrAbsent) {
		t.Fatalf("missing device: %v", err)
	}
}

func TestOTPWriteOnce(t *testing.T) {
	tail := bytes.Repeat([]byte{0xa5}, 32)
	o := newOTP(t, append(make([]byte, 32), tail...))
	s := seq(1)
	sha, err := o.WriteOnce(s)
	if err != nil || sha != rowsSHA(s) {
		t.Fatalf("%s %v", sha, err)
	}
	got, _, err := o.Read()
	if err != nil || !bytes.Equal(got, s) {
		t.Fatalf("%x %v", got, err)
	}
	b, _ := os.ReadFile(o.Path)
	if !bytes.Equal(b[32:], tail) {
		t.Fatal("rows 8 and above were written")
	}
	if _, err := o.WriteOnce(seq(2)); err == nil {
		t.Fatal("rows written twice")
	}

	// The firmware ORs bits: a damaged write leaves rows that differ.
	d := newOTP(t, nil)
	d.writeRows = func(path string, rows []byte) error {
		bad := append([]byte{}, rows...)
		bad[5] ^= 0x40
		return writeNVMEM(path, bad)
	}
	sha, err = d.WriteOnce(s)
	if !errors.Is(err, ErrDamaged) || sha == "" || sha == rowsSHA(s) {
		t.Fatalf("damaged: %s %v", sha, err)
	}

	// A write that does nothing is an error, not damage.
	n := newOTP(t, nil)
	n.writeRows = func(string, []byte) error { return os.ErrPermission }
	if _, err := n.WriteOnce(s); err == nil || errors.Is(err, ErrDamaged) {
		t.Fatalf("refused write: %v", err)
	}
}
