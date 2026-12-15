package identity

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Config of the identity service.
type Config struct {
	SysRoot  string // "/"
	DataDir  string // the disk copy's directory, /data/castmill/identity
	StateDir string // the agent's state, /data/castmill/state (machine-id, update.json)
	Dev      bool   // a development image: its own store names, no OTP
	PiOTP    string // castmill.conf [identity] pi_otp: "auto" (default) or "off"
	Machine  string // agent.toml device.machine
	Origin   string // the Castmill URL the kiosk loads, for signed messages
	// Settings, if set, returns PiOTP and Origin as they are now: a USB
	// stick can change them while the service runs. It is called before
	// each read of the hardware store, each persist and each signature.
	Settings func() (piOTP, origin string)
}

// Service holds the root and answers the agent (server.go).
type Service struct {
	Cfg Config
	Log *slog.Logger

	efi *EFIStore
	otp *OTPStore
	// findOTP finds the OTP device (FindOTP; tests replace it).
	findOTP   func(sysRoot string) (string, error)
	otpWaited bool
	// mountEFI mounts efivarfs (MountEFIVars, set by MountEFI; nil in
	// tests).
	mountEFI func(dir string) error

	mu        sync.Mutex
	rec       *Record
	source    string
	sourceErr string
	hwPending bool
	lookup    bool // Decision.Lookup
}

// New sets up a service for cfg.
func New(cfg Config, log *slog.Logger) *Service {
	if cfg.SysRoot == "" {
		cfg.SysRoot = "/"
	}
	return &Service{Cfg: cfg, Log: log, efi: NewEFIStore(cfg.SysRoot, varName(cfg.Dev)), findOTP: FindOTP}
}

func varName(dev bool) string {
	if dev {
		return VarDev
	}
	return VarProd
}

func (s *Service) diskName() string {
	if s.Cfg.Dev {
		return DiskDev
	}
	return DiskProd
}

func (s *Service) pi() bool { return isPi(s.Cfg.Machine) }

// settings returns pi_otp ("auto" unless a file set it; always "off" on
// development images) and the Castmill origin, as they are now.
func (s *Service) settings() (piOTP, origin string) {
	piOTP, origin = s.Cfg.PiOTP, s.Cfg.Origin
	if s.Cfg.Settings != nil {
		piOTP, origin = s.Cfg.Settings()
	}
	switch {
	case s.Cfg.Dev:
		piOTP = "off"
	case piOTP == "":
		piOTP = "auto"
	}
	return piOTP, origin
}

// usesOTP: the Pi's OTP rows are read (never on development images). Any
// value but "auto" counts as off.
func (s *Service) usesOTP() bool {
	piOTP, _ := s.settings()
	return s.pi() && piOTP == "auto" && !s.Cfg.Dev
}

// otpWait is how long readHW waits for the OTP device at the first read:
// its driver is a module that udev loads, maybe after the service starts.
var otpWait = 10 * time.Second

// readHW reads this device's hardware store.
func (s *Service) readHW() HWRead {
	if s.pi() {
		if !s.usesOTP() {
			return HWRead{State: stNone}
		}
		if s.otp == nil {
			p, err := s.findOTP(s.Cfg.SysRoot)
			for end := time.Now().Add(otpWait); err != nil && !s.otpWaited && time.Now().Before(end); {
				time.Sleep(250 * time.Millisecond)
				p, err = s.findOTP(s.Cfg.SysRoot)
			}
			s.otpWaited = true
			if err != nil {
				// A Pi 5 always has it: missing is an error, not "absent".
				return HWRead{State: stError, Err: err}
			}
			s.otp = &OTPStore{Path: p}
		}
		sec, sha, err := s.otp.Read()
		st := classify(err)
		if st == stNone {
			st = stError
		}
		return HWRead{State: st, Secret: sec, RowsSHA: sha, Err: err}
	}
	if s.mountEFI != nil && s.efi.check() != nil {
		// Mounted at start, unless that failed: a retry may succeed.
		if err := s.mountEFI(s.efi.Dir); err != nil {
			s.Log.Warn("efivarfs", "err", err)
		}
	}
	b, err := s.efi.Read()
	if err != nil {
		return HWRead{State: classify(err), Err: fmt.Errorf("EFI variable: %w", err)}
	}
	r, err := ParseRecord(b)
	if err != nil {
		return HWRead{State: classify(err), Err: fmt.Errorf("EFI variable: %w", err)}
	}
	return HWRead{State: stValid, Rec: &r}
}

func (s *Service) readDisk() DiskRead {
	r, err := ReadDisk(s.Cfg.DataDir, s.diskName())
	if err != nil {
		return DiskRead{State: classify(err), Err: err}
	}
	return DiskRead{State: stValid, Rec: &r}
}

// MountEFI mounts efivarfs in the service's mount namespace, now and
// again before a read if it isn't mounted then. Only on devices that booted
// through UEFI.
func (s *Service) MountEFI() {
	if _, err := os.Stat(filepath.Dir(s.efi.Dir)); err != nil {
		return
	}
	s.mountEFI = MountEFIVars
	if err := MountEFIVars(s.efi.Dir); err != nil {
		// The EFI store then reports an error, never "absent".
		s.Log.Error("efivarfs", "err", err)
	}
}

// ReadSmallFile reads a file of at most 64 KiB that something less trusted
// than the service can replace (the agent owns /data/castmill/state and
// its configuration): never through a link, never from a FIFO or a device,
// never without limit.
func ReadSmallFile(path string) ([]byte, error) {
	f, err := openFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil {
		return nil, err
	} else if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: not a regular file", path)
	}
	b, err := io.ReadAll(io.LimitReader(f, maxSmallFile+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxSmallFile {
		return nil, fmt.Errorf("%s: larger than %d bytes", path, maxSmallFile)
	}
	return b, nil
}

const maxSmallFile = 64 << 10

// legacyID is the agent's machine ID (before this release, the only ID),
// if it is a valid one in a regular file.
func (s *Service) legacyID() string {
	f, err := openFile(filepath.Join(s.Cfg.StateDir, "machine-id"), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return ""
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return ""
	}
	b := make([]byte, 64)
	n, _ := f.Read(b)
	if id := strings.TrimSpace(string(b[:n])); ValidPCID(id) {
		return id
	}
	return ""
}

// newRoot makes a fresh root: K at random, or on a Raspberry Pi a secret S
// (a valid P-256 private key, so the firmware's crypto services can use it
// from OTP) with K = RootFromSecret(S).
func (s *Service) newRoot() (k, sec []byte, err error) {
	if s.pi() {
		key, err := ecdh.P256().GenerateKey(rand.Reader)
		if err != nil {
			return nil, nil, err
		}
		sec = key.Bytes()
		return RootFromSecret(sec), sec, nil
	}
	k = make([]byte, 32)
	_, err = rand.Read(k)
	return k, nil, err
}

// initOnce reads the stores, decides and saves the disk copy. It reports
// whether to try again.
func (s *Service) initOnce() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	in := Inputs{HW: s.readHW(), OTP: s.pi(), Disk: s.readDisk(),
		Board: ReadFingerprint(s.Cfg.SysRoot, s.pi()), Legacy: s.legacyID(), NewRoot: s.newRoot}
	d := Decide(in)
	if d.Rec != nil && d.RewriteDisk {
		if err := WriteDisk(s.Cfg.DataDir, s.diskName(), *d.Rec); err != nil {
			msg := "disk copy not saved: " + err.Error()
			if d.SourceErr != "" {
				msg = d.SourceErr + "; " + msg
			}
			d.SourceErr = msg
			// Don't expose a fresh root that could be lost on restart or
			// replaced by a retry before it has been saved anywhere.
			if d.Fresh {
				d.Rec, d.Source, d.HWPending, d.Lookup = nil, "", false, false
				d.Retry = true
			}
		}
	}
	if d.Rec == nil && s.rec != nil {
		// A retry that failed again: keep what is in use.
		s.sourceErr = d.SourceErr
		return d.Retry
	}
	s.rec, s.source, s.sourceErr, s.hwPending, s.lookup = d.Rec, d.Source, d.SourceErr, d.HWPending, d.Lookup
	if d.Rec != nil {
		s.Log.Info("identity", "pc_id", d.Rec.PCID, "source", d.Source, "error", d.SourceErr)
		if legacy := in.Legacy; legacy != "" && legacy != d.Rec.PCID {
			s.Log.Warn("the agent's machine ID differs from the root's pc_id; unchanged in this release",
				"machine_id", legacy, "pc_id", d.Rec.PCID)
		}
	} else {
		s.Log.Error("no identity", "error", d.SourceErr)
	}
	return d.Retry
}

// Init decides the root. If a store couldn't be read it keeps trying in
// the background (30 s, doubling up to 10 min) until ctx ends.
func (s *Service) Init(ctx context.Context) {
	if !s.initOnce() {
		return
	}
	go func() {
		wait := 30 * time.Second
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
			if !s.initOnce() {
				return
			}
			wait = min(2*wait, 10*time.Minute)
		}
	}()
}

// root returns the record in use.
func (s *Service) root() (*Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rec == nil {
		if s.sourceErr != "" {
			return nil, errors.New("no identity: " + s.sourceErr)
		}
		return nil, errors.New("no identity")
	}
	return s.rec, nil
}
