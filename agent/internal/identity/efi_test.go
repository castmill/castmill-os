package identity

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func newEFI(t *testing.T) (*EFIStore, *fakeEFI) {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "sys/firmware/efi/efivars"), 0o755); err != nil {
		t.Fatal(err)
	}
	fe := &fakeEFI{immutable: map[string]bool{}}
	s := NewEFIStore(root, VarProd)
	s.ops = fe
	return s, fe
}

func TestEFIRead(t *testing.T) {
	s, fe := newEFI(t)
	if _, err := s.Read(); !errors.Is(err, ErrAbsent) {
		t.Fatalf("missing variable: %v", err)
	}
	write(t, s.path(), "\x07\x00\x00\x00payload")
	if b, err := s.Read(); err != nil || string(b) != "payload" {
		t.Fatalf("%q %v", b, err)
	}
	write(t, s.path(), "\x06\x00\x00\x00payload")
	if _, err := s.Read(); !errors.Is(err, ErrInvalid) {
		t.Fatalf("attributes 6: %v", err)
	}
	write(t, s.path(), "\x07\x00")
	if _, err := s.Read(); !errors.Is(err, ErrInvalid) {
		t.Fatalf("short: %v", err)
	}
	// Not mounted: the variable would look absent, which it isn't known to be.
	os.Remove(s.path())
	fe.notMounted = true
	if _, err := s.Read(); err == nil || errors.Is(err, ErrAbsent) {
		t.Fatalf("not mounted: %v", err)
	}
	fe.notMounted = false
	// A directory at the name, or a file that can't be read, is an error.
	os.Mkdir(s.path(), 0o755)
	if _, err := s.Read(); err == nil || errors.Is(err, ErrAbsent) {
		t.Fatalf("directory: %v", err)
	}
	os.Remove(s.path())
	if os.Getuid() != 0 {
		write(t, s.path(), "\x07\x00\x00\x00x")
		os.Chmod(s.path(), 0)
		if _, err := s.Read(); err == nil || errors.Is(err, ErrAbsent) {
			t.Fatalf("unreadable: %v", err)
		}
	}
	// No EFI at all.
	none := NewEFIStore(t.TempDir(), VarProd)
	if _, err := none.Read(); !errors.Is(err, ErrNoStore) {
		t.Fatalf("no EFI: %v", err)
	}
}

func TestEFIWrite(t *testing.T) {
	s, fe := newEFI(t)
	opens := fakeOpen(t, fe, nil)
	// A new variable: created and written, then made immutable.
	if err := s.Write([]byte("one")); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(fe.log, []string{"write", "immutable true"}) {
		t.Fatalf("new variable: %v", fe.log)
	}
	if b, _ := os.ReadFile(s.path()); !bytes.Equal(b, []byte("\x07\x00\x00\x00one")) {
		t.Fatalf("%q", b)
	}
	// An existing one: the flag is cleared first (the fake refuses to
	// write an immutable variable).
	fe.log = nil
	if err := s.Write([]byte("two")); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(fe.log, []string{"immutable false", "write", "immutable true"}) {
		t.Fatalf("existing variable: %v", fe.log)
	}
	if b, _ := os.ReadFile(s.path()); !bytes.Equal(b, []byte("\x07\x00\x00\x00two")) {
		t.Fatalf("%q", b)
	}
	if len(*opens) == 0 {
		t.Fatal("no opens recorded")
	}
	// A flag that can't be set again is reported.
	fe.setErr = errors.New("EPERM")
	fe.immutable = map[string]bool{}
	if err := s.Write([]byte("three")); err == nil {
		t.Fatal("failed flag not reported")
	}
}

func TestEFIWriteReadBack(t *testing.T) {
	s, fe := newEFI(t)
	write(t, s.path(), "\x07\x00\x00\x00old")
	// The firmware keeps the old value: writes go elsewhere.
	fakeOpen(t, fe, map[string]string{s.path(): filepath.Join(t.TempDir(), "lost")})
	if err := s.Write([]byte("new")); err == nil {
		t.Fatal("read-back mismatch not reported")
	}
	fe.notMounted = true
	if err := s.Write([]byte("new")); err == nil {
		t.Fatal("written without efivarfs")
	}
}
