package session

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/castmill/castmill-os/agent/internal/api"
)

// fakeDRM creates connectors; a non-empty mode means connected with that
// preferred mode.
func fakeDRM(t *testing.T, conns map[string]string) (string, []string) {
	t.Helper()
	root := t.TempDir()
	var names []string
	for name, mode := range conns {
		dir := filepath.Join(root, "sys/class/drm", "card0-"+name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		status := "disconnected\n"
		if mode != "" {
			status = "connected\n"
			os.WriteFile(filepath.Join(dir, "modes"), []byte(mode+"\n1280x720\n"), 0o644)
		}
		os.WriteFile(filepath.Join(dir, "status"), []byte(status), 0o644)
		names = append(names, name)
	}
	return root, Connectors(root)
}

func TestWall2x2(t *testing.T) {
	root, conns := fakeDRM(t, map[string]string{
		"HDMI-A-1": "1920x1080", "HDMI-A-2": "1920x1080", "HDMI-A-3": "1920x1080", "HDMI-A-4": "",
		"DP-1": "3840x2160",
	})
	d := Display{Walls: []api.Wall{{Grid: "2x2",
		Outputs: []string{"HDMI-A-1", "HDMI-A-2", "HDMI-A-3", "HDMI-A-4"}, Bezel: [2]int{40, 20}}}}
	l := Plan(root, conns, d)
	if len(l.Errors) != 0 || len(l.Walls) != 1 {
		t.Fatalf("errors %v", l.Errors)
	}
	if got := l.Walls[0].Area; got != (Rect{0, 0, 3880, 2180}) {
		t.Fatalf("area %+v", got)
	}
	want := map[string][2]int{"HDMI-A-1": {0, 0}, "HDMI-A-2": {1960, 0}, "HDMI-A-3": {0, 1100},
		"HDMI-A-4": {1960, 1100}, "DP-1": {3880, 0}}
	if !reflect.DeepEqual(l.Position, want) {
		t.Fatalf("positions %v", l.Position)
	}
	if got := l.Players(); !reflect.DeepEqual(got, [][]string{{"DP-1"},
		{"HDMI-A-1", "HDMI-A-2", "HDMI-A-3", "HDMI-A-4"}}) {
		t.Fatalf("players %v", got)
	}
	pc := l.PlayerConnected(map[string]bool{"HDMI-A-4": true})
	if !pc["HDMI-A-1"] || pc["DP-1"] {
		t.Fatalf("player connected %v", pc)
	}

	ini := WestonINI(conns, d, l)
	for _, want := range []string{
		"name=HDMI-A-1\nmode=preferred\ntransform=normal\nposition=0,0\napp-ids=castmill-output-HDMI-A-1\n",
		"name=HDMI-A-2\nmode=preferred\ntransform=normal\nposition=1960,0\n\n",
		"name=DP-1\nmode=preferred\ntransform=normal\nposition=3880,0\napp-ids=castmill-output-DP-1\n",
		"[span]\napp-ids=castmill-output-HDMI-A-1\narea=0,0,3880,2180\n",
	} {
		if !strings.Contains(ini, want) {
			t.Errorf("missing %q in:\n%s", want, ini)
		}
	}
	if strings.Contains(ini, "app-ids=castmill-output-HDMI-A-2") {
		t.Error("a wall's other outputs must not run players")
	}
}

func TestWallRows(t *testing.T) {
	// 1x3: one column, three rows of portrait screens.
	root, conns := fakeDRM(t, map[string]string{"HDMI-A-1": "1920x1080", "HDMI-A-2": "1920x1080", "HDMI-A-3": "1920x1080"})
	outs := map[string]api.OutputConfig{}
	for _, o := range conns {
		outs[o] = api.OutputConfig{Transform: "rotate-90"}
	}
	l := Plan(root, conns, Display{Outputs: outs,
		Walls: []api.Wall{{Grid: "1x3", Outputs: []string{"HDMI-A-1", "HDMI-A-2", "HDMI-A-3"}}}})
	if len(l.Errors) != 0 {
		t.Fatal(l.Errors)
	}
	if got := l.Walls[0].Area; got != (Rect{0, 0, 1080, 5760}) {
		t.Fatalf("area %+v", got)
	}
	if l.Position["HDMI-A-3"] != [2]int{0, 3840} {
		t.Fatalf("positions %v", l.Position)
	}
}

func TestWallInvalid(t *testing.T) {
	root, conns := fakeDRM(t, map[string]string{"HDMI-A-1": "1920x1080", "HDMI-A-2": "3840x2160", "HDMI-A-3": "1920x1080", "DP-1": ""})
	for _, tc := range []struct {
		wall api.Wall
		outs map[string]api.OutputConfig
		want string
	}{
		{api.Wall{Grid: "2x2", Outputs: []string{"HDMI-A-1", "HDMI-A-3"}}, nil, "needs 4 outputs"},
		{api.Wall{Grid: "1x1", Outputs: []string{"HDMI-A-1"}}, nil, "at least 2"},
		{api.Wall{Grid: "5x1", Outputs: []string{"HDMI-A-1"}}, nil, "grid must be"},
		{api.Wall{Grid: "2x1", Outputs: []string{"HDMI-A-1", "HDMI-A-9"}}, nil, "no output"},
		{api.Wall{Grid: "2x1", Outputs: []string{"HDMI-A-1", "HDMI-A-1"}}, nil, "used twice"},
		{api.Wall{Grid: "2x1", Outputs: []string{"HDMI-A-1", "HDMI-A-2"}}, nil, "different resolutions"},
		{api.Wall{Grid: "2x1", Outputs: []string{"HDMI-A-1", "HDMI-A-3"}},
			map[string]api.OutputConfig{"HDMI-A-3": {Transform: "rotate-90"}}, "different rotations"},
		{api.Wall{Grid: "2x1", Outputs: []string{"HDMI-A-1", "HDMI-A-3"}},
			map[string]api.OutputConfig{"HDMI-A-1": {Mode: "1920x1080@50"}, "HDMI-A-3": {Mode: "1920x1080@60"}}, "refresh"},
		{api.Wall{Grid: "2x1", Outputs: []string{"HDMI-A-1", "HDMI-A-3"}},
			map[string]api.OutputConfig{"HDMI-A-3": {Disabled: true}}, "disabled"},
		{api.Wall{Grid: "2x1", Outputs: []string{"HDMI-A-2", "DP-1"}},
			map[string]api.OutputConfig{"DP-1": {Mode: "3840x2160"}, "HDMI-A-2": {Mode: "3840x2160"}}, ""},
		{api.Wall{Grid: "3x1", Outputs: []string{"HDMI-A-2", "DP-1", "HDMI-A-1"}},
			map[string]api.OutputConfig{"HDMI-A-1": {Mode: "3840x2160"}}, "larger than"},
		{api.Wall{Grid: "2x1", Outputs: []string{"HDMI-A-1", "HDMI-A-3"}, Bezel: [2]int{-1, 0}}, nil, "bezel"},
		// A set mode without a refresh rate leaves it to Weston.
		{api.Wall{Grid: "2x1", Outputs: []string{"HDMI-A-1", "HDMI-A-3"}},
			map[string]api.OutputConfig{"HDMI-A-1": {Mode: "1920x1080@60"}, "HDMI-A-3": {Mode: "1920x1080"}}, "refresh"},
		{api.Wall{Grid: "2x1", Outputs: []string{"HDMI-A-1", "HDMI-A-3"}},
			map[string]api.OutputConfig{"HDMI-A-3": {Mode: "current"}}, "mode current"},
	} {
		l := Plan(root, conns, Display{Outputs: tc.outs, Walls: []api.Wall{tc.wall}})
		got := strings.Join(l.Errors, "; ")
		if tc.want == "" {
			if got != "" {
				t.Errorf("%v: unexpected error %s", tc.wall, got)
			}
			continue
		}
		if !strings.Contains(got, tc.want) {
			t.Errorf("%v: got %q, want %q", tc.wall, got, tc.want)
		}
		// An invalid wall leaves its outputs independent.
		for _, o := range tc.wall.Outputs {
			if p, ok := l.Owner[o]; ok && p != o {
				t.Errorf("%v: %s owned by %s", tc.wall, o, p)
			}
		}
		if len(l.Position) != 0 {
			t.Errorf("%v: positions written without a wall", tc.wall)
		}
	}
}

func TestLoadDisplayFormats(t *testing.T) {
	dir := t.TempDir()
	old := filepath.Join(dir, "old.json")
	os.WriteFile(old, []byte(`{"HDMI-A-1": {"mode": "1920x1080"}}`), 0o644)
	if d := LoadDisplay(old); d.Outputs["HDMI-A-1"].Mode != "1920x1080" || d.Walls != nil {
		t.Fatalf("old format: %+v", d)
	}
	cur := filepath.Join(dir, "display.json")
	want := Display{Outputs: map[string]api.OutputConfig{"DP-1": {Mode: "1920x1080"}},
		Walls: []api.Wall{{Grid: "2x1", Outputs: []string{"DP-1", "DP-2"}, Bezel: [2]int{10, 0}}}}
	if err := SaveDisplay(cur, want); err != nil {
		t.Fatal(err)
	}
	if got := LoadDisplay(cur); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
	if d := LoadDisplay(filepath.Join(dir, "missing.json")); d.Outputs == nil {
		t.Fatal("missing file must give an empty configuration")
	}
}

func TestPreferredMode(t *testing.T) {
	root, _ := fakeDRM(t, map[string]string{"HDMI-A-1": "2560x1440", "DP-1": ""})
	if got := PreferredMode(root, "HDMI-A-1"); got != "2560x1440" {
		t.Fatal(got)
	}
	if got := PreferredMode(root, "DP-1"); got != "" {
		t.Fatal(got)
	}
}

func TestPreferredModeEDID(t *testing.T) {
	root, _ := fakeDRM(t, map[string]string{"HDMI-A-1": "1920x1080", "HDMI-A-2": "1920x1080"})
	// EDID whose preferred timing is CEA 1080p60: 148.5 MHz, 2200x1125 total.
	edid := make([]byte, 128)
	copy(edid, []byte{0, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0})
	copy(edid[54:], []byte{0x02, 0x3a, 0x80, 0x18, 0x71, 0x38, 0x2d, 0x40})
	write := func(output string, b []byte) {
		if err := os.WriteFile(filepath.Join(root, "sys/class/drm/card0-"+output, "edid"), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("HDMI-A-1", edid)
	if got := PreferredMode(root, "HDMI-A-1"); got != "1920x1080@60" {
		t.Fatal(got)
	}
	// Interlaced: the rate is left to Weston.
	edid[54+17] = 0x80
	write("HDMI-A-2", edid)
	if got := PreferredMode(root, "HDMI-A-2"); got != "1920x1080" {
		t.Fatal(got)
	}
}

func TestActiveLayout(t *testing.T) {
	root, conns := fakeDRM(t, map[string]string{"HDMI-A-1": "1920x1080", "HDMI-A-2": "1280x720", "HDMI-A-3": "1920x1080"})
	cfg := filepath.Join(t.TempDir(), "display.json")
	d := Display{Walls: []api.Wall{{Grid: "2x1", Outputs: []string{"HDMI-A-1", "HDMI-A-2"}}},
		Outputs: map[string]api.OutputConfig{"HDMI-A-1": {Mode: "1920x1080"}, "HDMI-A-2": {Mode: "1920x1080"}}}
	if err := SaveDisplay(cfg, d); err != nil {
		t.Fatal(err)
	}
	// Without a session: planned from display.json.
	if got := Active(root, cfg).Owner["HDMI-A-2"]; got != "HDMI-A-1" {
		t.Fatalf("planned owner %q", got)
	}
	// The session loaded no wall; display.json changed since. The session's
	// layout counts, and outputs it didn't know are independent.
	if err := os.MkdirAll(filepath.Join(root, "run/castmill-session"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := SaveLayout(filepath.Join(root, LayoutFile), Plan(root, conns[:1], Display{})); err != nil {
		t.Fatal(err)
	}
	l := Active(root, cfg)
	if len(l.Walls) != 0 || l.Owner["HDMI-A-2"] != "HDMI-A-2" || len(l.Players()) != len(conns) {
		t.Fatalf("active layout %+v", l)
	}
}
