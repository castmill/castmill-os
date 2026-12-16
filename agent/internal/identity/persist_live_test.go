package identity

import (
	"bytes"
	"errors"
	"testing"
)

func TestPersistOTPDiscoversAfterOptIn(t *testing.T) {
	mode := "off"
	s, _ := testService(t, Config{Machine: "raspberrypi5", Settings: func() (string, string) { return mode, "" }})
	o := newOTP(t, nil)
	calls := 0
	unavailable := errors.New("OTP unavailable")
	s.findOTP = func(string) (string, error) {
		calls++
		if calls == 1 {
			return "", unavailable
		}
		return o.Path, nil
	}
	s.Init(t.Context())
	committedSlot(t, s)
	all := Gates{Persist: true, OTPAllowed: true}
	if _, reason, err := s.Persist(all); err != nil || reason != "pi_otp is off" || calls != 0 {
		t.Fatalf("off: %q, %v, %d discoveries", reason, err, calls)
	}
	mode = "auto"
	if _, reason, err := s.Persist(Gates{Persist: true}); err != nil || reason == "" || calls != 0 {
		t.Fatalf("not allowed: %q, %v, %d discoveries", reason, err, calls)
	}
	if w, _, err := s.Persist(all); len(w) != 0 || !errors.Is(err, unavailable) {
		t.Fatalf("unavailable: %v, %v", w, err)
	}
	if w, _, err := s.Persist(all); err != nil || len(w) != 1 || w[0] != "otp" || calls != 2 {
		t.Fatalf("retry: %v, %v, %d discoveries", w, err, calls)
	}
	if got, _, err := o.Read(); err != nil || !bytes.Equal(got, s.rec.S) {
		t.Fatalf("rows: %x, %v", got, err)
	}
	if w, reason, err := s.Persist(all); len(w) != 0 || err != nil || reason != "already stored" || calls != 2 {
		t.Fatalf("repeat: %v, %q, %v, %d discoveries", w, reason, err, calls)
	}
}

func TestPersistOTPDiscoversOccupiedRows(t *testing.T) {
	mode := "off"
	s, _ := testService(t, Config{Machine: "raspberrypi5", Settings: func() (string, string) { return mode, "" }})
	other := seq(9)
	o := newOTP(t, secretToRows(other))
	s.findOTP = func(string) (string, error) { return o.Path, nil }
	s.Init(t.Context())
	committedSlot(t, s)
	mode = "auto"
	if w, reason, err := s.Persist(Gates{Persist: true, OTPAllowed: true}); len(w) != 0 || err != nil || reason != "the OTP rows hold another secret" {
		t.Fatalf("%v, %q, %v", w, reason, err)
	}
	if got, _, err := o.Read(); err != nil || !bytes.Equal(got, other) {
		t.Fatalf("rows changed: %x, %v", got, err)
	}
}
