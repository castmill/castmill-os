package health

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/castmill/castmill-os/agent/internal/state"
)

// MeasureBaseline counts what the device has (ADR-0014, rule 2): physical
// network adapters by kind and with a link, graphics cards with screen
// connectors, connected screens. Counts, not names: a renamed adapter or a
// DisplayPort connector that comes and goes isn't a regression. The
// running version records it just before activating an update.
func MeasureBaseline(root string) state.Baseline {
	var b state.Baseline
	ifaces, _ := filepath.Glob(filepath.Join(root, "sys/class/net/*"))
	for _, i := range ifaces {
		// Physical adapters have a device; bridges, tunnels and lo don't.
		if _, err := os.Stat(filepath.Join(i, "device")); err != nil {
			continue
		}
		_, wifiErr := os.Stat(filepath.Join(i, "phy80211"))
		link := false
		if c, err := os.ReadFile(filepath.Join(i, "carrier")); err == nil && strings.TrimSpace(string(c)) == "1" {
			link = true
		}
		if wifiErr == nil {
			b.WiFi++
			if link {
				b.WiFiLink++
			}
		} else {
			b.Wired++
			if link {
				b.WiredLink++
			}
		}
	}
	cards := map[string]bool{}
	conns, _ := filepath.Glob(filepath.Join(root, "sys/class/drm/card*-*"))
	for _, c := range conns {
		base := filepath.Base(c)
		if strings.Contains(base, "-Writeback-") {
			continue
		}
		cards[base[:strings.Index(base, "-")]] = true
	}
	b.Cards = len(cards)
	b.Connected = connectedScreens(root)
	return b
}

// connectedScreens counts connected connectors by their path, so two cards
// that both have an HDMI-A-1 count twice (telemetry.ConnectedOutputs, keyed
// by name, can't tell them apart).
// disconnectedNames are the connector names (the compositor's) with at
// least one disconnected connector, on any card.
func disconnectedNames(root string) map[string]bool {
	out := map[string]bool{}
	conns, _ := filepath.Glob(filepath.Join(root, "sys/class/drm/card*-*"))
	for _, c := range conns {
		base := filepath.Base(c)
		if strings.Contains(base, "-Writeback-") {
			continue
		}
		if s, err := os.ReadFile(filepath.Join(c, "status")); err == nil && strings.TrimSpace(string(s)) != "connected" {
			out[base[strings.Index(base, "-")+1:]] = true
		}
	}
	return out
}

func connectedScreens(root string) int {
	n := 0
	conns, _ := filepath.Glob(filepath.Join(root, "sys/class/drm/card*-*"))
	for _, c := range conns {
		if strings.Contains(filepath.Base(c), "-Writeback-") {
			continue
		}
		if s, err := os.ReadFile(filepath.Join(c, "status")); err == nil && strings.TrimSpace(string(s)) == "connected" {
			n++
		}
	}
	return n
}
