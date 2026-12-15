package identity

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"strings"
	"testing"
)

func TestLabels(t *testing.T) {
	ls, err := Labels("DP-DDI-B")
	if err != nil {
		t.Fatal(err)
	}
	if ls[0].String != "castmill-os/key/v1|Ed25519|output|DP-DDI-B" || ls[0].Scope != "output" ||
		ls[1].String != "castmill-os/key/v1|Ed25519|host|-" || ls[1].Scope != "host" {
		t.Fatalf("%+v", ls)
	}
	for _, l := range ls {
		if l.Alg != -19 || l.Derivation != "castmill-os/key/v1" || l.MinRelease != MinReleaseV1 {
			t.Fatalf("%+v", l)
		}
	}
	for _, bad := range []string{"", "DP|1", "a b", "x\ny", strings.Repeat("a", 129)} {
		if _, err := Labels(bad); err == nil {
			t.Errorf("port key %q accepted", bad)
		}
	}
}

func TestKeys(t *testing.T) {
	k := seq(0)
	priv, err := DeriveKey(k, "castmill-os/key/v1|Ed25519|host|-")
	if err != nil {
		t.Fatal(err)
	}
	again, _ := DeriveKey(k, "castmill-os/key/v1|Ed25519|host|-")
	other, _ := DeriveKey(k, "castmill-os/key/v1|Ed25519|output|HDMI-A-1")
	if !priv.Equal(again) || priv.Equal(other) {
		t.Fatal("derivation isn't a function of the label")
	}
	spki := SPKI(priv.Public().(ed25519.PublicKey))
	if !strings.HasPrefix(hex.EncodeToString(spki), "302a300506032b6570032100") || len(spki) != 44 {
		t.Fatalf("SPKI %x", spki)
	}
	kid := KID(spki)
	if strings.ContainsAny(kid, "=+/") || len(kid) != 43 {
		t.Fatalf("kid %q", kid)
	}
	if b, err := base64.RawURLEncoding.DecodeString(kid); err != nil || len(b) != 32 {
		t.Fatalf("kid %q: %v", kid, err)
	}
	if _, err := DeriveKey(k[:16], "x"); err == nil {
		t.Fatal("short root accepted")
	}
}
