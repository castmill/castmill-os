// Package firewall builds the parts of the nftables rules (castmill.nft)
// that depend on the network the device is on.
package firewall

import (
	"net/netip"
	"sort"
	"strings"
)

// OnLinkRules is the nftables input that fills the sets onlink4 and onlink6
// with the networks the device is directly attached to: the destinations it
// reaches without a router. The firewall treats them as the local network
// whatever their addresses are. Many IPv6 networks, and some IPv4 ones, use
// public addresses, which the fixed list of private ranges doesn't cover.
//
// routes4 and routes6 are the output of "ip -4 route show" and
// "ip -6 route show".
func OnLinkRules(routes4, routes6 string) string {
	var b strings.Builder
	for _, set := range []struct{ name, routes string }{{"onlink4", routes4}, {"onlink6", routes6}} {
		b.WriteString("flush set inet castmill " + set.name + "\n")
		if p := onLink(set.routes); len(p) > 0 {
			b.WriteString("add element inet castmill " + set.name + " { " + strings.Join(p, ", ") + " }\n")
		}
	}
	return b.String()
}

// onLink returns the destinations of the routes without a gateway, on
// another interface than the loopback. Only parsed prefixes are returned:
// nothing else of the routing table's text reaches the rules.
func onLink(routes string) []string {
	seen := map[netip.Prefix]bool{}
	for _, line := range strings.Split(routes, "\n") {
		f := strings.Fields(line)
		if len(f) < 3 || contains(f, "via") || !contains(f, "dev") || devOf(f) == "lo" {
			continue
		}
		p, err := netip.ParsePrefix(f[0])
		if err != nil {
			a, aerr := netip.ParseAddr(f[0])
			if aerr != nil {
				continue // "default", "unreachable", "local", ...
			}
			p = netip.PrefixFrom(a, a.BitLen())
		}
		// Multicast isn't a neighbour's address; a /0 would be everything.
		if p.Bits() == 0 || p.Addr().IsMulticast() {
			continue
		}
		seen[p.Masked()] = true
	}
	out := make([]string, 0, len(seen))
	for p := range seen {
		out = append(out, p.String())
	}
	sort.Strings(out)
	return out
}

func contains(fields []string, s string) bool {
	for _, f := range fields {
		if f == s {
			return true
		}
	}
	return false
}

func devOf(fields []string) string {
	for i, f := range fields {
		if f == "dev" && i+1 < len(fields) {
			return fields[i+1]
		}
	}
	return ""
}
