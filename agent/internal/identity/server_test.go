package identity

import (
	"crypto/ed25519"
	"encoding/base64"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func startServer(t *testing.T, s *Service, uid int) *Client {
	t.Helper()
	dir, err := os.MkdirTemp("", "id") // short: sun_path is 104 bytes on macOS
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "socket")
	ln, err := Listen(path, -1)
	if err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o660 {
		t.Fatalf("socket mode %v", st.Mode())
	}
	srv := &Server{Svc: s, Log: quiet, Allow: []int{0, 902},
		peer: func(*net.UnixConn) (int, error) { return uid, nil }}
	go srv.Serve(t.Context(), ln)
	return &Client{Path: path}
}

func vmService(t *testing.T) *Service {
	s, _ := testService(t, Config{Machine: "genericarm64"})
	f := fakeDRM{t, s.Cfg.SysRoot}
	f.card("card0", "virtio_gpu", "virtio0", false)
	f.conn("card0", "Virtual-1", "connected", "", nil)
	f.conn("card0", "Virtual-2", "disconnected", "", nil)
	return s
}

func TestServerRefusesOthers(t *testing.T) {
	s := vmService(t)
	s.Init(t.Context())
	c := startServer(t, s, 901) // the player
	if err := c.Call(t.Context(), "info", nil, nil); err == nil {
		t.Fatal("answered the player")
	}
}

func TestServerInfoAndKeys(t *testing.T) {
	s := vmService(t)
	c := startServer(t, s, 902)
	var info Info
	// Before Init: no identity, still an answer.
	if err := c.Call(t.Context(), "info", nil, &info); err != nil || info.PCID != "" || len(info.Outputs) != 2 {
		t.Fatalf("%+v %v", info, err)
	}
	s.Init(t.Context())
	if err := c.Call(t.Context(), "info", nil, &info); err != nil || info.PCID == "" || info.Source != SourceData ||
		info.Outputs[0].PortKey != "Virtual-1@7-virtio0" || !info.Outputs[0].Connected {
		t.Fatalf("%+v %v", info, err)
	}
	var keys Keys
	if err := c.Call(t.Context(), "keys", map[string]string{"port": "Virtual-2"}, &keys); err != nil {
		t.Fatal(err)
	}
	if keys.PortKey != "Virtual-2@7-virtio0" || len(keys.Keys) != 2 || keys.Keys[0].Scope != "output" || keys.Keys[1].Scope != "host" ||
		keys.Keys[0].Storage != "os_root" || keys.Keys[0].Alg != -19 || keys.Keys[0].MinRelease == "" {
		t.Fatalf("%+v", keys)
	}
	if err := c.Call(t.Context(), "keys", map[string]string{"port": "HDMI-A-9"}, &keys); err == nil {
		t.Fatal("keys of an unknown port")
	}
	for _, m := range []string{"rotate", "enroll", "adopt"} {
		if err := c.Call(t.Context(), m, nil, nil); err == nil || !strings.Contains(err.Error(), "not supported") {
			t.Errorf("%s: %v", m, err)
		}
	}
	if err := c.Call(t.Context(), "export", nil, nil); err == nil || !strings.Contains(err.Error(), "unknown method") {
		t.Errorf("unknown method: %v", err)
	}
	if err := c.Call(t.Context(), "keys", map[string]string{"port": "Virtual-1", "extra": "x"}, nil); err == nil {
		t.Error("unknown argument accepted")
	}
	var p PersistResult
	if err := c.Call(t.Context(), "persist", map[string]bool{}, &p); err != nil || len(p.Written) != 0 || p.Reason == "" {
		t.Fatalf("%+v %v", p, err)
	}
	if err := c.Call(t.Context(), "info", strings.Repeat("x", maxLine), nil); err == nil {
		t.Fatal("a request over 64 KiB was answered")
	}
}

func TestServerHostOnlyKeys(t *testing.T) {
	s := vmService(t)
	c := startServer(t, s, 902)
	if err := c.Call(t.Context(), "keys", map[string]string{}, nil); err == nil {
		t.Fatal("host keys without an identity")
	}
	s.Init(t.Context())
	withOutput, err := s.Keys("Virtual-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(s.Cfg.SysRoot, "sys/class/drm")); err != nil {
		t.Fatal(err)
	}
	var keys Keys
	if err := c.Call(t.Context(), "keys", map[string]string{}, &keys); err != nil {
		t.Fatal(err)
	}
	if keys.PortKey != "" || keys.Connector != "" || len(keys.Keys) != 1 || keys.Keys[0] != withOutput.Keys[1] {
		t.Fatalf("host keys differ without an output: %+v", keys)
	}
	if _, err := s.Sign(SignArgs{Purpose: "login", Subject: "0b7c3a52-5f0e-4c51-9d0b-1f6f8c2b9e10",
		Nonce: b64(seq(7))}); err == nil || !strings.Contains(err.Error(), "requires an output port") {
		t.Fatal("host-only signing accepted")
	}
}

func TestHostOnlyKeysWhilePCIDLookupPending(t *testing.T) {
	s, _ := testService(t, Config{Machine: "raspberrypi5"})
	otp := newOTP(t, append(secretToRows(seq(0x20)), make([]byte, 32)...))
	s.findOTP = func(string) (string, error) { return otp.Path, nil }
	s.Init(t.Context())
	if !s.Info().PCIDLookup {
		t.Fatal("expected pending PC-ID lookup")
	}
	keys, err := s.Keys("")
	if err != nil || len(keys.Keys) != 1 || keys.Keys[0].Scope != "host" {
		t.Fatalf("host lookup keys unavailable: %+v, %v", keys, err)
	}
}

func verify(t *testing.T, sig Signature, f Fields) {
	t.Helper()
	spki, _ := base64.RawURLEncoding.DecodeString(sig.SPKI)
	raw, _ := base64.RawURLEncoding.DecodeString(sig.Sig)
	if KID(spki) != sig.KID {
		t.Fatal("kid isn't the SPKI's")
	}
	pub := ed25519.PublicKey(spki[len(spki)-32:])
	f.KID, f.Alg, f.Origin = sig.KID, AlgEd25519, "https://castmill.net"
	msg, _ := Build(f)
	if !ed25519.Verify(pub, msg, raw) {
		t.Fatalf("signature doesn't verify over\n%s", msg)
	}
}

func TestServerSign(t *testing.T) {
	s := vmService(t)
	s.Cfg.Origin = "HTTPS://Castmill.net:443/"
	s.Init(t.Context())
	c := startServer(t, s, 0)
	nonce := b64(seq(7))
	hwID := s.rec.PCID + "-Virtual-1"
	var sig Signature
	if err := c.Call(t.Context(), "sign", SignArgs{Purpose: "register", Subject: hwID, Nonce: nonce, Port: "Virtual-1"}, &sig); err != nil {
		t.Fatal(err)
	}
	verify(t, sig, Fields{Purpose: "register", Subject: hwID, Nonce: nonce})
	if sig.Host == nil {
		t.Fatal("no host signature")
	}
	verify(t, *sig.Host, Fields{Purpose: "host", Subject: hwID, Nonce: nonce, Extra: sig.KID})
	// The host key named by its kid.
	var named Signature
	if err := c.Call(t.Context(), "sign", SignArgs{Purpose: "register", Subject: hwID, Nonce: nonce, Port: "Virtual-1",
		HostKID: sig.Host.KID}, &named); err != nil || named.Host == nil || named.Host.KID != sig.Host.KID {
		t.Fatalf("host_kid: %+v %v", named, err)
	}
	var login Signature
	if err := c.Call(t.Context(), "sign", SignArgs{Purpose: "login", Subject: hwID, Nonce: nonce, Port: "Virtual-1", KID: sig.KID}, &login); err != nil || login.Host != nil {
		t.Fatal(err)
	}
	verify(t, login, Fields{Purpose: "login", Subject: hwID, Nonce: nonce})
	uuid := "0b7c3a52-5f0e-4c51-9d0b-1f6f8c2b9e10"
	if err := c.Call(t.Context(), "sign", SignArgs{Purpose: "upgrade", Subject: uuid, Nonce: nonce, Port: "Virtual-1"}, &sig); err != nil {
		t.Fatal(err)
	}
	verify(t, sig, Fields{Purpose: "upgrade", Subject: uuid, Nonce: nonce})

	for name, a := range map[string]SignArgs{
		"rotate-old":       {Purpose: "rotate-old", Subject: uuid, Nonce: nonce, Port: "Virtual-1"},
		"rotate-new":       {Purpose: "rotate-new", Subject: uuid, Nonce: nonce, Port: "Virtual-1"},
		"host":             {Purpose: "host", Subject: hwID, Nonce: nonce, Port: "Virtual-1"},
		"enroll":           {Purpose: "enroll", Subject: uuid, Nonce: nonce, Port: "Virtual-1"},
		"unknown purpose":  {Purpose: "anything", Subject: hwID, Nonce: nonce, Port: "Virtual-1"},
		"another output":   {Purpose: "register", Subject: s.rec.PCID + "-Virtual-2", Nonce: nonce, Port: "Virtual-1"},
		"another PC":       {Purpose: "login", Subject: "ffffffffffffffffffffffffffffffff-Virtual-1", Nonce: nonce, Port: "Virtual-1"},
		"upgrade by hw id": {Purpose: "upgrade", Subject: hwID, Nonce: nonce, Port: "Virtual-1"},
		"padded nonce":     {Purpose: "login", Subject: hwID, Nonce: nonce + "=", Port: "Virtual-1"},
		"short nonce":      {Purpose: "login", Subject: hwID, Nonce: b64(seq(7)[:16]), Port: "Virtual-1"},
		"unknown kid":      {Purpose: "login", Subject: hwID, Nonce: nonce, Port: "Virtual-1", KID: "AAAA"},
		"unknown host kid": {Purpose: "register", Subject: hwID, Nonce: nonce, Port: "Virtual-1", HostKID: "AAAA"},
		"output as host":   {Purpose: "register", Subject: hwID, Nonce: nonce, Port: "Virtual-1", HostKID: sig.KID},
		"unknown port":     {Purpose: "login", Subject: hwID, Nonce: nonce, Port: "DP-1"},
	} {
		if err := c.Call(t.Context(), "sign", a, nil); err == nil {
			t.Errorf("%s: signed", name)
		}
	}
	// The agent's machine ID differs from pc_id (a moved disk, say): its
	// hardware_id is signed, and only for this output.
	mid := "abcdefabcdefabcdefabcdefabcdefab"
	write(t, filepath.Join(s.Cfg.StateDir, "machine-id"), mid+"\n")
	if err := c.Call(t.Context(), "sign", SignArgs{Purpose: "register", Subject: mid + "-Virtual-1", Nonce: nonce, Port: "Virtual-1"}, &sig); err != nil {
		t.Fatalf("machine ID's hardware_id: %v", err)
	}
	verify(t, sig, Fields{Purpose: "register", Subject: mid + "-Virtual-1", Nonce: nonce})
	if err := c.Call(t.Context(), "sign", SignArgs{Purpose: "register", Subject: mid + "-Virtual-2", Nonce: nonce, Port: "Virtual-1"}, nil); err == nil {
		t.Error("signed another output's hardware_id")
	}

	s.Cfg.Origin = ""
	if err := c.Call(t.Context(), "sign", SignArgs{Purpose: "login", Subject: hwID, Nonce: nonce, Port: "Virtual-1"}, nil); err == nil {
		t.Error("signed without an origin")
	}
	// The origin as it is now, not as it was at start.
	s.Cfg.Settings = func() (string, string) { return "auto", "https://castmill.net" }
	if err := c.Call(t.Context(), "sign", SignArgs{Purpose: "login", Subject: hwID, Nonce: nonce, Port: "Virtual-1"}, &sig); err != nil {
		t.Errorf("origin from Settings: %v", err)
	}
}
