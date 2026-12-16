package provision

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/castmill/castmill-os/agent/internal/config"
)

func setup(t *testing.T, conf string) (Paths, string) {
	t.Helper()
	root := t.TempDir()
	boot := filepath.Join(root, "boot")
	os.MkdirAll(boot, 0o755)
	os.MkdirAll(filepath.Join(root, "zoneinfo/Europe"), 0o755)
	os.WriteFile(filepath.Join(root, "zoneinfo/Europe/Madrid"), []byte("TZif"), 0o644)
	os.WriteFile(filepath.Join(boot, "proxy-ca.pem"), []byte("-----BEGIN CERTIFICATE-----\n"), 0o644)
	src := filepath.Join(boot, "castmill.conf")
	if err := os.WriteFile(src, []byte(conf), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(root, "data/castmill/config")
	return Paths{
		Sources: []string{src}, NMDir: filepath.Join(cfg, "network"), ConfigDir: cfg,
		TimesyncConf: filepath.Join(cfg, "timesyncd.conf"), ProxyEnv: filepath.Join(cfg, "proxy.env"),
		Localtime: filepath.Join(cfg, "agent/localtime"), ZoneinfoDir: filepath.Join(root, "zoneinfo"),
		AgentUID: -1, AgentGID: -1,
	}, src
}

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

const full = `
[enrollment]
org_token = "tok-123"
group = "stores/madrid"
name_template = "{group}-{serial}"

[backend]
url = "https://dev.example:8443"

[network.wifi]
ssid = "Store WiFi"
psk = "s3cret pass"

[network.proxy]
https = "http://proxy.example:3128"
ca_cert_file = "proxy-ca.pem"

[time]
ntp = ["ntp.example.com", "pool.ntp.org"]
timezone = "Europe/Madrid"
`

func TestApplyFull(t *testing.T) {
	p, src := setup(t, full)
	res, err := Apply(p, false, quiet)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(res.Applied, ","); got != "wifi,proxy,ntp,timezone" {
		t.Fatalf("applied = %s", got)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Fatal("castmill.conf not removed from the boot partition")
	}
	prov, err := config.LoadProvisioning(filepath.Join(p.ConfigDir, "provisioning.json"))
	if err != nil {
		t.Fatal(err)
	}
	if prov.OrgToken != "tok-123" || prov.Group != "stores/madrid" || prov.BackendURL != "" {
		t.Fatalf("provisioning = %+v (backend override must be ignored on production)", prov)
	}
	nm, err := os.ReadFile(filepath.Join(p.NMDir, "castmill-wifi.nmconnection"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(nm), "ssid=Store WiFi\n") || !strings.Contains(string(nm), "psk=s3cret pass\n") {
		t.Fatalf("keyfile:\n%s", nm)
	}
	if fi, _ := os.Stat(filepath.Join(p.NMDir, "castmill-wifi.nmconnection")); fi.Mode().Perm() != 0o600 {
		t.Fatalf("keyfile mode %v; NetworkManager ignores keyfiles readable by others", fi.Mode())
	}
	env, _ := os.ReadFile(p.ProxyEnv)
	if !strings.Contains(string(env), "https_proxy=http://proxy.example:3128") || !strings.Contains(string(env), "CASTMILL_PROXY_CA=") {
		t.Fatalf("proxy.env:\n%s", env)
	}
	ts, _ := os.ReadFile(p.TimesyncConf)
	if !strings.Contains(string(ts), "NTP=ntp.example.com pool.ntp.org") {
		t.Fatalf("timesyncd:\n%s", ts)
	}
	if l, err := os.Readlink(p.Localtime); err != nil || !strings.HasSuffix(l, "zoneinfo/Europe/Madrid") {
		t.Fatalf("localtime -> %q (%v)", l, err)
	}
}

func TestBackendOverrideOnDevImage(t *testing.T) {
	p, _ := setup(t, full)
	if _, err := Apply(p, true, quiet); err != nil {
		t.Fatal(err)
	}
	prov, _ := config.LoadProvisioning(filepath.Join(p.ConfigDir, "provisioning.json"))
	if prov.BackendURL != "https://dev.example:8443" {
		t.Fatalf("backend override not applied: %+v", prov)
	}
}

func TestRejectsTypos(t *testing.T) {
	p, src := setup(t, "[enrolment]\norg_token = \"x\"\n")
	if _, err := Apply(p, false, quiet); err == nil {
		t.Fatal("unknown section must be rejected")
	}
	if _, err := os.Stat(src); err != nil {
		t.Fatal("an invalid file must be kept for the operator to fix")
	}
}

func TestNoFile(t *testing.T) {
	p, src := setup(t, "")
	os.Remove(src)
	res, err := Apply(p, false, quiet)
	if err != nil || res != nil {
		t.Fatalf("res=%v err=%v", res, err)
	}
}

func TestTimezoneValidation(t *testing.T) {
	dir := t.TempDir()
	for _, tz := range []string{"../etc/passwd", "/etc/passwd", "Mars/Olympus"} {
		if err := SetTimezone(dir, filepath.Join(dir, "lt"), tz); err == nil {
			t.Errorf("accepted %q", tz)
		}
	}
}

func TestApplyKeepsUSBFile(t *testing.T) {
	p, src := setup(t, full)
	p.Keep = true
	if _, err := Apply(p, false, quiet); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(src); err != nil {
		t.Fatal("castmill.conf removed from the USB stick:", err)
	}
	if _, err := os.Stat(filepath.Join(p.NMDir, "castmill-wifi.nmconnection")); err != nil {
		t.Fatal("Wi-Fi not applied:", err)
	}
}

func TestWiFiCountry(t *testing.T) {
	zoneTab := func(p Paths) {
		os.WriteFile(filepath.Join(p.ZoneinfoDir, "zone.tab"),
			[]byte("ES\t+4024-00341\tEurope/Madrid\tSpain (mainland)\n"), 0o644)
	}
	modprobe := func(p Paths) string {
		b, _ := os.ReadFile(filepath.Join(p.ConfigDir, "wifi-country.conf"))
		return string(b)
	}

	// From the time zone.
	p, _ := setup(t, "[time]\ntimezone = \"Europe/Madrid\"\n")
	zoneTab(p)
	if _, err := Apply(p, false, quiet); err != nil {
		t.Fatal(err)
	}
	conf := filepath.Join(p.ConfigDir, "wifi-country.conf")
	if cc := ApplyWiFiCountry(p, conf, quiet); cc != "ES" ||
		!strings.Contains(modprobe(p), "ieee80211_regdom=ES\n") {
		t.Fatalf("country %q, modprobe.d %q", cc, modprobe(p))
	}

	// castmill.conf wins, in any case.
	p, _ = setup(t, "[network]\nwifi_country = \"se\"\n\n[time]\ntimezone = \"Europe/Madrid\"\n")
	zoneTab(p)
	if _, err := Apply(p, false, quiet); err != nil {
		t.Fatal(err)
	}
	if cc := ApplyWiFiCountry(p, filepath.Join(p.ConfigDir, "wifi-country.conf"), quiet); cc != "SE" {
		t.Fatalf("country %q", cc)
	}

	// No country (UTC): no module option.
	p, _ = setup(t, "")
	os.MkdirAll(p.ConfigDir, 0o755)
	if cc := ApplyWiFiCountry(p, filepath.Join(p.ConfigDir, "wifi-country.conf"), quiet); cc != "" ||
		strings.Contains(modprobe(p), "options") {
		t.Fatalf("country %q, modprobe.d %q", cc, modprobe(p))
	}

	// Not a country code, or not an assigned one.
	for _, cc := range []string{"SWE", "ZZ"} {
		p, _ = setup(t, "[network]\nwifi_country = \""+cc+"\"\n")
		if _, err := Apply(p, false, quiet); err == nil || !strings.Contains(err.Error(), "wifi_country") {
			t.Fatalf("%s: err = %v", cc, err)
		}
	}

	// A time zone alias (US/Eastern links to America/New_York).
	p, _ = setup(t, "[time]\ntimezone = \"US/Eastern\"\n")
	os.MkdirAll(filepath.Join(p.ZoneinfoDir, "US"), 0o755)
	os.WriteFile(filepath.Join(p.ZoneinfoDir, "US/Eastern"), []byte("TZif"), 0o644)
	os.WriteFile(filepath.Join(p.ZoneinfoDir, "zone.tab"),
		[]byte("US\t+404251-0740023\tAmerica/New_York\tEastern (most areas)\n"), 0o644)
	os.WriteFile(filepath.Join(p.ZoneinfoDir, "tzdata.zi"), []byte("L America/New_York US/Eastern\n"), 0o644)
	if _, err := Apply(p, false, quiet); err != nil {
		t.Fatal(err)
	}
	if cc := ApplyWiFiCountry(p, filepath.Join(p.ConfigDir, "wifi-country.conf"), quiet); cc != "US" {
		t.Fatalf("country %q", cc)
	}
}

// A Wi-Fi stack that is already loaded gets the country, and goes back to
// the worldwide rules when the device no longer has one.
func TestWiFiCountryLoadedStack(t *testing.T) {
	var set []string
	loaded, setter := wifiLoaded, setWiFiCountry
	t.Cleanup(func() { wifiLoaded, setWiFiCountry = loaded, setter })
	wifiLoaded = func() bool { return true }
	setWiFiCountry = func(cc string) error { set = append(set, cc); return nil }

	p, _ := setup(t, "[time]\ntimezone = \"Europe/Madrid\"\n")
	os.WriteFile(filepath.Join(p.ZoneinfoDir, "zone.tab"),
		[]byte("ES\t+4024-00341\tEurope/Madrid\tSpain (mainland)\n"), 0o644)
	if _, err := Apply(p, false, quiet); err != nil {
		t.Fatal(err)
	}
	conf := filepath.Join(p.ConfigDir, "wifi-country.conf")
	ApplyWiFiCountry(p, conf, quiet)

	// Re-provisioned to UTC: no country.
	os.MkdirAll(filepath.Join(p.ZoneinfoDir, "Etc"), 0o755)
	os.WriteFile(filepath.Join(p.ZoneinfoDir, "Etc/UTC"), []byte("TZif"), 0o644)
	if err := SetTimezone(p.ZoneinfoDir, p.Localtime, "Etc/UTC"); err != nil {
		t.Fatal(err)
	}
	if cc := ApplyWiFiCountry(p, conf, quiet); cc != "" {
		t.Fatalf("country %q", cc)
	}
	if strings.Join(set, ",") != "ES,00" {
		t.Fatalf("set %v, want ES then 00", set)
	}
}

func TestKeyfileValue(t *testing.T) {
	for _, c := range []struct {
		in   string
		ssid bool
		want string
	}{
		{"Store-Signage", true, "Store-Signage"},
		{`a\b`, false, `a\\b`},
		{" lead; ing ", false, `\slead; ing `},
		// As NetworkManager 1.x writes them (nmcli connection add).
		{`My;Net\1`, true, `My\\;Net\\1`},
		{`My;Net\1-pw`, false, `My;Net\\1-pw`},
		{" lead", true, `\slead`},
		{"\tStore\t1", true, `\tStore\t1`},
	} {
		if got := keyfileValue(c.in, c.ssid); got != c.want {
			t.Errorf("keyfileValue(%q, %v) = %q, want %q", c.in, c.ssid, got, c.want)
		}
	}
}

func TestProxyFirewallRules(t *testing.T) {
	env := filepath.Join(t.TempDir(), "proxy.env")
	// No proxy: the chain is emptied.
	if got := ProxyFirewallRules(env); got != "flush chain inet castmill output_proxy\n" {
		t.Fatalf("without a proxy: %q", got)
	}
	os.WriteFile(env, []byte("http_proxy=http://proxy.lan:3128\nHTTP_PROXY=http://proxy.lan:3128\n"+
		"https_proxy=https://10.0.0.5\nno_proxy=localhost;drop table x\n"), 0o644)
	want := "flush chain inet castmill output_proxy\n" +
		"add rule inet castmill output_proxy tcp dport { 3128, 443 } accept\n"
	if got := ProxyFirewallRules(env); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	// An address without a scheme is an http proxy.
	os.WriteFile(env, []byte("http_proxy=10.0.0.5:8080\nhttps_proxy=proxy.lan\n"), 0o644)
	want = "flush chain inet castmill output_proxy\n" +
		"add rule inet castmill output_proxy tcp dport { 80, 8080 } accept\n"
	if got := ProxyFirewallRules(env); got != want {
		t.Fatalf("without a scheme: got %q, want %q", got, want)
	}
	// A SOCKS proxy without a port is on 1080.
	os.WriteFile(env, []byte("https_proxy=socks5://proxy.lan\n"), 0o644)
	if got := ProxyFirewallRules(env); !strings.Contains(got, "tcp dport { 1080 } accept") {
		t.Fatalf("socks: %q", got)
	}
	// Nothing from the file reaches the rules but port numbers.
	os.WriteFile(env, []byte("http_proxy=http://x:99999\nhttps_proxy=http://y:80 } accept; flush ruleset; #\n"), 0o644)
	if got := ProxyFirewallRules(env); got != "flush chain inet castmill output_proxy\n" {
		t.Fatalf("bad ports: %q", got)
	}
}

func TestSafeProxyEnv(t *testing.T) {
	ca := "/data/castmill/config/proxy-ca.pem"
	in := "http_proxy=http://proxy.lan:3128\n" +
		"HTTP_PROXY=http://proxy.lan:3128\n" +
		"https_proxy=http://user:p%40ss@10.0.0.5:8080\n" +
		"no_proxy=localhost,.example.com,10.0.0.0/8,*\n" +
		"LD_PRELOAD=/data/castmill/config/proxy-ca.pem\n" +
		"https_proxy=http://evil $(reboot)\n" +
		"HTTPS_PROXY=http://a\"b\n" +
		"CASTMILL_PROXY_CA=/etc/shadow\n" +
		"CASTMILL_PROXY_CA=" + ca + "\n" +
		"junk line\n"
	want := "http_proxy=http://proxy.lan:3128\n" +
		"HTTP_PROXY=http://proxy.lan:3128\n" +
		"https_proxy=http://user:p%40ss@10.0.0.5:8080\n" +
		"no_proxy=localhost,.example.com,10.0.0.0/8,*\n" +
		"CASTMILL_PROXY_CA=" + ca + "\n"
	if got := SafeProxyEnv(in, ca); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	if got := SafeProxyEnv("", ca); got != "" {
		t.Fatalf("empty input: %q", got)
	}
}

func TestProxyValuesAreChecked(t *testing.T) {
	for _, bad := range []string{
		"[network.proxy]\nhttps = \"http://proxy:3128\\nLD_PRELOAD=/x\"\n",
		"[network.proxy]\nhttp = \"http://proxy 3128\"\n",
		"[network.proxy]\nhttps = \"http://proxy:3128\"\nno_proxy = \"a;b\"\n",
	} {
		p, _ := setup(t, bad)
		if _, err := Apply(p, false, quiet); err == nil {
			t.Fatalf("accepted:\n%s", bad)
		}
		if _, err := os.Stat(p.ProxyEnv); err == nil {
			t.Fatalf("wrote proxy.env for:\n%s", bad)
		}
	}
}

func TestIdentity(t *testing.T) {
	p, _ := setup(t, "[identity]\npi_otp = \"off\"\n")
	res, err := Apply(p, false, quiet)
	if err != nil || strings.Join(res.Applied, ",") != "pi_otp" {
		t.Fatalf("%+v %v", res, err)
	}
	prov, _ := config.LoadProvisioning(filepath.Join(p.ConfigDir, "provisioning.json"))
	if prov.IdentityPiOTP != "off" {
		t.Fatalf("%+v", prov)
	}
	// A later file without the key keeps it.
	p2, _ := setup(t, "[time]\ntimezone = \"Europe/Madrid\"\n")
	p2.ConfigDir = p.ConfigDir
	if _, err := Apply(p2, false, quiet); err != nil {
		t.Fatal(err)
	}
	if prov, _ := config.LoadProvisioning(filepath.Join(p.ConfigDir, "provisioning.json")); prov.IdentityPiOTP != "off" {
		t.Fatalf("%+v", prov)
	}
	for _, bad := range []string{"[identity]\npi_otp = \"on\"\n", "[identity]\npi_otps = \"off\"\n", "[identity]\npair_as_new = \"yes\"\n"} {
		p, _ := setup(t, bad)
		if _, err := Apply(p, false, quiet); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestPairAsNew(t *testing.T) {
	try := func(created string, fromBoot bool) bool {
		t.Helper()
		p, src := setup(t, "[identity]\npair_as_new = true\n")
		root := filepath.Dir(filepath.Dir(src))
		p.IdentityDir = filepath.Join(root, "data/castmill/identity")
		p.BootConf = src
		if !fromBoot {
			p.BootConf = filepath.Join(root, "other/castmill.conf")
		}
		p.CreatedMarker = filepath.Join(root, "run/created")
		if created != "" {
			os.MkdirAll(filepath.Dir(p.CreatedMarker), 0o755)
			os.WriteFile(p.CreatedMarker, []byte(created+"\n"), 0o644)
		}
		if _, err := Apply(p, false, quiet); err != nil {
			t.Fatal(err)
		}
		st, err := os.Stat(filepath.Join(p.IdentityDir, "pair-as-new"))
		if err == nil && st.Mode().Perm() != 0o600 {
			t.Fatalf("mode %v", st.Mode())
		}
		return err == nil
	}
	for _, c := range []struct {
		created  string
		fromBoot bool
		want     bool
	}{
		{"fresh", true, true}, {"reset-boot", true, true},
		{"reset-agent", true, false}, {"recreated", true, false}, {"", true, false},
		{"fresh", false, false},
	} {
		if got := try(c.created, c.fromBoot); got != c.want {
			t.Errorf("created %q, boot partition %v: accepted %v", c.created, c.fromBoot, got)
		}
	}
}
