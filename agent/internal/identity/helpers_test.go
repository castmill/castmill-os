package identity

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func seq(start byte) []byte {
	b := make([]byte, 32)
	for i := range b {
		b[i] = start + byte(i)
	}
	return b
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func link(t *testing.T, target, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
}

// fakeEFI stands in for efivarfs: mounted or not, and the immutable flag,
// which the fake opener enforces as the kernel does.
type fakeEFI struct {
	notMounted bool
	immutable  map[string]bool
	log        []string
	setErr     error
}

func (f *fakeEFI) mounted(string) error {
	if f.notMounted {
		return errors.New("not mounted")
	}
	return nil
}

func (f *fakeEFI) setImmutable(p string, on bool) error {
	f.log = append(f.log, fmt.Sprintf("immutable %v", on))
	if f.setErr != nil {
		return f.setErr
	}
	f.immutable[p] = on
	return nil
}

// fakeOpen replaces openFile: it records every open, refuses to write an
// immutable variable and fails the test on O_TRUNC. redirect, if set,
// sends writes elsewhere.
func fakeOpen(t *testing.T, fe *fakeEFI, redirect map[string]string) *[]string {
	t.Helper()
	var opens []string
	old := openFile
	openFile = func(name string, flag int, perm os.FileMode) (*os.File, error) {
		opens = append(opens, name)
		writing := flag&(os.O_WRONLY|os.O_RDWR) != 0
		if flag&os.O_TRUNC != 0 {
			t.Errorf("%s opened with O_TRUNC", name)
		}
		if writing && fe != nil {
			fe.log = append(fe.log, "write")
			if fe.immutable[name] {
				return nil, &fs.PathError{Op: "open", Path: name, Err: syscall.EPERM}
			}
		}
		if r, ok := redirect[name]; ok && writing {
			name = r
		}
		return old(name, flag, perm)
	}
	t.Cleanup(func() { openFile = old })
	return &opens
}

func opened(opens []string, part string) bool {
	for _, o := range opens {
		if strings.Contains(o, part) {
			return true
		}
	}
	return false
}

func init() {
	// No wait for a missing OTP device, except where a test sets one.
	otpWait = 0
}
