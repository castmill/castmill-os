package identity

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// EFI variable attributes: non-volatile, boot service and runtime access.
const efiAttrs = 0x7

// efiOps is what the EFI store needs from the kernel beyond reading and
// writing files (efi_linux.go; tests use a fake).
type efiOps interface {
	// mounted returns nil if dir is an efivarfs mount.
	mounted(dir string) error
	setImmutable(path string, on bool) error
}

// openFile opens every file this package reads or writes in a store, so
// that tests can see which ones it opens.
var openFile = os.OpenFile

// EFIStore is one EFI variable in efivarfs.
type EFIStore struct {
	Dir  string // <sysroot>/sys/firmware/efi/efivars
	Name string // VarProd or VarDev
	ops  efiOps
}

// NewEFIStore is the variable name under sysRoot.
func NewEFIStore(sysRoot, name string) *EFIStore {
	return &EFIStore{Dir: filepath.Join(sysRoot, "sys/firmware/efi/efivars"), Name: name, ops: sysEFI{}}
}

func (s *EFIStore) path() string { return filepath.Join(s.Dir, s.Name) }

// check returns ErrNoStore on a device that didn't boot through UEFI, and
// an error if efivarfs isn't mounted: an unmounted efivarfs has no
// variables, and that must never pass for the variable being absent.
func (s *EFIStore) check() error {
	if _, err := os.Stat(filepath.Dir(s.Dir)); errors.Is(err, fs.ErrNotExist) {
		return ErrNoStore
	} else if err != nil {
		return err
	}
	if err := s.ops.mounted(s.Dir); err != nil {
		return fmt.Errorf("efivarfs: %w", err)
	}
	return nil
}

// Read returns the variable's data, without the attribute header. Only a
// variable that isn't there gives ErrAbsent.
func (s *EFIStore) Read() ([]byte, error) {
	if err := s.check(); err != nil {
		return nil, err
	}
	b, err := s.read()
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrAbsent
	}
	if err != nil {
		return nil, err
	}
	if len(b) < 4 || binary.LittleEndian.Uint32(b) != efiAttrs {
		return nil, fmt.Errorf("%w: unexpected EFI variable attributes", ErrInvalid)
	}
	return b[4:], nil
}

func (s *EFIStore) read() ([]byte, error) {
	f, err := openFile(s.path(), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(f); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Write stores payload in the variable (non-volatile, boot service and
// runtime access) and reads it back. efivarfs marks variables immutable:
// the flag is cleared before an existing variable is rewritten and set
// again afterwards.
func (s *EFIStore) Write(payload []byte) error {
	if err := s.check(); err != nil {
		return err
	}
	p := s.path()
	if _, err := os.Lstat(p); err == nil {
		if err := s.ops.setImmutable(p, false); err != nil {
			return fmt.Errorf("clear the immutable flag: %w", err)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	// No O_TRUNC: efivarfs replaces a variable with what one write() gives
	// it, the 4-byte attributes first.
	f, err := openFile(p, os.O_WRONLY|os.O_CREATE|syscall.O_NOFOLLOW, 0o644)
	if err != nil {
		return err
	}
	buf := binary.LittleEndian.AppendUint32(nil, efiAttrs)
	buf = append(buf, payload...)
	n, err := f.Write(buf)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && n != len(buf) {
		err = fmt.Errorf("short write (%d of %d bytes)", n, len(buf))
	}
	flagErr := s.ops.setImmutable(p, true)
	if err != nil {
		return err
	}
	got, err := s.Read()
	if err != nil {
		return fmt.Errorf("read back: %w", err)
	}
	if !bytes.Equal(got, payload) {
		return errors.New("read back: the variable differs from what was written")
	}
	if flagErr != nil {
		return fmt.Errorf("written, but the immutable flag isn't set again: %w", flagErr)
	}
	return nil
}
