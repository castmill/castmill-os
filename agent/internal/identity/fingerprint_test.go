package identity

import (
	"path/filepath"
	"testing"
)

func TestPlaceholders(t *testing.T) {
	for _, v := range []string{"", "Default string", "To Be Filled By O.E.M.", "System Serial Number", "0123456789",
		"None", "00000000-0000-0000-0000-000000000000", "FFFFFFFF-FFFF-FFFF-FFFF-FFFFFFFFFFFF",
		"00:00:00:00:00:00", "52:54:00:12:34:56", "03000200-0400-0500-0006-000700080009", "  \x00"} {
		if fpHash("serial", v) != "" {
			t.Errorf("%q counts", v)
		}
	}
	if fpHash("serial", "ABC123") == "" || fpHash("serial", "ABC123") != fpHash("serial", "abc123\n") ||
		fpHash("serial", "ABC123") == fpHash("uuid", "ABC123") {
		t.Fatal("hash")
	}
}

func TestMismatches(t *testing.T) {
	a := Fingerprint{UUID: "u", Serial: "s", MAC: "m"}
	for _, c := range []struct {
		b       Fingerprint
		m, c    int
		another bool
	}{
		{a, 0, 3, false},
		{Fingerprint{UUID: "u", Serial: "s", MAC: "x"}, 1, 3, false}, // a new NIC
		{Fingerprint{UUID: "x", Serial: "s", MAC: "x"}, 2, 3, true},
		{Fingerprint{MAC: "x"}, 1, 1, false},   // placeholders: a MAC alone never decides
		{Fingerprint{UUID: "x"}, 1, 1, true},   // only the UUID is known, and differs
		{Fingerprint{Serial: "x"}, 1, 1, true}, // only the serial is known, and differs
		{Fingerprint{MAC: "m"}, 0, 1, false},
		{Fingerprint{}, 0, 0, false},
		{Fingerprint{UUID: "x", MAC: "m"}, 1, 2, false},
	} {
		m, n := Mismatches(a, c.b)
		if m != c.m || n != c.c || OtherBoard(a, c.b) != c.another {
			t.Errorf("%+v: %d of %d, other board %v", c.b, m, n, OtherBoard(a, c.b))
		}
	}
}

func TestReadFingerprint(t *testing.T) {
	root := t.TempDir()
	dmi := filepath.Join(root, "sys/class/dmi/id")
	write(t, filepath.Join(dmi, "product_uuid"), "4C4C4544-0042-3510-8051-B4C04F4E3732\n")
	write(t, filepath.Join(dmi, "board_serial"), "Default string\n")
	dev := filepath.Join(root, "sys/devices")
	nic := func(name, devPath, mac, assign string, wireless bool) {
		write(t, filepath.Join(dev, devPath, "x"), "")
		n := filepath.Join(root, "sys/class/net", name)
		write(t, filepath.Join(n, "type"), "1\n")
		write(t, filepath.Join(n, "addr_assign_type"), assign+"\n")
		write(t, filepath.Join(n, "address"), mac+"\n")
		link(t, filepath.Join(dev, devPath), filepath.Join(n, "device"))
		if wireless {
			write(t, filepath.Join(n, "wireless/x"), "")
		}
	}
	nic("wlp2s0", "pci0000:00/0000:00:01.0", "aa:aa:aa:aa:aa:01", "0", true)
	nic("enp3s0", "pci0000:00/0000:00:1c.0", "aa:aa:aa:aa:aa:02", "0", false)
	nic("enx001", "pci0000:00/0000:00:14.0/usb1/1-1", "aa:aa:aa:aa:aa:03", "0", false)
	nic("enp1s0", "pci0000:00/0000:00:00.1", "aa:aa:aa:aa:aa:04", "3", false) // random MAC
	fp := ReadFingerprint(root, false)
	ami := t.TempDir()
	write(t, filepath.Join(ami, "sys/class/dmi/id/product_uuid"), "03000200-0400-0500-0006-000700080009\n")
	if got := ReadFingerprint(ami, false); got != (Fingerprint{}) {
		t.Fatalf("AMI's default UUID counts: %+v", got)
	}
	if fp.UUID != fpHash("uuid", "4c4c4544-0042-3510-8051-b4c04f4e3732") || fp.Serial != "" ||
		fp.MAC != fpHash("mac", "aa:aa:aa:aa:aa:02") {
		t.Fatalf("%+v", fp)
	}

	pi := t.TempDir()
	write(t, filepath.Join(pi, "sys/firmware/devicetree/base/serial-number"), "10000000abcdef01\x00")
	dev = filepath.Join(pi, "sys/devices")
	root = pi
	nic("eth0", "platform/1f00100000.ethernet", "d8:3a:dd:00:00:01", "0", false)
	fp = ReadFingerprint(pi, true)
	if fp.Serial != fpHash("serial", "10000000abcdef01") || fp.MAC != fpHash("mac", "d8:3a:dd:00:00:01") || fp.UUID != "" {
		t.Fatalf("pi %+v", fp)
	}

	// Wi-Fi never counts: whether it is there at start depends on probe order.
	wl := t.TempDir()
	dev = filepath.Join(wl, "sys/devices")
	root = wl
	nic("wlp2s0", "pci0000:00/0000:00:01.0", "aa:aa:aa:aa:aa:01", "0", true)
	if fp := ReadFingerprint(wl, false); fp.MAC != "" {
		t.Fatalf("a wireless MAC counts: %+v", fp)
	}
}
