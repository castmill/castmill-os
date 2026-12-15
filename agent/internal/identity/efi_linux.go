package identity

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// FS_IMMUTABLE_FL (linux/fs.h); not in x/sys.
const fsImmutableFL = 0x10

type sysEFI struct{}

func (sysEFI) mounted(dir string) error {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return err
	}
	if uint32(st.Type) != uint32(unix.EFIVARFS_MAGIC) {
		return errors.New("not mounted")
	}
	return nil
}

// setImmutable needs CAP_LINUX_IMMUTABLE.
func (sysEFI) setImmutable(path string, on bool) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	fd := int(f.Fd())
	flags, err := unix.IoctlGetUint32(fd, unix.FS_IOC_GETFLAGS)
	if err != nil {
		return err
	}
	want := flags &^ fsImmutableFL
	if on {
		want |= fsImmutableFL
	}
	if want == flags {
		return nil
	}
	return unix.IoctlSetPointerInt(fd, unix.FS_IOC_SETFLAGS, int(want))
}

// MountEFIVars mounts efivarfs at dir unless it is mounted there already.
// castmill-identity.service does this in its own mount namespace
// (PrivateMounts=yes), after castmill-efivars-off.service removed the
// system-wide mount.
func MountEFIVars(dir string) error {
	if (sysEFI{}).mounted(dir) == nil {
		return nil
	}
	if err := unix.Mount("efivarfs", dir, "efivarfs", unix.MS_NOSUID|unix.MS_NOEXEC|unix.MS_NODEV, ""); err != nil {
		return fmt.Errorf("mount efivarfs at %s: %w", dir, err)
	}
	return nil
}
