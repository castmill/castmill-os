package identity

import (
	"path/filepath"
	"strings"
	"testing"
)

// fakeDRM builds sys/class/drm under root as the kernel does: cardN links
// to the device, which links to its driver; connectors have status, edid
// and a ddc link to their I2C adapter.
type fakeDRM struct {
	t    *testing.T
	root string
}

func (f fakeDRM) card(card, driver, bus string, bootVGA bool) {
	dev := filepath.Join(f.root, "sys/devices", bus)
	write(f.t, filepath.Join(dev, "uevent"), "")
	write(f.t, filepath.Join(f.root, "sys/bus/drivers", driver, "x"), "")
	link(f.t, filepath.Join(f.root, "sys/bus/drivers", driver), filepath.Join(dev, "driver"))
	if bootVGA {
		write(f.t, filepath.Join(dev, "boot_vga"), "1\n")
	}
	link(f.t, dev, filepath.Join(f.root, "sys/class/drm", card, "device"))
}

func (f fakeDRM) conn(card, name, status, ddc string, edid []byte) {
	c := filepath.Join(f.root, "sys/class/drm", card+"-"+name)
	write(f.t, filepath.Join(c, "status"), status+"\n")
	write(f.t, filepath.Join(c, "edid"), string(edid))
	if ddc != "" {
		adapter := filepath.Join(f.root, "sys/devices/i2c", card+name)
		write(f.t, filepath.Join(adapter, "name"), ddc+"\n")
		link(f.t, adapter, filepath.Join(c, "ddc"))
	}
}

func keys(outs []Output) string {
	var s []string
	for _, o := range outs {
		s = append(s, o.Connector+"="+o.PortKey)
	}
	return strings.Join(s, " ")
}

func TestPortsIntel(t *testing.T) {
	f := fakeDRM{t, t.TempDir()}
	f.card("card0", "i915", "pci0000:00/0000:00:02.0", true)
	f.conn("card0", "DP-1", "connected", "AUX B/DDI B/PHY B", nil)
	f.conn("card0", "HDMI-A-1", "disconnected", "i915 gmbus dpb", nil)
	f.conn("card0", "DP-2", "disconnected", "AUX USBC1/DDI TC1/PHY TC1", nil)
	f.conn("card0", "HDMI-A-2", "disconnected", "i915 gmbus tc1", nil)
	f.conn("card0", "DP-3", "disconnected", "", nil) // MST: no adapter
	f.conn("card0", "HDMI-A-3", "disconnected", "something else", nil)
	f.conn("card0", "Writeback-1", "unknown", "", nil)
	got := keys(Ports(f.root))
	want := "DP-1=DP-DDI-B DP-2=DP-DDI-TC1 DP-3=DP-3 HDMI-A-1=HDMI-A-DDI-B HDMI-A-2=HDMI-A-DDI-TC1 HDMI-A-3=HDMI-A-3"
	if got != want {
		t.Fatalf("%s\nwant %s", got, want)
	}
}

func TestPortsOthers(t *testing.T) {
	// Raspberry Pi 5: v3d without connectors, vc4 with them.
	f := fakeDRM{t, t.TempDir()}
	f.card("card0", "v3d", "platform/v3d", false)
	f.card("card1", "vc4-drm", "platform/gpu", false)
	f.conn("card1", "HDMI-A-1", "connected", "", nil)
	f.conn("card1", "HDMI-A-2", "disconnected", "", nil)
	f.conn("card1", "Writeback-1", "unknown", "", nil)
	if got := keys(Ports(f.root)); got != "HDMI-A-1=HDMI-A-1 HDMI-A-2=HDMI-A-2" {
		t.Fatal(got)
	}
	// A DSI display on RP1 that probed first: vc4 stays the primary card.
	f = fakeDRM{t, t.TempDir()}
	f.card("card0", "drm-rp1-dsi", "platform/rp1/dsi", false)
	f.conn("card0", "DSI-1", "connected", "", nil)
	f.card("card1", "v3d", "platform/v3d", false)
	f.card("card2", "vc4-drm", "platform/gpu", false)
	f.conn("card2", "HDMI-A-1", "connected", "", nil)
	if got := keys(Ports(f.root)); got != "HDMI-A-1=HDMI-A-1 DSI-1=drm-rp1-dsi-DSI-1" {
		t.Fatal(got)
	}
	// Two cards, neither on USB, no boot_vga, no vc4: every key has its driver.
	f = fakeDRM{t, t.TempDir()}
	f.card("card0", "a-drm", "platform/a", false)
	f.conn("card0", "HDMI-A-1", "connected", "", nil)
	f.card("card1", "b-drm", "platform/b", false)
	f.conn("card1", "HDMI-A-1", "connected", "", nil)
	if got := keys(Ports(f.root)); got != "HDMI-A-1=a-drm-HDMI-A-1 HDMI-A-1=b-drm-HDMI-A-1" {
		t.Fatal(got)
	}
	// Two outputs of one card naming the same DDI: neither gets keys.
	f = fakeDRM{t, t.TempDir()}
	f.card("card0", "i915", "pci0000:00/0000:00:02.0", true)
	f.conn("card0", "HDMI-A-1", "connected", "i915 gmbus dpb", nil)
	f.conn("card0", "HDMI-A-2", "connected", "i915 gmbus dpb", nil)
	f.conn("card0", "DP-1", "connected", "AUX C/DDI C/PHY C", nil)
	if got := keys(Ports(f.root)); got != "DP-1=DP-DDI-C HDMI-A-1= HDMI-A-2=" {
		t.Fatal(got)
	}
	// The VM, with two DisplayLink adapters.
	f = fakeDRM{t, t.TempDir()}
	f.card("card0", "virtio_gpu", "virtio0", false)
	f.conn("card0", "Virtual-1", "connected", "", nil)
	f.card("card1", "udl", "usb1/1-1/1-1:1.0", false)
	f.conn("card1", "DVI-I-1", "connected", "", nil)
	if got := keys(Ports(f.root)); got != "Virtual-1=Virtual-1 DVI-I-1=udl-DVI-I-1" {
		t.Fatal(got)
	}
	f.card("card2", "udl", "usb1/1-2/1-2:1.0", false)
	f.conn("card2", "DVI-I-1", "connected", "", nil)
	if got := keys(Ports(f.root)); got != "Virtual-1=Virtual-1 DVI-I-1=udl-DVI-I-1@1-1:1.0 DVI-I-1=udl-DVI-I-1@1-2:1.0" {
		t.Fatal(got)
	}
}

func TestPortsEDIDAndFind(t *testing.T) {
	f := fakeDRM{t, t.TempDir()}
	f.card("card0", "i915", "pci0000:00/0000:00:02.0", true)
	edid := make([]byte, 256)
	edid[1] = 0xff
	f.conn("card0", "DP-1", "connected", "AUX B/DDI B/PHY B", edid)
	f.conn("card0", "HDMI-A-1", "disconnected", "i915 gmbus dpc", nil)
	outs := Ports(f.root)
	if outs[0].EDID == "" || len(outs[0].EDID) != 16 || outs[1].EDID != "" || !outs[0].Connected || outs[1].Connected {
		t.Fatalf("%+v", outs)
	}
	again := Ports(f.root)
	if again[0].EDID != outs[0].EDID {
		t.Fatal("EDID id not stable")
	}
	for _, q := range []string{"DP-1", "DP-DDI-B"} {
		if o, ok := FindPort(outs, q); !ok || o.Connector != "DP-1" {
			t.Errorf("%s: %+v", q, o)
		}
	}
	if o, ok := FindPort(outs, "HDMI-A-DDI-C"); !ok || o.Connector != "HDMI-A-1" {
		t.Errorf("%+v", o)
	}
	if _, ok := FindPort(outs, "DP-9"); ok {
		t.Error("found a port that isn't there")
	}
}
