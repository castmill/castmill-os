package identity

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

var (
	board    = Fingerprint{UUID: "u1", Serial: "s1", MAC: "m1"}
	another  = Fingerprint{UUID: "u2", Serial: "s2", MAC: "m2"}
	legacyID = "0123456789abcdef0123456789abcdef"
)

func rec(k []byte, fp Fingerprint) *Record {
	r := NewRecord(k, nil, PCID(k), fp)
	return &r
}

func piRec(s []byte, fp Fingerprint) *Record {
	k := RootFromSecret(s)
	r := NewRecord(k, s, PCID(k), fp)
	return &r
}

func freshRoot(called *bool) func() ([]byte, []byte, error) {
	return func() ([]byte, []byte, error) {
		*called = true
		return seq(0x80), nil, nil
	}
}

func TestDecideEFI(t *testing.T) {
	efiRec, diskRec, otherRec := rec(seq(1), board), rec(seq(1), board), rec(seq(2), board)
	ioErr := errors.New("EIO")
	cases := []struct {
		name   string
		hw     HWRead
		disk   DiskRead
		legacy string
		// want
		k         []byte // nil: no identity
		source    string
		pcid      string
		rewrite   bool
		pending   bool
		retry     bool
		fresh     bool
		sourceErr bool
	}{
		{name: "valid variable, same disk copy", hw: HWRead{State: stValid, Rec: efiRec}, disk: DiskRead{State: stValid, Rec: diskRec},
			k: seq(1), source: SourceEFI},
		{name: "valid variable, no disk copy", hw: HWRead{State: stValid, Rec: efiRec}, disk: DiskRead{State: stAbsent},
			k: seq(1), source: SourceEFI, rewrite: true},
		{name: "valid variable wins over another disk copy", hw: HWRead{State: stValid, Rec: efiRec}, disk: DiskRead{State: stValid, Rec: otherRec},
			k: seq(1), source: SourceEFI, rewrite: true},
		{name: "valid variable, newer disk copy kept", hw: HWRead{State: stValid, Rec: efiRec}, disk: DiskRead{State: stNewer, Err: ErrNewerRecord},
			k: seq(1), source: SourceEFI},
		{name: "valid variable, disk read error", hw: HWRead{State: stValid, Rec: efiRec}, disk: DiskRead{State: stError, Err: ioErr},
			k: seq(1), source: SourceEFI, sourceErr: true, retry: true},
		{name: "one replaced part is the same board", hw: HWRead{State: stValid, Rec: rec(seq(1), Fingerprint{UUID: "u1", Serial: "s1", MAC: "mX"})},
			disk: DiskRead{State: stAbsent}, k: seq(1), source: SourceEFI, rewrite: true},
		{name: "clone tripwire, matching disk copy", hw: HWRead{State: stValid, Rec: rec(seq(9), another)}, disk: DiskRead{State: stValid, Rec: diskRec},
			k: seq(1), source: SourceData, pending: true},
		{name: "clone tripwire, no disk copy", hw: HWRead{State: stValid, Rec: rec(seq(9), another)}, disk: DiskRead{State: stAbsent},
			legacy: legacyID, fresh: true, source: SourceEFIRecreated, rewrite: true, pending: true, pcid: legacyID},
		// Placeholder DMI values: only the MAC is known, and another NIC
		// (one that probed late, or a new one) never costs the root.
		{name: "placeholders, only the MAC changed: variable kept", hw: HWRead{State: stValid, Rec: rec(seq(1), Fingerprint{MAC: "m0"})},
			disk: DiskRead{State: stValid, Rec: rec(seq(1), Fingerprint{MAC: "m0"})}, k: seq(1), source: SourceEFI},
		{name: "placeholders, only the MAC changed: disk copy kept", hw: HWRead{State: stAbsent, Err: ErrAbsent},
			disk: DiskRead{State: stValid, Rec: rec(seq(1), Fingerprint{MAC: "m0"})}, k: seq(1), source: SourceData, pending: true},
		{name: "placeholders don't trip", hw: HWRead{State: stValid, Rec: rec(seq(1), Fingerprint{MAC: "m1"})}, disk: DiskRead{State: stAbsent},
			k: seq(1), source: SourceEFI, rewrite: true},
		{name: "absent, matching disk copy", hw: HWRead{State: stAbsent, Err: ErrAbsent}, disk: DiskRead{State: stValid, Rec: diskRec},
			k: seq(1), source: SourceData, pending: true},
		{name: "absent, disk moved here", hw: HWRead{State: stAbsent, Err: ErrAbsent}, disk: DiskRead{State: stValid, Rec: rec(seq(1), another)},
			legacy: legacyID, fresh: true, source: SourceData, rewrite: true, pending: true},
		{name: "absent, nothing: legacy ID adopted", hw: HWRead{State: stAbsent, Err: ErrAbsent}, disk: DiskRead{State: stAbsent},
			legacy: legacyID, fresh: true, source: SourceData, rewrite: true, pending: true, pcid: legacyID},
		{name: "absent, invalid disk copy kept", hw: HWRead{State: stAbsent, Err: ErrAbsent}, disk: DiskRead{State: stInvalid, Err: ErrInvalid},
			legacy: legacyID, sourceErr: true},
		{name: "no EFI, invalid disk copy kept", hw: HWRead{State: stNone}, disk: DiskRead{State: stInvalid, Err: ErrInvalid},
			sourceErr: true},
		{name: "clone tripwire, invalid disk copy kept", hw: HWRead{State: stValid, Rec: rec(seq(9), another)}, disk: DiskRead{State: stInvalid, Err: ErrInvalid},
			sourceErr: true},
		{name: "valid variable replaces invalid disk copy", hw: HWRead{State: stValid, Rec: efiRec}, disk: DiskRead{State: stInvalid, Err: ErrInvalid},
			k: seq(1), source: SourceEFI, rewrite: true},
		{name: "absent, newer disk copy", hw: HWRead{State: stAbsent, Err: ErrAbsent}, disk: DiskRead{State: stNewer, Err: ErrNewerRecord},
			sourceErr: true},
		{name: "absent, disk unreadable", hw: HWRead{State: stAbsent, Err: ErrAbsent}, disk: DiskRead{State: stError, Err: ioErr},
			sourceErr: true, retry: true},
		{name: "read error, matching disk copy", hw: HWRead{State: stError, Err: ioErr}, disk: DiskRead{State: stValid, Rec: diskRec},
			k: seq(1), source: SourceData, retry: true, sourceErr: true},
		{name: "read error, nothing else: never fresh", hw: HWRead{State: stError, Err: ioErr}, disk: DiskRead{State: stAbsent},
			legacy: legacyID, retry: true, sourceErr: true},
		{name: "read error, disk moved: never fresh", hw: HWRead{State: stError, Err: ioErr}, disk: DiskRead{State: stValid, Rec: rec(seq(1), another)},
			retry: true, sourceErr: true},
		{name: "invalid variable: never fresh", hw: HWRead{State: stInvalid, Err: ErrInvalid}, disk: DiskRead{State: stAbsent}, sourceErr: true},
		{name: "invalid variable, matching disk copy", hw: HWRead{State: stInvalid, Err: ErrInvalid}, disk: DiskRead{State: stValid, Rec: diskRec},
			k: seq(1), source: SourceData, sourceErr: true},
		{name: "newer variable: never fresh", hw: HWRead{State: stNewer, Err: ErrNewerRecord}, disk: DiskRead{State: stAbsent}, sourceErr: true},
		{name: "invalid variable, disk read error", hw: HWRead{State: stInvalid, Err: ErrInvalid}, disk: DiskRead{State: stError, Err: ioErr},
			sourceErr: true, retry: true},
		{name: "newer variable, disk read error", hw: HWRead{State: stNewer, Err: ErrNewerRecord}, disk: DiskRead{State: stError, Err: ioErr},
			sourceErr: true, retry: true},
		{name: "no EFI, matching disk copy", hw: HWRead{State: stNone}, disk: DiskRead{State: stValid, Rec: diskRec},
			k: seq(1), source: SourceData},
		{name: "no EFI, nothing", hw: HWRead{State: stNone}, disk: DiskRead{State: stAbsent},
			fresh: true, source: SourceData, rewrite: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			called := false
			d := Decide(Inputs{HW: c.hw, Disk: c.disk, Board: board, Legacy: c.legacy, NewRoot: freshRoot(&called)})
			if called != c.fresh {
				t.Errorf("fresh root made: %v", called)
			}
			want := c.k
			if c.fresh {
				want = seq(0x80)
			}
			switch {
			case want == nil && d.Rec != nil:
				t.Fatalf("identity %x", d.Rec.K)
			case want != nil && (d.Rec == nil || !bytes.Equal(d.Rec.K, want)):
				t.Fatalf("decision %+v", d)
			}
			if d.Source != c.source || d.RewriteDisk != c.rewrite || d.HWPending != c.pending || d.Retry != c.retry ||
				(d.SourceErr != "") != c.sourceErr {
				t.Errorf("decision %+v", d)
			}
			if d.Rec != nil {
				pc := c.pcid
				if pc == "" {
					pc = PCID(d.Rec.K)
				}
				if d.Rec.PCID != pc {
					t.Errorf("pc_id %s, want %s", d.Rec.PCID, pc)
				}
			}
		})
	}
}

func TestDecideOTP(t *testing.T) {
	s, s2 := seq(0x20), seq(0x40)
	sha := rowsSHA(s)
	damaged := piRec(s2, board)
	damaged.OTP = &OTPState{State: OTPDamaged, RowsSHA256: sha}
	legacyRec := NewRecord(RootFromSecret(s), s, legacyID, board)
	okRec := piRec(s2, board)
	okRec.OTP = &OTPState{State: OTPOK, RowsSHA256: rowsSHA(s2)}
	// Rows of a write interrupted after half the rows: valid, not zero.
	half := append(append([]byte{}, s2[:16]...), make([]byte, 16)...)
	cases := []struct {
		name      string
		hw        HWRead
		disk      DiskRead
		legacy    string
		k         []byte // nil: no identity
		source    string
		pcid      string
		rewrite   bool
		pending   bool
		retry     bool
		sourceErr bool
		lookup    bool
	}{
		// No disk copy and no legacy ID: pc_id waits for Castmill's lookup.
		{name: "rows, no disk copy", hw: HWRead{State: stValid, Secret: s, RowsSHA: sha}, disk: DiskRead{State: stAbsent},
			k: RootFromSecret(s), source: SourceOTP, lookup: true},
		{name: "rows, no disk copy, legacy ID", hw: HWRead{State: stValid, Secret: s, RowsSHA: sha}, disk: DiskRead{State: stAbsent},
			legacy: legacyID, k: RootFromSecret(s), source: SourceOTP, rewrite: true, pcid: legacyID},
		{name: "rows, previously persisted provisional ID", hw: HWRead{State: stValid, Secret: s, RowsSHA: sha}, disk: DiskRead{State: stAbsent},
			legacy: PCID(RootFromSecret(s)), k: RootFromSecret(s), source: SourceOTP, lookup: true},
		{name: "rows, disk copy of this root keeps its pc_id", hw: HWRead{State: stValid, Secret: s, RowsSHA: sha},
			disk: DiskRead{State: stValid, Rec: &legacyRec}, k: RootFromSecret(s), source: SourceOTP, rewrite: true, pcid: legacyID},
		{name: "damaged with the same hash: the disk copy", hw: HWRead{State: stValid, Secret: s, RowsSHA: sha},
			disk: DiskRead{State: stValid, Rec: damaged}, k: RootFromSecret(s2), source: SourceOTPDamaged},
		{name: "damaged with another hash: the disk copy", hw: HWRead{State: stValid, Secret: s, RowsSHA: "other"},
			disk: DiskRead{State: stValid, Rec: damaged}, k: RootFromSecret(s2), source: SourceOTPDamaged, sourceErr: true},
		// Rows burnt through the firmware mailbox, not by the service: the
		// disk copy's root stays, and isn't overwritten.
		{name: "rows changed outside the service", hw: HWRead{State: stValid, Secret: s, RowsSHA: sha},
			disk: DiskRead{State: stValid, Rec: piRec(s2, board)}, k: RootFromSecret(s2), source: SourceData, sourceErr: true},
		{name: "rows differ from a disk copy marked ok", hw: HWRead{State: stValid, Secret: s, RowsSHA: sha},
			disk: DiskRead{State: stValid, Rec: okRec}, k: RootFromSecret(s2), source: SourceData, sourceErr: true},
		{name: "write interrupted before the disk copy was saved", hw: HWRead{State: stValid, Secret: half, RowsSHA: rowsSHA(half)},
			disk: DiskRead{State: stValid, Rec: piRec(s2, board)}, k: RootFromSecret(s2), source: SourceData, sourceErr: true},
		{name: "rows, disk copy from another board", hw: HWRead{State: stValid, Secret: s, RowsSHA: sha},
			disk: DiskRead{State: stValid, Rec: piRec(s2, another)}, k: RootFromSecret(s), source: SourceOTP, lookup: true},
		{name: "rows, invalid disk copy", hw: HWRead{State: stValid, Secret: s, RowsSHA: sha},
			disk: DiskRead{State: stInvalid, Err: ErrInvalid}, k: RootFromSecret(s), source: SourceOTP, lookup: true},
		// The disk copy may mark the rows damaged: no root until it is read.
		{name: "rows, disk copy unreadable", hw: HWRead{State: stValid, Secret: s, RowsSHA: sha},
			disk: DiskRead{State: stError, Err: errors.New("EIO")}, sourceErr: true, retry: true},
		{name: "rows, newer disk copy", hw: HWRead{State: stValid, Secret: s, RowsSHA: sha},
			disk: DiskRead{State: stNewer, Err: ErrNewerRecord}, sourceErr: true},
		{name: "zero rows, disk copy", hw: HWRead{State: stAbsent, Err: ErrAbsent}, disk: DiskRead{State: stValid, Rec: piRec(s2, board)},
			k: RootFromSecret(s2), source: SourceData, pending: true},
		{name: "zero rows, damaged disk copy", hw: HWRead{State: stAbsent, Err: ErrAbsent}, disk: DiskRead{State: stValid, Rec: damaged},
			k: RootFromSecret(s2), source: SourceOTPDamaged},
		{name: "zero rows, disk copy without a secret", hw: HWRead{State: stAbsent, Err: ErrAbsent}, disk: DiskRead{State: stValid, Rec: rec(seq(1), board)},
			k: seq(1), source: SourceData},
		{name: "zero rows, invalid disk copy kept", hw: HWRead{State: stAbsent, Err: ErrAbsent}, disk: DiskRead{State: stInvalid, Err: ErrInvalid},
			sourceErr: true},
		{name: "OTP disabled, invalid disk copy kept", hw: HWRead{State: stNone}, disk: DiskRead{State: stInvalid, Err: ErrInvalid},
			sourceErr: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := Decide(Inputs{HW: c.hw, OTP: true, Disk: c.disk, Board: board, Legacy: c.legacy,
				NewRoot: func() ([]byte, []byte, error) { t.Fatal("fresh root"); return nil, nil, nil }})
			if d.Retry != c.retry || (d.SourceErr != "") != c.sourceErr || d.Lookup != c.lookup {
				t.Errorf("decision %+v", d)
			}
			if c.k == nil {
				if d.Rec != nil {
					t.Fatalf("identity %x", d.Rec.K)
				}
				return
			}
			if d.Rec == nil || !bytes.Equal(d.Rec.K, c.k) || d.Source != c.source || d.RewriteDisk != c.rewrite || d.HWPending != c.pending {
				t.Fatalf("decision %+v", d)
			}
			pc := c.pcid
			if pc == "" {
				pc = PCID(d.Rec.K)
			}
			if d.Rec.PCID != pc {
				t.Errorf("pc_id %s, want %s", d.Rec.PCID, pc)
			}
			if c.source == SourceOTP && (!bytes.Equal(d.Rec.S, c.hw.Secret) || d.Rec.OTP == nil || d.Rec.OTP.State != OTPOK) {
				t.Errorf("record %+v", d.Rec)
			}
		})
	}
	// Read error: never fresh.
	d := Decide(Inputs{HW: HWRead{State: stError, Err: errors.New("EIO")}, OTP: true, Disk: DiskRead{State: stAbsent}, Board: board,
		NewRoot: func() ([]byte, []byte, error) { t.Fatal("fresh root"); return nil, nil, nil }})
	if d.Rec != nil || !d.Retry {
		t.Fatalf("%+v", d)
	}
}

// testService is a service over a fake system root.
func testService(t *testing.T, cfg Config) (*Service, *fakeEFI) {
	t.Helper()
	root := t.TempDir()
	cfg.SysRoot = root
	cfg.DataDir = filepath.Join(root, "data/castmill/identity")
	cfg.StateDir = filepath.Join(root, "data/castmill/state")
	if cfg.Origin == "" {
		cfg.Origin = "https://castmill.net"
	}
	os.MkdirAll(cfg.StateDir, 0o755)
	if !isPi(cfg.Machine) {
		os.MkdirAll(filepath.Join(root, "sys/firmware/efi/efivars"), 0o755)
	}
	s := New(cfg, quiet)
	fe := &fakeEFI{immutable: map[string]bool{}}
	s.efi.ops = fe
	return s, fe
}

func TestServiceInit(t *testing.T) {
	s, _ := testService(t, Config{Machine: "genericx86-64"})
	write(t, filepath.Join(s.Cfg.StateDir, "machine-id"), legacyID+"\n")
	s.Init(t.Context())
	info := s.Info()
	if info.PCID != legacyID || info.Source != SourceData || !info.HWPending || info.PCIDMismatch {
		t.Fatalf("%+v", info)
	}
	st, err := os.Stat(filepath.Join(s.Cfg.DataDir, DiskProd))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("disk copy: %v %v", st, err)
	}
	if st, _ := os.Stat(s.Cfg.DataDir); st.Mode().Perm() != 0o700 {
		t.Fatalf("identity directory %v", st.Mode())
	}
	// The next boot finds the same root.
	k := s.rec.K
	s2 := New(s.Cfg, quiet)
	s2.efi.ops = &fakeEFI{immutable: map[string]bool{}}
	s2.Init(t.Context())
	if !bytes.Equal(s2.rec.K, k) || s2.Info().Source != SourceData {
		t.Fatal("another root on the next boot")
	}
	// The machine ID changed by hand: reported, nothing changed.
	write(t, filepath.Join(s.Cfg.StateDir, "machine-id"), "ffffffffffffffffffffffffffffffff\n")
	if !s2.Info().PCIDMismatch {
		t.Fatal("mismatch not reported")
	}
	// A link at machine-id is not followed.
	os.Remove(filepath.Join(s.Cfg.StateDir, "machine-id"))
	write(t, filepath.Join(t.TempDir(), "x"), legacyID)
	if err := os.Symlink(filepath.Join(t.TempDir(), "x"), filepath.Join(s.Cfg.StateDir, "machine-id")); err != nil {
		t.Fatal(err)
	}
	if s2.legacyID() != "" {
		t.Fatal("followed a link")
	}
}

func TestServiceEFIUnreadable(t *testing.T) {
	s, fe := testService(t, Config{Machine: "genericx86-64"})
	fe.notMounted = true
	s.Init(t.Context())
	info := s.Info()
	if info.PCID != "" || info.SourceError == "" {
		t.Fatalf("%+v", info)
	}
	if _, err := os.Stat(filepath.Join(s.Cfg.DataDir, DiskProd)); err == nil {
		t.Fatal("a fresh root while the EFI store was unreadable")
	}
	if _, err := s.Keys("Virtual-1"); err == nil {
		t.Fatal("keys without an identity")
	}
}

func TestServiceInvalidDiskKept(t *testing.T) {
	for _, cfg := range []Config{
		{Machine: "genericx86-64"},
		{Machine: "raspberrypi5", PiOTP: "off"},
	} {
		t.Run(cfg.Machine, func(t *testing.T) {
			s, _ := testService(t, cfg)
			path := filepath.Join(s.Cfg.DataDir, DiskProd)
			write(t, path, "invalid root")
			if s.initOnce() {
				t.Fatal("invalid disk copy should not be retried as an I/O error")
			}
			if info := s.Info(); info.PCID != "" || info.SourceError == "" {
				t.Fatalf("unexpected identity: %+v", info)
			}
			b, err := os.ReadFile(path)
			if err != nil || string(b) != "invalid root" {
				t.Fatalf("disk copy changed: %q, %v", b, err)
			}
		})
	}
}

func TestServiceFreshRootNotExposedUntilSaved(t *testing.T) {
	s, _ := testService(t, Config{Machine: "genericx86-64"})
	path := filepath.Join(s.Cfg.DataDir, DiskProd)
	oldOpen := openFile
	openFile = func(name string, flag int, perm os.FileMode) (*os.File, error) {
		f, err := oldOpen(name, flag, perm)
		if name == path && errors.Is(err, os.ErrNotExist) {
			// Simulate a competing directory appearing after the read.
			if e := os.MkdirAll(path, 0o700); e != nil {
				t.Fatal(e)
			}
		}
		return f, err
	}
	t.Cleanup(func() { openFile = oldOpen })

	if !s.initOnce() {
		t.Fatal("disk save failure must be retried")
	}
	if info := s.Info(); info.PCID != "" || info.SourceError == "" || info.HWPending {
		t.Fatalf("unsaved root exposed: %+v", info)
	}
	if _, err := s.Keys("Virtual-1"); err == nil {
		t.Fatal("keys exposed before the root was saved")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	openFile = oldOpen
	if s.initOnce() {
		t.Fatal("successful save should not need a retry")
	}
	info := s.Info()
	if info.PCID == "" || info.SourceError != "" {
		t.Fatalf("saved root not available: %+v", info)
	}
	r, err := ReadDisk(s.Cfg.DataDir, DiskProd)
	if err != nil || r.PCID != info.PCID || !r.Same(*s.rec) {
		t.Fatalf("saved root differs from identity: %+v, %v", r, err)
	}
}

func TestServiceRetriesHardwareDiskRepair(t *testing.T) {
	for _, machine := range []string{"genericx86-64", "raspberrypi5"} {
		t.Run(machine, func(t *testing.T) {
			s, _ := testService(t, Config{Machine: machine})
			if machine == "genericx86-64" {
				r := rec(seq(1), Fingerprint{})
				write(t, s.efi.path(), "\x07\x00\x00\x00"+string(r.MarshalEFI()))
			} else {
				o := newOTP(t, append(secretToRows(seq(0x20)), make([]byte, 32)...))
				s.findOTP = func(string) (string, error) { return o.Path, nil }
				write(t, filepath.Join(s.Cfg.StateDir, "machine-id"), legacyID)
			}
			path := filepath.Join(s.Cfg.DataDir, DiskProd)
			oldOpen := openFile
			openFile = func(name string, flag int, perm os.FileMode) (*os.File, error) {
				f, err := oldOpen(name, flag, perm)
				if name == path && errors.Is(err, os.ErrNotExist) {
					if e := os.MkdirAll(path, 0o700); e != nil {
						t.Fatal(e)
					}
				}
				return f, err
			}
			t.Cleanup(func() { openFile = oldOpen })
			if !s.initOnce() {
				t.Fatal("disk repair failure must be retried")
			}
			first := s.Info()
			if first.PCID == "" || first.SourceError == "" {
				t.Fatalf("hardware identity unavailable or error missing: %+v", first)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			openFile = oldOpen
			if s.initOnce() {
				t.Fatal("successful repair should not retry")
			}
			r, err := ReadDisk(s.Cfg.DataDir, DiskProd)
			if err != nil || r.PCID != first.PCID || s.Info().SourceError != "" {
				t.Fatalf("repair failed: %+v, %v", s.Info(), err)
			}
		})
	}
}

func TestServiceEFIDiskReadRetry(t *testing.T) {
	s, _ := testService(t, Config{Machine: "genericx86-64"})
	r := rec(seq(1), Fingerprint{})
	write(t, s.efi.path(), "\x07\x00\x00\x00"+string(r.MarshalEFI()))
	path := filepath.Join(s.Cfg.DataDir, DiskProd)
	oldOpen := openFile
	openFile = func(name string, flag int, perm os.FileMode) (*os.File, error) {
		if name == path {
			return nil, errors.New("EIO")
		}
		return oldOpen(name, flag, perm)
	}
	t.Cleanup(func() { openFile = oldOpen })
	if !s.initOnce() || s.Info().PCID != r.PCID || s.Info().SourceError == "" {
		t.Fatalf("read error not reported with EFI identity: %+v", s.Info())
	}
	openFile = oldOpen
	if s.initOnce() || s.Info().SourceError != "" {
		t.Fatalf("disk repair did not recover: %+v", s.Info())
	}
	disk, err := ReadDisk(s.Cfg.DataDir, DiskProd)
	if err != nil || !disk.Same(*r) {
		t.Fatalf("disk copy not restored: %+v %v", disk, err)
	}
}

func TestServiceInvalidHardwareDiskReadRetry(t *testing.T) {
	for _, hardware := range []string{"invalid", `{"v":2}`} {
		t.Run(hardware, func(t *testing.T) {
			s, _ := testService(t, Config{Machine: "genericx86-64"})
			write(t, s.efi.path(), "\x07\x00\x00\x00"+hardware)
			r := rec(seq(1), Fingerprint{})
			if err := WriteDisk(s.Cfg.DataDir, DiskProd, *r); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(s.Cfg.DataDir, DiskProd)
			oldOpen := openFile
			openFile = func(name string, flag int, perm os.FileMode) (*os.File, error) {
				if name == path {
					return nil, errors.New("EIO")
				}
				return oldOpen(name, flag, perm)
			}
			t.Cleanup(func() { openFile = oldOpen })
			if !s.initOnce() || s.Info().PCID != "" || !strings.Contains(s.Info().SourceError, "EIO") {
				t.Fatalf("disk error not retried: %+v", s.Info())
			}
			openFile = oldOpen
			if s.initOnce() || s.Info().PCID != r.PCID || s.Info().SourceError == "" {
				t.Fatalf("disk root not recovered: %+v", s.Info())
			}
			b, err := os.ReadFile(s.efi.path())
			if err != nil || string(b) != "\x07\x00\x00\x00"+hardware {
				t.Fatalf("hardware record changed: %q, %v", b, err)
			}
		})
	}
}

// Development images never open the production variable or disk copy.
func TestServiceDevNames(t *testing.T) {
	s, _ := testService(t, Config{Machine: "genericx86-64", Dev: true})
	poisonVar := filepath.Join(s.Cfg.SysRoot, "sys/firmware/efi/efivars", VarProd)
	write(t, poisonVar, "\x07\x00\x00\x00poison")
	write(t, filepath.Join(s.Cfg.DataDir, DiskProd), "poison")
	opens := fakeOpen(t, nil, nil)
	s.Init(t.Context())
	if opened(*opens, VarProd) || slices.Contains(*opens, filepath.Join(s.Cfg.DataDir, DiskProd)) {
		t.Fatalf("opened a production store: %v", *opens)
	}
	if !opened(*opens, VarDev) || !opened(*opens, DiskDev) {
		t.Fatalf("development stores not read: %v", *opens)
	}
	if b, _ := os.ReadFile(filepath.Join(s.Cfg.DataDir, DiskProd)); string(b) != "poison" {
		t.Fatal("production disk copy changed")
	}
	if _, err := os.Stat(filepath.Join(s.Cfg.DataDir, DiskDev)); err != nil {
		t.Fatal(err)
	}
	if s.Info().PCID == "" {
		t.Fatal("no identity")
	}
}

// pi_otp = off, and development images, never read OTP.
func TestServiceOTPOff(t *testing.T) {
	for _, cfg := range []Config{{Machine: "raspberrypi5", PiOTP: "off"}, {Machine: "raspberrypi5", Dev: true}} {
		s, _ := testService(t, cfg)
		s.findOTP = func(string) (string, error) { t.Fatal("OTP device looked up"); return "", nil }
		s.Init(t.Context())
		if s.rec == nil || s.rec.S == nil || s.source != SourceData {
			t.Fatalf("%+v: %+v %s", cfg, s.rec, s.source)
		}
		if w, _, _ := s.Persist(Gates{Persist: true, OTPAllowed: true}); len(w) != 0 {
			t.Fatal("OTP written")
		}
	}
}

func TestServicePi(t *testing.T) {
	s, _ := testService(t, Config{Machine: "raspberrypi5"})
	// No OTP device on a Pi 5 is an error, never "absent".
	s.Init(t.Context())
	if s.rec != nil || s.sourceErr == "" {
		t.Fatalf("%+v %s", s.rec, s.sourceErr)
	}
	s, _ = testService(t, Config{Machine: "raspberrypi5"})
	o := newOTP(t, nil)
	s.findOTP = func(string) (string, error) { return o.Path, nil }
	s.Init(t.Context())
	if s.rec == nil || len(s.rec.S) != 32 || !bytes.Equal(RootFromSecret(s.rec.S), s.rec.K) || s.source != SourceData || !s.hwPending {
		t.Fatalf("%+v %s", s.rec, s.source)
	}
}

func TestServicePiProvisionalIDAcrossBoots(t *testing.T) {
	s, _ := testService(t, Config{Machine: "raspberrypi5"})
	secret := seq(0x20)
	o := newOTP(t, append(secretToRows(secret), make([]byte, 32)...))
	s.findOTP = func(string) (string, error) { return o.Path, nil }
	for boot := 0; boot < 2; boot++ {
		if s.initOnce() {
			t.Fatal("unexpected retry")
		}
		info := s.Info()
		if !info.PCIDLookup || info.PCID != PCID(RootFromSecret(secret)) {
			t.Fatalf("boot %d settled provisional ID: %+v", boot, info)
		}
		if _, err := os.Stat(filepath.Join(s.Cfg.DataDir, DiskProd)); !os.IsNotExist(err) {
			t.Fatalf("boot %d saved unsettled record: %v", boot, err)
		}
		// An older agent may have persisted the provisional value.
		write(t, filepath.Join(s.Cfg.StateDir, "machine-id"), info.PCID)
		s = New(s.Cfg, quiet)
		s.findOTP = func(string) (string, error) { return o.Path, nil }
	}
}

// The OTP driver is a module udev loads: the first read waits for it.
func TestServicePiWaitsForOTP(t *testing.T) {
	defer func(w time.Duration) { otpWait = w }(otpWait)
	otpWait = 5 * time.Second
	s, _ := testService(t, Config{Machine: "raspberrypi5"})
	o := newOTP(t, nil)
	tries := 0
	s.findOTP = func(string) (string, error) {
		if tries++; tries < 3 {
			return "", errors.New("no device yet")
		}
		return o.Path, nil
	}
	s.Init(t.Context())
	if s.rec == nil || s.sourceErr != "" || tries != 3 {
		t.Fatalf("%+v %q after %d tries", s.rec, s.sourceErr, tries)
	}
}

// A failed efivarfs mount is tried again before the next read.
func TestServiceEFIRemount(t *testing.T) {
	s, fe := testService(t, Config{Machine: "genericx86-64"})
	fe.notMounted = true
	mounts := 0
	s.mountEFI = func(string) error {
		if mounts++; mounts > 1 {
			fe.notMounted = false
			return nil
		}
		return errors.New("EBUSY")
	}
	if !s.initOnce() || s.rec != nil {
		t.Fatal("no retry after a failed mount")
	}
	if s.initOnce() || s.rec == nil || mounts != 2 {
		t.Fatalf("not mounted again: %d mounts, %+v", mounts, s.rec)
	}
}

// pi_otp from a USB stick applies while the service runs.
func TestServicePiOTPLive(t *testing.T) {
	piOTP := "auto"
	s, _ := testService(t, Config{Machine: "raspberrypi5",
		Settings: func() (string, string) { return piOTP, "https://castmill.net" }})
	o := newOTP(t, nil)
	s.findOTP = func(string) (string, error) { return o.Path, nil }
	s.Init(t.Context())
	committedSlot(t, s)
	piOTP = "off"
	if w, reason, _ := s.Persist(Gates{Persist: true, OTPAllowed: true}); len(w) != 0 || reason != "pi_otp is off" {
		t.Fatalf("written with pi_otp off: %v %q", w, reason)
	}
	if hw := s.readHW(); hw.State != stNone {
		t.Fatalf("OTP read with pi_otp off: %+v", hw)
	}
}
