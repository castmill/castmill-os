package verity

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Device-mapper ioctl interface (linux/dm-ioctl.h).
const (
	dmIoctlSize    = 312 // sizeof(struct dm_ioctl)
	dmTargetSize   = 40  // sizeof(struct dm_target_spec)
	dmNameLen      = maxNameLen
	dmReadonlyFlag = 1 << 0

	dmDevCreate  = 3
	dmDevRemove  = 4
	dmDevSuspend = 6
	dmTableLoad  = 9
)

// _IOWR(0xfd, nr, struct dm_ioctl) on x86-64 and arm64.
func dmCmd(nr uintptr) uintptr { return 3<<30 | dmIoctlSize<<16 | 0xfd<<8 | nr }

// header builds a struct dm_ioctl for name, followed by payload.
func header(name string, flags uint32, payload []byte) []byte {
	buf := make([]byte, dmIoctlSize+len(payload))
	le := binary.LittleEndian
	le.PutUint32(buf[0:], 4) // version 4.0.0
	le.PutUint32(buf[12:], uint32(len(buf)))
	le.PutUint32(buf[16:], dmIoctlSize)
	if len(payload) > 0 {
		le.PutUint32(buf[20:], 1) // target_count
	}
	le.PutUint32(buf[28:], flags)
	copy(buf[48:48+dmNameLen-1], name)
	copy(buf[dmIoctlSize:], payload)
	return buf
}

// target builds one struct dm_target_spec with its NUL-terminated
// parameters, padded to 8 bytes.
func target(sectors uint64, typ, params string) []byte {
	n := dmTargetSize + len(params) + 1
	n = (n + 7) &^ 7
	buf := make([]byte, n)
	le := binary.LittleEndian
	le.PutUint64(buf[8:], sectors)
	le.PutUint32(buf[20:], uint32(n)) // next
	copy(buf[24:40], typ)
	copy(buf[dmTargetSize:], params)
	return buf
}

func ioctl(ctl *os.File, nr uintptr, buf []byte) error {
	_, _, e := unix.Syscall(unix.SYS_IOCTL, ctl.Fd(), dmCmd(nr), uintptr(unsafe.Pointer(&buf[0])))
	if e != 0 {
		return e
	}
	return nil
}

func control() (*os.File, error) {
	return os.OpenFile("/dev/mapper/control", os.O_RDWR, 0)
}

// devArg is the device as "major:minor", so device-mapper doesn't have to
// resolve a /dev/disk/by-* link.
func devArg(dev string) (string, error) {
	var st unix.Stat_t
	if err := unix.Stat(dev, &st); err != nil {
		return "", err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFBLK {
		return "", fmt.Errorf("%s is not a block device", dev)
	}
	return fmt.Sprintf("%d:%d", unix.Major(uint64(st.Rdev)), unix.Minor(uint64(st.Rdev))), nil
}

// Open creates the read-only dm-verity device name over dev and returns its
// device node (/dev/dm-N).
func Open(name, dev string, p Params) (string, error) {
	if err := p.Validate(); err != nil {
		return "", err
	}
	if err := checkName(name); err != nil {
		return "", err
	}
	d, err := devArg(dev)
	if err != nil {
		return "", err
	}
	ctl, err := control()
	if err != nil {
		return "", err
	}
	defer ctl.Close()

	if err := ioctl(ctl, dmDevCreate, header(name, dmReadonlyFlag, nil)); err != nil {
		return "", fmt.Errorf("creating %s: %w", name, err)
	}
	fail := func(what string, err error) (string, error) {
		_ = remove(ctl, name)
		return "", fmt.Errorf("%s %s: %w", what, name, err)
	}
	if err := ioctl(ctl, dmTableLoad, header(name, dmReadonlyFlag, target(p.Sectors(), "verity", p.Table(d)))); err != nil {
		return fail("loading the verity table of", err)
	}
	buf := header(name, 0, nil) // DM_DEV_SUSPEND without DM_SUSPEND_FLAG resumes
	if err := ioctl(ctl, dmDevSuspend, buf); err != nil {
		return fail("activating", err)
	}
	enc := binary.LittleEndian.Uint64(buf[40:])
	minor := (enc & 0xff) | ((enc >> 12) & 0xfff00)
	node := fmt.Sprintf("/dev/dm-%d", minor)
	for i := 0; i < 50; i++ { // devtmpfs creates the node; it may take a moment
		if _, err := os.Stat(node); err == nil {
			return node, nil
		}
		time.Sleep(20 * time.Millisecond)
	}
	return fail("waiting for the device node of", errors.New(node+" didn't appear"))
}

// Close removes the device name.
func Close(name string) error {
	if err := checkName(name); err != nil {
		return err
	}
	ctl, err := control()
	if err != nil {
		return err
	}
	defer ctl.Close()
	if err := remove(ctl, name); err != nil {
		return fmt.Errorf("removing %s: %w", name, err)
	}
	return nil
}

// remove retries while the device is busy: udev probes a device briefly
// after it appears or is unmounted (dmsetup --retry).
func remove(ctl *os.File, name string) error {
	for i := 0; ; i++ {
		err := ioctl(ctl, dmDevRemove, header(name, 0, nil))
		if !errors.Is(err, unix.EBUSY) || i == 25 {
			return err
		}
		time.Sleep(200 * time.Millisecond)
	}
}
