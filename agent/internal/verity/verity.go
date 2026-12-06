// Package verity sets up dm-verity devices for the RAUC post-install
// handlers (ADR-0011): they read the slot RAUC has just written through
// verity, so a block changed after the write fails the read instead of
// being copied to the boot partition. It talks to device-mapper directly,
// so cryptsetup and libdevmapper stay out of the image.
package verity

import (
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
)

// BlockSize is the data and hash block size of Castmill OS slots.
const BlockSize = 4096

// Params describe a slot image with its hash tree appended (meta-oe's
// image_types_verity: no superblock, the tree starts right after the data).
type Params struct {
	RootHash   string // hex
	Salt       string // hex
	DataBlocks uint64 // of BlockSize
}

var hexRE = regexp.MustCompile(`^[0-9a-f]+$`)

// Validate checks the parameters before they go into a device-mapper table.
func (p Params) Validate() error {
	if len(p.RootHash) != 64 || !hexRE.MatchString(p.RootHash) {
		return fmt.Errorf("root hash must be 64 lowercase hex digits (sha256)")
	}
	if p.Salt != "-" {
		if _, err := hex.DecodeString(p.Salt); err != nil || p.Salt == "" || !hexRE.MatchString(p.Salt) {
			return fmt.Errorf("salt must be lowercase hex")
		}
	}
	if p.DataBlocks == 0 {
		return fmt.Errorf("data blocks must be > 0")
	}
	return nil
}

// Sectors is the size of the verified device in 512-byte sectors.
func (p Params) Sectors() uint64 { return p.DataBlocks * (BlockSize / 512) }

// Table is the dm-verity target line for dev, the device holding both the
// data and the hash tree. A corrupted block fails the read (no restart: the
// handler must fail, not reboot the device).
func (p Params) Table(dev string) string {
	return fmt.Sprintf("1 %s %s %d %d %d %d sha256 %s %s",
		dev, dev, BlockSize, BlockSize, p.DataBlocks, p.DataBlocks, p.RootHash, p.Salt)
}

// NamePrefix starts the name of every device Open creates and Close removes,
// so a wrong name can't remove another device-mapper device (the root's, a
// volume of some other tool).
const NamePrefix = "castmill-"

const maxNameLen = 128 // DM_NAME_LEN

func checkName(name string) error {
	if !strings.HasPrefix(name, NamePrefix) || len(name) == len(NamePrefix) || len(name) >= maxNameLen ||
		strings.ContainsAny(name, "/ ") {
		return fmt.Errorf("invalid device name %q (%s<name>)", name, NamePrefix)
	}
	return nil
}
