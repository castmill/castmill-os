package firewall

import "testing"

func TestOnLinkRules(t *testing.T) {
	routes4 := `default via 192.168.1.1 dev wlan0 proto dhcp src 192.168.1.20 metric 600
192.168.1.0/24 dev wlan0 proto kernel scope link src 192.168.1.20 metric 600
203.0.113.0/26 dev eth0 proto kernel scope link src 203.0.113.9 metric 100
198.51.100.7 dev eth0 scope link
127.0.0.0/8 dev lo scope host
unreachable 10.9.0.0/16 metric 1
`
	routes6 := `2001:db8:1:2::/64 dev eth0 proto ra metric 100 pref medium
fe80::/64 dev eth0 proto kernel metric 1024 pref medium
ff00::/8 dev eth0 metric 256 pref medium
::1 dev lo proto kernel metric 256 pref medium
default via fe80::1 dev eth0 proto ra metric 100 pref medium
2001:db8:ffff::/48 via fe80::1 dev eth0 proto ra
junk } accept; flush ruleset dev eth0
`
	want := "flush set inet castmill onlink4\n" +
		"add element inet castmill onlink4 { 192.168.1.0/24, 198.51.100.7/32, 203.0.113.0/26 }\n" +
		"flush set inet castmill onlink6\n" +
		"add element inet castmill onlink6 { 2001:db8:1:2::/64, fe80::/64 }\n"
	if got := OnLinkRules(routes4, routes6); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	// No network: the sets are emptied.
	if got := OnLinkRules("", ""); got != "flush set inet castmill onlink4\nflush set inet castmill onlink6\n" {
		t.Fatalf("empty: %q", got)
	}
}
