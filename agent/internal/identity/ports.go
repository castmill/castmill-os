package identity

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Output is one display output and the physical port it is on.
type Output struct {
	Connector string `json:"connector"` // DRM connector name, the display label
	Card      string `json:"-"`
	Driver    string `json:"-"`
	// PortKey names the physical port, for the output's keys and (later)
	// its hardware_id. Empty when no valid key could be made.
	PortKey   string `json:"port_key"`
	EDID      string `json:"edid,omitempty"` // hex(SHA-256(base EDID block))[:16]
	Connected bool   `json:"connected"`
}

var (
	// DP AUX channel: "AUX B/DDI B/PHY B", "AUX USBC1/DDI TC1/PHY TC1";
	// older kernels "DPDDC-B".
	auxDDI = regexp.MustCompile(`^AUX [A-Z0-9]+/DDI ([A-Z0-9]+)/PHY|^DPDDC-([A-Z])$`)
	// HDMI/DVI DDC over GMBUS: "i915 gmbus dpb", "i915 gmbus tc1" (xe too).
	gmbusPin   = regexp.MustCompile(`^i915 gmbus (?:dp([a-i])|(tc[0-9]+))$`)
	connSuffix = regexp.MustCompile(`-[0-9]+$`)
)

// intelPort is the port key of an i915 or xe connector: its type and the
// DDI it is wired to. Connector names follow the driver's initialisation
// order, which a BIOS update or the move from i915 to xe can change; the
// DDI is the physical port. One DDI can have a DP and an HDMI connector
// (DP++), hence the type.
func intelPort(conn, ddcName string) string {
	ddi := ""
	if m := auxDDI.FindStringSubmatch(ddcName); m != nil {
		ddi = m[1] + m[2]
	} else if m := gmbusPin.FindStringSubmatch(ddcName); m != nil {
		ddi = strings.ToUpper(m[1] + m[2])
	}
	if ddi == "" {
		return conn
	}
	return connSuffix.ReplaceAllString(conn, "") + "-DDI-" + ddi
}

func cardNum(card string) int {
	n, _ := strconv.Atoi(strings.TrimPrefix(card, "card"))
	return n
}

// Ports lists the display outputs under sysRoot with their port keys:
//
//   - i915 and xe: the connector type and DDI, "DP-DDI-B", "HDMI-A-DDI-B";
//   - other drivers: the connector name, "HDMI-A-1";
//   - on a card that isn't the primary one, with the driver first,
//     "udl-DVI-I-1". The primary card has boot_vga, or else is chosen by
//     primaryCard, never by card number;
//   - keys that two outputs share get the card's bus ID appended,
//     "udl-DVI-I-1@1-1.2:1.0", and outputs whose keys are still shared
//     get none.
//
// DP-MST outputs keep their connector name: their PATH is a KMS property,
// which sysfs doesn't show.
func Ports(sysRoot string) []Output {
	paths, _ := filepath.Glob(filepath.Join(sysRoot, "sys/class/drm/card[0-9]*-*"))
	var outs []Output
	cards := map[string]bool{}
	for _, p := range paths {
		base := filepath.Base(p)
		i := strings.Index(base, "-")
		card, conn := base[:i], base[i+1:]
		if strings.HasPrefix(conn, "Writeback-") {
			continue
		}
		status, err := os.ReadFile(filepath.Join(p, "status"))
		if err != nil {
			continue
		}
		o := Output{Connector: conn, Card: card, Connected: strings.TrimSpace(string(status)) == "connected"}
		if edid, _ := os.ReadFile(filepath.Join(p, "edid")); len(edid) >= 128 {
			h := sha256.Sum256(edid[:128])
			o.EDID = hex.EncodeToString(h[:])[:16]
		}
		outs = append(outs, o)
		cards[card] = true
	}
	drm := filepath.Join(sysRoot, "sys/class/drm")
	driver := map[string]string{}
	devPath := map[string]string{}
	primary := ""
	var names []string
	for c := range cards {
		names = append(names, c)
		if l, err := filepath.EvalSymlinks(filepath.Join(drm, c, "device/driver")); err == nil {
			driver[c] = filepath.Base(l)
		}
		if l, err := filepath.EvalSymlinks(filepath.Join(drm, c, "device")); err == nil {
			devPath[c] = l
		}
		if readTrim(filepath.Join(drm, c, "device/boot_vga")) == "1" {
			primary = c
		}
	}
	sort.Slice(names, func(a, b int) bool { return cardNum(names[a]) < cardNum(names[b]) })
	if primary == "" {
		primary = primaryCard(names, driver, devPath)
	}
	for i := range outs {
		o := &outs[i]
		o.Driver = driver[o.Card]
		key := o.Connector
		if o.Driver == "i915" || o.Driver == "xe" {
			key = intelPort(o.Connector, readTrim(filepath.Join(drm, o.Card+"-"+o.Connector, "ddc/name")))
		}
		if o.Card != primary {
			key = o.Driver + "-" + key
		}
		o.PortKey = key
	}
	count := map[string]int{}
	for _, o := range outs {
		count[o.PortKey]++
	}
	for i := range outs {
		o := &outs[i]
		if count[o.PortKey] > 1 && devPath[o.Card] != "" {
			o.PortKey += "@" + filepath.Base(devPath[o.Card])
		}
	}
	// Two outputs must never share keys: a key still shared (two outputs
	// of one card, say) gives those outputs none.
	count = map[string]int{}
	for _, o := range outs {
		count[o.PortKey]++
	}
	for i := range outs {
		o := &outs[i]
		if count[o.PortKey] > 1 || !ValidPortKey(o.PortKey) {
			o.PortKey = ""
		}
	}
	// The primary card first, then by card and connector.
	sort.SliceStable(outs, func(a, b int) bool {
		pa, pb := outs[a].Card == primary, outs[b].Card == primary
		if pa != pb {
			return pa
		}
		if outs[a].Card != outs[b].Card {
			return cardNum(outs[a].Card) < cardNum(outs[b].Card)
		}
		return outs[a].Connector < outs[b].Connector
	})
	return outs
}

// primaryCard is the primary card when none has boot_vga (Raspberry Pi,
// other ARM boards, some VMs), chosen without the card numbers, which
// follow probe order: the only card that isn't on USB, or else vc4's (the
// Pi's HDMI outputs, not a DSI or DPI display's RP1 card). Otherwise there
// is none, and every key starts with its driver.
func primaryCard(names []string, driver, devPath map[string]string) string {
	var notUSB []string
	for _, c := range names {
		if !strings.Contains(devPath[c], "/usb") {
			notUSB = append(notUSB, c)
		}
	}
	if len(notUSB) == 1 {
		return notUSB[0]
	}
	for _, c := range notUSB {
		if driver[c] == "vc4-drm" {
			return c
		}
	}
	return ""
}

// FindPort finds an output by port key, or else by connector name (the
// first one, the primary card's, if two cards have the same name).
func FindPort(outs []Output, port string) (Output, bool) {
	for _, o := range outs {
		if o.PortKey != "" && o.PortKey == port {
			return o, true
		}
	}
	for _, o := range outs {
		if o.PortKey != "" && o.Connector == port {
			return o, true
		}
	}
	return Output{}, false
}
