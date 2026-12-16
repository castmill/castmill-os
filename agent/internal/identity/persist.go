package identity

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/castmill/castmill-os/agent/internal/api"
	"github.com/castmill/castmill-os/agent/internal/health"
	"github.com/castmill/castmill-os/agent/internal/state"
)

// Gates are what Castmill says about writing the root to hardware (its
// login answer). They reach the service through the agent, so they are a
// safety gate, not a security boundary: the kernel refuses OTP writes
// until the image sets dtparam=nvmem_priv_rw.
type Gates struct {
	Persist    bool `json:"persist"`     // Castmill has accepted this PC's host key
	OTPAllowed bool `json:"otp_allowed"` // the organization allows OTP writes
}

// bootedSlot is RAUC's bootname of the booted slot, from the kernel command
// line (GRUB and the Pi's tryboot both set rauc.slot=).
func bootedSlot(sysRoot string) string {
	b, _ := os.ReadFile(filepath.Join(sysRoot, "proc/cmdline"))
	for _, f := range strings.Fields(string(b)) {
		if v, ok := strings.CutPrefix(f, "rauc.slot="); ok {
			return v
		}
	}
	return ""
}

// committed reports whether the booted slot is committed: known, and not
// on a trial boot. An update state that can't be read is never committed:
// the agent owns the file, and what it holds must not open the gate.
func (s *Service) committed() (bool, string) {
	booted := bootedSlot(s.Cfg.SysRoot)
	if booted == "" {
		return false, "the booted slot is unknown"
	}
	upd := state.Update{State: api.UpdateIdle}
	b, err := ReadSmallFile(filepath.Join(s.Cfg.StateDir, "update.json"))
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return false, "update state unreadable: " + err.Error()
	default:
		if err := json.Unmarshal(b, &upd); err != nil {
			return false, "update state unreadable: " + err.Error()
		}
	}
	if health.OnTrial(upd, booted) {
		return false, "the booted slot isn't committed"
	}
	return true, ""
}

// Persist writes the root to the hardware store if everything allows it:
// Castmill's gates, a production image, a committed slot, and a store that
// is empty, already holds this root, or (EFI only) holds a record made on
// another board, which the clone tripwire ignored. It returns the stores
// written and, if none was, why. The OTP rows are written at most once.
func (s *Service) Persist(g Gates) (written []string, reason string, err error) {
	switch {
	case !g.Persist:
		return nil, "Castmill hasn't asked for it", nil
	case s.Cfg.Dev:
		return nil, "development image", nil
	}
	// Outside the lock: the file is the agent's.
	if ok, why := s.committed(); !ok {
		return nil, why, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rec == nil {
		return nil, "", errors.New("no identity")
	}
	if s.pi() {
		return s.persistOTP(g)
	}
	return s.persistEFI()
}

func (s *Service) persistEFI() ([]string, string, error) {
	b, err := s.efi.Read()
	foreign := false // the variable holds another board's record
	switch {
	case errors.Is(err, ErrNoStore):
		return nil, "no EFI variables on this device", nil
	case err == nil:
		r, perr := ParseRecord(b)
		if perr != nil {
			return nil, "the EFI variable holds a record this release can't use: " + perr.Error(), nil
		}
		if !bytes.Equal(r.K, s.rec.K) {
			// Only a record from another board (NVRAM copied from a
			// "golden" unit) is replaced; this board's is never lost.
			if !OtherBoard(r.FP, ReadFingerprint(s.Cfg.SysRoot, false)) {
				return nil, "the EFI variable holds another root", nil
			}
			foreign = true
		}
		if bytes.Equal(b, s.rec.MarshalEFI()) {
			s.source, s.hwPending = SourceEFI, false
			return nil, "already stored", nil
		}
	case !errors.Is(err, ErrAbsent):
		return nil, "", err
	}
	if err := s.efi.Write(s.rec.MarshalEFI()); err != nil {
		return nil, "", err
	}
	s.source, s.hwPending = SourceEFI, false
	if foreign {
		s.Log.Info("foreign EFI record replaced", "variable", s.efi.Name)
	} else {
		s.Log.Info("root written to the EFI variable", "variable", s.efi.Name)
	}
	return []string{"efi"}, "", nil
}

func (s *Service) persistOTP(g Gates) ([]string, string, error) {
	r := s.rec
	switch {
	case !g.OTPAllowed:
		return nil, "Castmill doesn't allow OTP writes", nil
	case !s.usesOTP():
		return nil, "pi_otp is off", nil
	case r.OTP != nil && r.OTP.State == OTPDamaged:
		return nil, "the OTP rows are damaged", nil
	case r.S == nil:
		return nil, "the root has no OTP secret", nil
	}
	if s.otp == nil {
		p, err := s.findOTP(s.Cfg.SysRoot)
		if err != nil {
			return nil, "", err
		}
		s.otp = &OTPStore{Path: p}
	}
	cur, sha, err := s.otp.Read()
	switch {
	case err == nil && bytes.Equal(cur, r.S):
		s.source, s.hwPending = SourceOTP, false
		return nil, "already stored", nil
	case err == nil:
		return nil, "the OTP rows hold another secret", nil
	case !errors.Is(err, ErrAbsent):
		return nil, "", err
	}
	sha, err = s.otp.WriteOnce(r.S)
	saved := *r
	switch {
	case errors.Is(err, ErrDamaged):
		saved.OTP = &OTPState{State: OTPDamaged, RowsSHA256: sha}
		s.source = SourceOTPDamaged
	case err != nil:
		return nil, "", err
	default:
		saved.OTP = &OTPState{State: OTPOK, RowsSHA256: sha}
		s.source = SourceOTP
	}
	s.rec, s.hwPending = &saved, false
	if derr := WriteDisk(s.Cfg.DataDir, s.diskName(), saved); derr != nil {
		s.Log.Error("disk copy not saved after the OTP write", "err", derr)
		if err == nil {
			err = derr
		}
	}
	if errors.Is(err, ErrDamaged) {
		s.Log.Error("OTP write failed; running on the disk copy", "rows_sha256", sha)
		return nil, "", err
	}
	s.Log.Info("root written to the OTP rows")
	return []string{"otp"}, "", err
}
