//go:build !linux

package identity

import "net"

// peerUID: no peer credentials here, so nobody is served.
func peerUID(*net.UnixConn) (int, error) { return -1, errNotLinux }
