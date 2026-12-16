package identity

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// otpLen is the part of the OTP device private key this package reads and
// writes: rows 0 to 7 (256 bits), the default of Raspberry Pi's
// rpi-otp-private-key. Rows 8 and above are never written.
const otpLen = 32

// FindOTP finds the nvmem device of the OTP device private key: the one
// whose device tree node is "nvmem_priv" (raspberrypi,rpi-otp). nvmem names
// the device itself nvmem_priv0, which is the fallback.
func FindOTP(sysRoot string) (string, error) {
	devs, _ := filepath.Glob(filepath.Join(sysRoot, "sys/bus/nvmem/devices/*"))
	for _, d := range devs {
		if readTrim(filepath.Join(d, "of_node/name")) == "nvmem_priv" {
			return filepath.Join(d, "nvmem"), nil
		}
	}
	p := filepath.Join(sysRoot, "sys/bus/nvmem/devices/nvmem_priv0/nvmem")
	if _, err := os.Stat(p); err != nil {
		return "", fmt.Errorf("no OTP private key device: %w", err)
	}
	return p, nil
}

// OTPStore is the OTP device private key of a Raspberry Pi 5 or CM5. It
// holds only the secret S, in the format rpi-otp-private-key writes: each
// row is a 32-bit word, and the key's bytes are the rows in order, each
// big-endian. nvmem gives the rows in the CPU's byte order.
type OTPStore struct {
	Path string
	// writeRows writes the rows as nvmem takes them (tests inject damage).
	writeRows func(path string, rows []byte) error
}

// rowsToSecret and secretToRows convert between nvmem's rows and S.
func rowsToSecret(rows []byte) []byte {
	s := make([]byte, len(rows))
	for i := 0; i+4 <= len(rows); i += 4 {
		binary.BigEndian.PutUint32(s[i:], binary.NativeEndian.Uint32(rows[i:]))
	}
	return s
}

func secretToRows(s []byte) []byte {
	rows := make([]byte, len(s))
	for i := 0; i+4 <= len(s); i += 4 {
		binary.NativeEndian.PutUint32(rows[i:], binary.BigEndian.Uint32(s[i:]))
	}
	return rows
}

func rowsSHA(s []byte) string {
	h := sha256.Sum256(s)
	return hex.EncodeToString(h[:])
}

// Read returns S and a hash of it. Rows that are all zero give ErrAbsent
// (with the hash); a failed read is an error, never "absent".
func (o *OTPStore) Read() (s []byte, sha string, err error) {
	f, err := openFile(o.Path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, "", err
	}
	defer f.Close()
	rows := make([]byte, otpLen)
	if _, err := f.ReadAt(rows, 0); err != nil {
		return nil, "", fmt.Errorf("read OTP rows: %w", err)
	}
	s = rowsToSecret(rows)
	if bytes.Equal(s, make([]byte, otpLen)) {
		return nil, rowsSHA(s), ErrAbsent
	}
	return s, rowsSHA(s), nil
}

// WriteOnce writes S into rows that are all zero, then reads them back. If
// they differ from S, it returns ErrDamaged with the hash of what the rows
// hold: OTP bits can't be cleared, so they are never written again.
func (o *OTPStore) WriteOnce(s []byte) (sha string, err error) {
	if len(s) != otpLen || bytes.Equal(s, make([]byte, otpLen)) {
		return "", errors.New("the OTP secret must be 32 bytes, not all zero")
	}
	cur, _, err := o.Read()
	if err == nil {
		return "", errors.New("the OTP rows are already written")
	}
	if !errors.Is(err, ErrAbsent) {
		return "", err
	}
	write := o.writeRows
	if write == nil {
		write = writeNVMEM
	}
	werr := write(o.Path, secretToRows(s))
	cur, sha, err = o.Read()
	switch {
	case err == nil && bytes.Equal(cur, s):
		return sha, nil
	case errors.Is(err, ErrAbsent):
		// Nothing was written: the rows can be written later.
		if werr == nil {
			werr = errors.New("the rows are still zero")
		}
		return "", fmt.Errorf("write OTP rows: %w", werr)
	case err != nil && !errors.Is(err, ErrAbsent):
		return "", fmt.Errorf("read back OTP rows: %w", err)
	}
	return sha, ErrDamaged
}

func writeNVMEM(path string, rows []byte) error {
	f, err := openFile(path, os.O_WRONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	_, err = f.WriteAt(rows, 0)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// isPi reports whether machine (agent.toml's device.machine) has the OTP
// device private key: a Raspberry Pi 5 or CM5.
func isPi(machine string) bool { return strings.HasPrefix(machine, "raspberrypi5") }
