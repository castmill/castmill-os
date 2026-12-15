package identity

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"github.com/castmill/castmill-os/agent/internal/config"
)

// ReadDisk reads the disk copy dir/name. A file that isn't there gives
// ErrAbsent; anything but a regular file is invalid.
func ReadDisk(dir, name string) (Record, error) {
	// O_NONBLOCK: a FIFO at the name must not block the service.
	f, err := openFile(filepath.Join(dir, name), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return Record{}, ErrAbsent
	}
	if errors.Is(err, syscall.ELOOP) {
		return Record{}, fmt.Errorf("%w: a link", ErrInvalid)
	}
	if err != nil {
		return Record{}, err
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil {
		return Record{}, err
	} else if !st.Mode().IsRegular() || st.Size() > 64<<10 {
		return Record{}, fmt.Errorf("%w: not a small regular file", ErrInvalid)
	}
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(f); err != nil {
		return Record{}, err
	}
	return ParseRecord(buf.Bytes())
}

// WriteDisk replaces the disk copy dir/name (root only, 0600) atomically.
func WriteDisk(dir, name string, r Record) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return config.WriteFileAtomic(filepath.Join(dir, name), r.MarshalDisk(), 0o600)
}
