package identity

import (
	"bytes"
	"crypto/hmac"
	"encoding/json"
	"fmt"
)

// RecordVersion is the record format this release writes and reads. A
// record with a higher v was written by a newer release (before a
// rollback): it is never used, overwritten or replaced.
const RecordVersion = 1

// Record is the root as the EFI variable and the disk copy hold it.
type Record struct {
	V     int    `json:"v"`
	K     []byte `json:"k"`
	S     []byte `json:"s,omitempty"` // the OTP secret K comes from (Raspberry Pi)
	PCID  string `json:"pc_id"`
	Check []byte `json:"check"`
	// FP is the board the record was made on.
	FP Fingerprint `json:"fp"`
	// OTP: what this device's OTP rows hold. Disk copy only.
	OTP *OTPState `json:"otp,omitempty"`
}

// OTP states on the disk copy.
const (
	OTPOK      = "ok"      // the rows hold S
	OTPDamaged = "damaged" // a write failed; RowsSHA256 is what the rows held then
)

// OTPState is what the disk copy knows about the OTP rows.
type OTPState struct {
	State      string `json:"state"`
	RowsSHA256 string `json:"rows_sha256,omitempty"`
}

// NewRecord makes a version 1 record. s is nil except on a Raspberry Pi.
func NewRecord(k, s []byte, pcID string, fp Fingerprint) Record {
	return Record{V: RecordVersion, K: k, S: s, PCID: pcID, Check: check(k, pcID), FP: fp}
}

// ParseRecord decodes and checks a record. It returns ErrNewerRecord for a
// v above RecordVersion and an error wrapping ErrInvalid for anything else
// that can't be used.
func ParseRecord(b []byte) (Record, error) {
	var head struct {
		V *int `json:"v"`
	}
	if err := json.Unmarshal(b, &head); err != nil {
		return Record{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if head.V != nil && *head.V > RecordVersion {
		return Record{}, fmt.Errorf("%w (v=%d)", ErrNewerRecord, *head.V)
	}
	var r Record
	if err := json.Unmarshal(b, &r); err != nil {
		return Record{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if err := r.valid(); err != nil {
		return Record{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	return r, nil
}

func (r Record) valid() error {
	switch {
	case r.V != RecordVersion:
		return fmt.Errorf("version %d", r.V)
	case len(r.K) != 32:
		return fmt.Errorf("root of %d bytes", len(r.K))
	case !ValidPCID(r.PCID):
		return fmt.Errorf("pc_id %q", r.PCID)
	case !hmac.Equal(r.Check, check(r.K, r.PCID)):
		return fmt.Errorf("check failed")
	case r.S != nil && (len(r.S) != 32 || !bytes.Equal(RootFromSecret(r.S), r.K)):
		return fmt.Errorf("root doesn't come from its OTP secret")
	}
	return nil
}

// Same reports whether two records hold the same root, ID and board.
func (r Record) Same(o Record) bool {
	return r.V == o.V && bytes.Equal(r.K, o.K) && bytes.Equal(r.S, o.S) && r.PCID == o.PCID && r.FP == o.FP
}

// MarshalEFI is the record as the EFI variable holds it (no OTP state).
func (r Record) MarshalEFI() []byte {
	r.OTP = nil
	b, _ := json.Marshal(r)
	return b
}

// MarshalDisk is the record as the disk copy holds it.
func (r Record) MarshalDisk() []byte {
	b, _ := json.Marshal(r)
	return append(b, '\n')
}
