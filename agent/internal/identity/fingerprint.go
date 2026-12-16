package identity

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Fingerprint identifies the board a record was made on: hashes of the
// SMBIOS system UUID, the board serial and the onboard NIC's MAC (on a
// Raspberry Pi, the serial and eth0's MAC). An empty field is unknown,
// including values that are placeholders shared by many boards.
type Fingerprint struct {
	UUID   string `json:"uuid,omitempty"`
	Serial string `json:"serial,omitempty"`
	MAC    string `json:"mac,omitempty"`
}

// Values that boards and VMs share: never evidence of which board this is.
var placeholders = map[string]bool{
	"default string": true, "to be filled by o.e.m.": true, "system serial number": true,
	"0123456789": true, "123456789": true, "none": true, "not specified": true,
	"not applicable": true, "n/a": true, "unknown": true, "invalid": true,
	"52:54:00:12:34:56": true, // QEMU's default MAC
	// AMI's default system UUID, which many unrelated boards report.
	"03000200-0400-0500-0006-000700080009": true,
}

func placeholder(v string) bool {
	v = strings.ToLower(v)
	if v == "" || placeholders[v] {
		return true
	}
	// An all-zero or all-F UUID, serial or MAC.
	digits := strings.NewReplacer("-", "", ":", "", " ", "").Replace(v)
	return digits == "" || strings.Trim(digits, "0") == "" || strings.Trim(digits, "f") == ""
}

func fpHash(field, value string) string {
	value = strings.TrimSpace(strings.TrimRight(value, "\x00\n"))
	if placeholder(value) {
		return ""
	}
	h := sha256.Sum256([]byte("castmill-os/fp/v1|" + field + "|" + strings.ToLower(value)))
	return hex.EncodeToString(h[:8])
}

func readTrim(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(strings.TrimRight(string(b), "\x00\n"))
}

// ReadFingerprint reads the board's fingerprint under sysRoot.
func ReadFingerprint(sysRoot string, pi bool) Fingerprint {
	p := func(rel string) string { return filepath.Join(sysRoot, rel) }
	if pi {
		return Fingerprint{
			Serial: fpHash("serial", readTrim(p("sys/firmware/devicetree/base/serial-number"))),
			MAC:    fpHash("mac", nicMAC(sysRoot, "eth0")),
		}
	}
	return Fingerprint{
		UUID:   fpHash("uuid", readTrim(p("sys/class/dmi/id/product_uuid"))),
		Serial: fpHash("serial", readTrim(p("sys/class/dmi/id/board_serial"))),
		MAC:    fpHash("mac", nicMAC(sysRoot, "")),
	}
}

// nicMAC is the permanent MAC of the named interface, or with name empty of
// the onboard NIC: a wired Ethernet interface with a burnt-in address
// (addr_assign_type 0, so a randomized MAC never counts) that isn't on USB,
// the lowest device path first. Wireless interfaces never count: which
// interfaces exist when the service starts depends on probe order, and a
// Wi-Fi MAC recorded on one boot must not be compared with a wired one on
// the next.
func nicMAC(sysRoot, name string) string {
	type nic struct{ dev, mac string }
	var nics []nic
	ifaces, _ := filepath.Glob(filepath.Join(sysRoot, "sys/class/net/*"))
	for _, i := range ifaces {
		if name != "" && filepath.Base(i) != name {
			continue
		}
		if readTrim(filepath.Join(i, "type")) != "1" || readTrim(filepath.Join(i, "addr_assign_type")) != "0" {
			continue
		}
		dev, err := filepath.EvalSymlinks(filepath.Join(i, "device"))
		if err != nil || strings.Contains(dev, "/usb") {
			continue
		}
		_, werr := os.Stat(filepath.Join(i, "wireless"))
		_, perr := os.Stat(filepath.Join(i, "phy80211"))
		if werr == nil || perr == nil {
			continue
		}
		nics = append(nics, nic{dev: dev, mac: readTrim(filepath.Join(i, "address"))})
	}
	sort.Slice(nics, func(a, b int) bool { return nics[a].dev < nics[b].dev })
	if len(nics) == 0 {
		return ""
	}
	return nics[0].mac
}

// Mismatches counts the fields known in both fingerprints and those of them
// that differ.
func Mismatches(a, b Fingerprint) (mismatch, comparable int) {
	for _, f := range [][2]string{{a.UUID, b.UUID}, {a.Serial, b.Serial}, {a.MAC, b.MAC}} {
		if f[0] == "" || f[1] == "" {
			continue
		}
		comparable++
		if f[0] != f[1] {
			mismatch++
		}
	}
	return mismatch, comparable
}

// OtherBoard reports whether a record made on board a is from another board
// than b: two known values differ, or the only value both know is the UUID
// or the serial and it differs. One replaced part (a new NIC) of three known
// values isn't another board, and neither is a MAC alone: a NIC that
// probed late, or was swapped, must never cost the device its root.
func OtherBoard(a, b Fingerprint) bool {
	m, c := Mismatches(a, b)
	if m >= 2 {
		return true
	}
	if c != 1 || m != 1 {
		return false
	}
	return (a.UUID != "" && b.UUID != "") || (a.Serial != "" && b.Serial != "")
}
