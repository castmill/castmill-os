//go:build !linux

package identity

import "errors"

var errNotLinux = errors.New("not supported on this system")

type sysEFI struct{}

func (sysEFI) mounted(string) error                    { return errNotLinux }
func (sysEFI) setImmutable(path string, on bool) error { return errNotLinux }

// MountEFIVars is Linux only.
func MountEFIVars(string) error { return errNotLinux }
