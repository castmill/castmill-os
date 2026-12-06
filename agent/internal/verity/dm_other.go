//go:build !linux

package verity

import "errors"

var errUnsupported = errors.New("dm-verity needs Linux")

// Open is only available on Linux.
func Open(name, dev string, p Params) (string, error) { return "", errUnsupported }

// Close is only available on Linux.
func Close(name string) error { return errUnsupported }
