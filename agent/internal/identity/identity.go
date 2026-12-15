// Package identity is the device identity of Castmill OS (ADR-0016): a
// 32-byte root K held in a hardware store (an EFI variable on x86 and the
// VM, the OTP private key rows on a Raspberry Pi 5) with a copy on /data,
// and the keys derived from it.
//
// Only "castmill-agent identity" (castmill-identity.service, root) uses
// this package to read or write the stores. It holds K in memory, never
// writes a private key anywhere, and answers the agent over a Unix socket
// (server.go). The agent uses Client.
package identity

import (
	"errors"
	"regexp"
)

// GUID is the vendor GUID of Castmill OS's EFI variables. Never change it:
// it names the variables already written on devices.
const GUID = "6afb9387-c4f6-4083-a48c-f3b7b8a6d6fb"

// Store names. Development images use their own, so that they never read,
// create or overwrite the root of a production image on the same hardware.
const (
	VarProd  = "CastmillIdentity-" + GUID
	VarDev   = "CastmillIdentityDev-" + GUID
	DiskProd = "root"
	DiskDev  = "root-dev"
)

// Labels of the values derived from K and S. A new derivation is a new
// label; these never change.
const (
	LabelRoot  = "castmill-os/root/v1"      // K = HMAC-SHA256(S, LabelRoot) on a Pi
	LabelPC    = "castmill-os/pc/v1"        // pc_id of a fresh root
	LabelCheck = "castmill-os/store-ok/v1|" // + pc_id (hex): a record's check
)

// DefaultSocket is where castmill-identity.service listens
// (RuntimeDirectory=castmill-identity).
const DefaultSocket = "/run/castmill-identity/socket"

// Where the root in use came from (hardware_info's id_source).
const (
	SourceEFI          = "efi"           // the EFI variable
	SourceOTP          = "otp"           // the Pi's OTP rows
	SourceData         = "data"          // only the copy on /data: lost with a reinstall
	SourceEFIRecreated = "efi_recreated" // the EFI variable belonged to another board: a fresh root
	SourceOTPDamaged   = "otp_damaged"   // a write to OTP failed: the copy on /data, for good
)

// Errors of the stores. ErrAbsent is the only "nothing there": any other
// error never leads to a fresh root.
var (
	ErrAbsent      = errors.New("not present")
	ErrNoStore     = errors.New("no such store on this device")
	ErrInvalid     = errors.New("invalid record")
	ErrNewerRecord = errors.New("record written by a newer release")
	ErrDamaged     = errors.New("OTP rows read back differ from what was written")
)

var hex32 = regexp.MustCompile(`^[0-9a-f]{32}$`)

// ValidPCID reports whether s has the form of a pc_id and of the legacy
// machine ID: 32 lower-case hex digits.
func ValidPCID(s string) bool { return hex32.MatchString(s) }
