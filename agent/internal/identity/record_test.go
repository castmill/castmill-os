package identity

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestRecordRoundTrip(t *testing.T) {
	k := seq(0)
	r := NewRecord(k, nil, PCID(k), Fingerprint{UUID: "aa", MAC: "bb"})
	for _, b := range [][]byte{r.MarshalEFI(), r.MarshalDisk()} {
		got, err := ParseRecord(b)
		if err != nil {
			t.Fatal(err)
		}
		if !got.Same(r) {
			t.Fatalf("got %+v, want %+v", got, r)
		}
		if len(b) >= 1024 {
			t.Fatalf("record of %d bytes", len(b))
		}
	}
	s := seq(0x20)
	pi := NewRecord(RootFromSecret(s), s, PCID(RootFromSecret(s)), Fingerprint{})
	pi.OTP = &OTPState{State: OTPDamaged, RowsSHA256: "ab"}
	got, err := ParseRecord(pi.MarshalDisk())
	if err != nil || got.OTP == nil || got.OTP.State != OTPDamaged {
		t.Fatalf("%+v %v", got, err)
	}
	if b := pi.MarshalEFI(); len(b) >= 1024 || strings.Contains(string(b), "otp") {
		t.Fatalf("EFI record: %s", b)
	}
}

func TestRecordRefused(t *testing.T) {
	k := seq(0)
	good := NewRecord(k, nil, PCID(k), Fingerprint{})
	mod := func(f func(*Record)) []byte {
		r := good
		f(&r)
		b, _ := json.Marshal(r)
		return b
	}
	s := seq(0x20)
	cases := map[string]struct {
		b    []byte
		want error
	}{
		"bad check":              {mod(func(r *Record) { r.Check = append([]byte{}, r.Check...); r.Check[0] ^= 1 }), ErrInvalid},
		"other pc_id":            {mod(func(r *Record) { r.PCID = "00000000000000000000000000000000" }), ErrInvalid},
		"short root":             {mod(func(r *Record) { r.K = r.K[:16] }), ErrInvalid},
		"v0":                     {mod(func(r *Record) { r.V = 0 }), ErrInvalid},
		"newer":                  {[]byte(`{"v":2,"whatever":true}`), ErrNewerRecord},
		"truncated":              {good.MarshalEFI()[:20], ErrInvalid},
		"not json":               {[]byte("garbage"), ErrInvalid},
		"secret of another root": {mod(func(r *Record) { r.S = s }), ErrInvalid},
	}
	for name, c := range cases {
		if _, err := ParseRecord(c.b); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
	// A secret with its own root is fine.
	pk := RootFromSecret(s)
	if _, err := ParseRecord(NewRecord(pk, s, PCID(pk), Fingerprint{}).MarshalEFI()); err != nil {
		t.Fatal(err)
	}
}
