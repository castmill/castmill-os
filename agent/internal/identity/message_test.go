package identity

import (
	"strings"
	"testing"
)

func TestBuild(t *testing.T) {
	f := Fields{Purpose: "login", Origin: "https://castmill.net", Subject: "s", KID: "k", Alg: -19, Nonce: "n"}
	b, err := Build(f)
	if err != nil {
		t.Fatal(err)
	}
	want := "castmill-device-auth\nv=1\npurpose=login\norigin=https://castmill.net\nsubject=s\nkid=k\nalg=-19\nnonce=n\nextra="
	if string(b) != want {
		t.Fatalf("%q", b)
	}
	for _, mod := range []func(*Fields){
		func(f *Fields) { f.Subject = "a\nb" }, func(f *Fields) { f.Extra = "x\n" },
		func(f *Fields) { f.Origin = "o\r" }, func(f *Fields) { f.Nonce = "" }, func(f *Fields) { f.KID = "" },
	} {
		g := f
		mod(&g)
		if _, err := Build(g); err == nil {
			t.Errorf("%+v accepted", g)
		}
	}
}

func TestOrigin(t *testing.T) {
	for in, want := range map[string]string{
		"HTTPS://Castmill.NET:443/x":  "https://castmill.net",
		"https://castmill.net/":       "https://castmill.net",
		"http://h:80":                 "http://h",
		"http://localhost:4000":       "http://localhost:4000",
		"https://[::1]:8443/app":      "https://[::1]:8443",
		"https://[2001:DB8::1]":       "https://[2001:db8::1]",
		"http://10.0.2.2:4000/?a=b#c": "http://10.0.2.2:4000",
	} {
		got, err := Origin(in)
		if err != nil || got != want {
			t.Errorf("%s: %q %v, want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "castmill.net", "ftp://castmill.net", "https://u:p@castmill.net", "https://:443", "https://h:99999"} {
		if got, err := Origin(bad); err == nil {
			t.Errorf("%q accepted as %q", bad, got)
		}
	}
}

func TestValidNonce(t *testing.T) {
	good := b64(seq(1))
	if !ValidNonce(good) {
		t.Fatal(good)
	}
	for _, bad := range []string{good + "=", good[:42], b64(seq(1)[:31]), strings.ReplaceAll(good, "A", "+"), good[:42] + "B", ""} {
		if ValidNonce(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}
