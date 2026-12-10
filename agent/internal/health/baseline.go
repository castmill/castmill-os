package health

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/castmill/castmill-os/agent/internal/state"
	"github.com/castmill/castmill-os/agent/internal/telemetry"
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
	for _, connected := range telemetry.ConnectedOutputs(root) {
		if connected {
			b.Connected++
		}
	}
	return b
}
