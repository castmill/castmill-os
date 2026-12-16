package identity

import (
	"bytes"
	"errors"
	"fmt"
)

// What a read of a store found.
type readState int

const (
	stNone    readState = iota // no such store here, or not used (pi_otp off, development image)
	stAbsent                   // confirmed empty
	stValid                    // a usable record (EFI) or secret (OTP)
	stInvalid                  // present but unusable
	stNewer                    // a record of a newer release
	stError                    // couldn't be read
)

// HWRead is what the hardware store held.
type HWRead struct {
	State   readState
	Rec     *Record // EFI
	Secret  []byte  // OTP: S
	RowsSHA string  // OTP: hash of the rows
	Err     error
}

// DiskRead is what the disk copy held.
type DiskRead struct {
	State readState
	Rec   *Record
	Err   error
}

// classify maps a store's error to a state.
func classify(err error) readState {
	switch {
	case err == nil:
		return stValid
	case errors.Is(err, ErrNoStore):
		return stNone
	case errors.Is(err, ErrAbsent):
		return stAbsent
	case errors.Is(err, ErrNewerRecord):
		return stNewer
	case errors.Is(err, ErrInvalid):
		return stInvalid
	}
	return stError
}

// Inputs of Decide.
type Inputs struct {
	HW     HWRead
	OTP    bool // HW is the Pi's OTP, not an EFI variable
	Disk   DiskRead
	Board  Fingerprint
	Legacy string // the legacy machine ID, "" if none or invalid
	// NewRoot makes a fresh root; s is the OTP secret on a Raspberry Pi
	// (K = RootFromSecret(s)), nil elsewhere.
	NewRoot func() (k, s []byte, err error)
}

// Decision is the root to use and what to do about it.
type Decision struct {
	Rec       *Record // nil: no identity until a retry succeeds
	Source    string
	SourceErr string
	// RewriteDisk: save Rec as the disk copy.
	RewriteDisk bool
	// HWPending: the hardware store could take Rec: it is empty, or (the
	// clone tripwire) holds another board's record, which persist replaces.
	HWPending bool
	// Lookup: a Pi root from OTP with no disk copy or legacy ID; pc_id is
	// HMAC(K) until Castmill's host lookup settles it.
	Lookup bool
	// Retry: a store couldn't be read; try again later.
	Retry bool
	// Fresh: Rec has not yet been saved in any store.
	Fresh bool
}

// Decide picks the root (ADR-0016 decision 1, "identity init"). It never
// creates a fresh root because a store couldn't be read or holds a record
// it can't use: only stores confirmed empty, or a record from another
// board, lead to a fresh root.
func Decide(in Inputs) Decision {
	hw, disk := in.HW, in.Disk
	diskOK := disk.State == stValid
	hwErr := ""
	if hw.Err != nil && hw.State != stAbsent && hw.State != stNone {
		hwErr = hw.Err.Error()
	}

	if in.OTP && hw.State == stValid {
		// The disk copy may mark these rows damaged, or hold the root the
		// rows should have: without it, the rows can't be trusted.
		switch disk.State {
		case stError:
			return Decision{SourceErr: "disk copy: " + disk.Err.Error(), Retry: true}
		case stNewer:
			return Decision{SourceErr: "disk copy: " + disk.Err.Error()}
		}
		// A disk copy that marked these rows damaged wins over them.
		if diskOK && disk.Rec.OTP != nil && disk.Rec.OTP.State == OTPDamaged && disk.Rec.OTP.RowsSHA256 == hw.RowsSHA {
			return Decision{Rec: disk.Rec, Source: SourceOTPDamaged}
		}
		// Rows that differ from this board's disk copy hold another secret:
		// a write that was interrupted before the disk copy was saved (rows
		// partly burnt), or one by something else (the firmware mailbox,
		// /dev/vcio, can burn rows without the service). Adopting them would
		// hand the device a root someone else may know, or a broken one, and
		// lose the old one. Keep the disk copy; rows are adopted only when
		// there is no disk copy (a reinstall, or an integrator's device key).
		if diskOK && !OtherBoard(disk.Rec.FP, in.Board) && !bytes.Equal(disk.Rec.S, hw.Secret) {
			src := SourceData
			if disk.Rec.OTP != nil && disk.Rec.OTP.State == OTPDamaged {
				src = SourceOTPDamaged
			}
			return Decision{Rec: disk.Rec, Source: src, SourceErr: "OTP rows differ from the disk copy's secret (an interrupted write, or written outside the service)"}
		}
		k := RootFromSecret(hw.Secret)
		pc, lookup := PCID(k), false
		switch {
		case diskOK && bytes.Equal(disk.Rec.K, k):
			pc = disk.Rec.PCID
		case disk.State == stAbsent && in.Legacy != "" && in.Legacy != pc:
			pc = in.Legacy
		default:
			lookup = true
		}
		r := NewRecord(k, hw.Secret, pc, in.Board)
		if diskOK && bytes.Equal(disk.Rec.K, k) {
			r.FP = disk.Rec.FP
		}
		r.OTP = &OTPState{State: OTPOK, RowsSHA256: hw.RowsSHA}
		// An unsettled pc_id isn't saved: the next boot asks again, and
		// adopt writes the disk copy once Castmill's lookup settled it.
		return Decision{Rec: &r, Source: SourceOTP, RewriteDisk: !lookup && rewritable(disk, r), Lookup: lookup}
	}

	if !in.OTP && hw.State == stValid {
		if !OtherBoard(hw.Rec.FP, in.Board) {
			if disk.State == stError {
				return Decision{Rec: hw.Rec, Source: SourceEFI, SourceErr: "disk copy: " + disk.Err.Error(), Retry: true}
			}
			return Decision{Rec: hw.Rec, Source: SourceEFI, RewriteDisk: rewritable(disk, *hw.Rec)}
		}
		// Clone tripwire: the variable was made on another board (NVRAM
		// copied from a "golden" unit). Ignored; the disk copy decides, and
		// the variable is replaced by this root once persist allows it.
		d := decideDisk(in, true)
		if d.Rec != nil && d.Source == SourceData && d.RewriteDisk {
			d.Source = SourceEFIRecreated
		}
		d.HWPending = d.Rec != nil
		return d
	}

	switch hw.State {
	case stInvalid, stNewer, stError:
		// Never a fresh root: the hardware may hold this device's root.
		if diskOK && !OtherBoard(disk.Rec.FP, in.Board) {
			if disk.Rec.OTP != nil && disk.Rec.OTP.State == OTPDamaged {
				return Decision{Rec: disk.Rec, Source: SourceOTPDamaged, SourceErr: hwErr, Retry: hw.State == stError}
			}
			return Decision{Rec: disk.Rec, Source: SourceData, SourceErr: hwErr, Retry: hw.State == stError}
		}
		if disk.State == stError {
			hwErr += "; disk copy: " + disk.Err.Error()
		}
		return Decision{SourceErr: hwErr, Retry: hw.State == stError || disk.State == stError}
	}
	// Absent, or no hardware store.
	return decideDisk(in, false)
}

// decideDisk decides from the disk copy alone; the hardware store is empty,
// missing or ignored.
func decideDisk(in Inputs, tripped bool) Decision {
	disk := in.Disk
	pending := in.HW.State == stAbsent && !tripped
	switch disk.State {
	case stValid:
		if !OtherBoard(disk.Rec.FP, in.Board) {
			if disk.Rec.OTP != nil && disk.Rec.OTP.State == OTPDamaged {
				return Decision{Rec: disk.Rec, Source: SourceOTPDamaged}
			}
			// On a Pi only a record with its secret can go to OTP.
			return Decision{Rec: disk.Rec, Source: SourceData, HWPending: pending && (!in.OTP || disk.Rec.S != nil)}
		}
		// The disk moved here from another board: a fresh root, and the
		// legacy machine ID on it is the other board's.
		return fresh(in, false, pending)
	case stInvalid, stNewer, stError:
		msg := disk.Err.Error()
		return Decision{SourceErr: "disk copy: " + msg, Retry: disk.State == stError}
	}
	// No disk copy.
	return fresh(in, disk.State == stAbsent, pending)
}

func fresh(in Inputs, adoptLegacy, pending bool) Decision {
	k, s, err := in.NewRoot()
	if err != nil {
		return Decision{SourceErr: fmt.Sprintf("new root: %v", err), Retry: true}
	}
	pc := PCID(k)
	if adoptLegacy && in.Legacy != "" {
		pc = in.Legacy
	}
	r := NewRecord(k, s, pc, in.Board)
	return Decision{Rec: &r, Source: SourceData, RewriteDisk: true, HWPending: pending, Fresh: true}
}

// rewritable: the disk copy should be replaced by r. A copy from a newer
// release, or one that can't be read, is left alone.
func rewritable(disk DiskRead, r Record) bool {
	switch disk.State {
	case stNewer, stError:
		return false
	case stValid:
		return !disk.Rec.Same(r) || !sameOTP(disk.Rec.OTP, r.OTP)
	}
	return true
}

func sameOTP(a, b *OTPState) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}
